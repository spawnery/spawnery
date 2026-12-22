/*
Copyright paul_wtf.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Command spawnery-operator runs the Spawnery controllers.
package main

import (
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/agentendpoint"
	"github.com/spawnery/spawnery/internal/agentserver"
	"github.com/spawnery/spawnery/internal/certs"
	"github.com/spawnery/spawnery/internal/cloudevent"
	"github.com/spawnery/spawnery/internal/controller"
	"github.com/spawnery/spawnery/internal/depot"
	"github.com/spawnery/spawnery/internal/grpcauth"
	"github.com/spawnery/spawnery/internal/leaderonly"
	"github.com/spawnery/spawnery/internal/leaseguard"
	"github.com/spawnery/spawnery/internal/match"
	"github.com/spawnery/spawnery/internal/matchevents"
	"github.com/spawnery/spawnery/internal/netstate"
	"github.com/spawnery/spawnery/internal/netstatus"
	"github.com/spawnery/spawnery/internal/phase"
	"github.com/spawnery/spawnery/internal/podspec"
	"github.com/spawnery/spawnery/internal/proxyreg"
	"github.com/spawnery/spawnery/internal/rbacaudit"
	"github.com/spawnery/spawnery/internal/serverreg"
	"github.com/spawnery/spawnery/internal/software"
	"github.com/spawnery/spawnery/internal/statepush"
	"github.com/spawnery/spawnery/internal/version"
	"github.com/spawnery/spawnery/internal/webserver"
	"github.com/spawnery/spawnery/internal/webserver/ui"
	"github.com/spawnery/spawnery/internal/worldsync"
	"github.com/spawnery/spawnery/internal/worldview"
)

var scheme = runtime.NewScheme()

func init() {
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		panic(err)
	}
	if err := spawneryv1alpha1.AddToScheme(scheme); err != nil {
		panic(err)
	}
}

// agentEndpoint is the Service, not the pod: the gRPC endpoint only runs on
// the leader.
func agentEndpoint(namespace string) string {
	return fmt.Sprintf("%s.%s.svc:%d", podspec.AgentServiceName, namespace, agentserver.DefaultPort)
}

func validateAgentFlags(operatorNamespace string, renewAfter, hardDeadline time.Duration) error {
	if operatorNamespace == "" {
		return fmt.Errorf("--operator-namespace is empty and POD_NAMESPACE is unset: " +
			"without it the serving certificate would carry the wrong names and the agents " +
			"would be told to dial the wrong address")
	}
	if renewAfter >= hardDeadline {
		return fmt.Errorf("--agent-session-renew-after (%s) must be below --agent-session-deadline (%s), "+
			"or the operator would cut every stream off mid-renewal", renewAfter, hardDeadline)
	}
	if token := time.Duration(podspec.TokenExpirationSeconds) * time.Second; hardDeadline > token {
		return fmt.Errorf("--agent-session-deadline (%s) is above the agent token's lifetime (%s): "+
			"a stream is authenticated once, so a stolen token would stay useful past its expiry",
			hardDeadline, token)
	}
	return nil
}

// rescueWindowWarning is empty unless the rescue window for a dead node is
// shorter than one resync. A warning, not a refusal: everything else the
// report interval governs still works.
func rescueWindowWarning(reportInterval time.Duration) string {
	// Zero means the shipped read timeout; what a proxy actually reports
	// reaches the Network's RescueWindowShort condition.
	window := phase.RescueWindow(reportInterval, 0)
	if window >= controller.ResyncInterval {
		return ""
	}
	if window <= 0 {
		return fmt.Sprintf(
			"--report-interval %s leaves no room at all to move players off a backend whose "+
				"node has died: a count goes stale after %s, and Velocity disconnects them "+
				"itself at %s. The operator would deregister the server after the kick "+
				"rather than before it",
			reportInterval, 2*reportInterval, phase.VelocityReadTimeout)
	}
	return fmt.Sprintf(
		"--report-interval %s leaves %s to move players off a backend whose node has died, "+
			"which is less than the %s resync the operator acts on -- so the drain may be "+
			"decided after Velocity has already disconnected them",
		reportInterval, window, controller.ResyncInterval)
}

// taintKeys collects the repeatable --drain-taint flag.
type taintKeys []string

func (t *taintKeys) String() string { return strings.Join(*t, ",") }

func (t *taintKeys) Set(value string) error {
	if value == "" {
		return fmt.Errorf("an empty taint key would match nothing")
	}
	// A whole key=value:Effect would match no taint, and nothing would ever
	// drain. A well-formed key absent from the cluster still cannot be told
	// from a typo.
	if errs := validation.IsQualifiedName(value); len(errs) > 0 {
		return fmt.Errorf(
			"%q is not a taint key: %s. This flag takes the key alone -- `node.kubernetes.io/unreachable`, "+
				"not `node.kubernetes.io/unreachable=true:NoExecute` -- because the effect is read "+
				"from the node's own taint and the value is not compared at all",
			value, strings.Join(errs, "; "))
	}
	*t = append(*t, value)
	return nil
}

type roleGrants []webserver.Grant

func (g *roleGrants) String() string {
	parts := make([]string, 0, len(*g))
	for _, grant := range *g {
		if grant.Namespace != "" {
			parts = append(parts, fmt.Sprintf("%s@%s:%s", grant.Role, grant.Namespace, grant.Group))
		} else {
			parts = append(parts, fmt.Sprintf("%s:%s", grant.Role, grant.Group))
		}
	}
	return strings.Join(parts, ",")
}

func (g *roleGrants) Set(value string) error {
	grant, err := webserver.ParseGrant(value)
	if err != nil {
		return err
	}
	*g = append(*g, grant)
	return nil
}

type cidrList []netip.Prefix

func (c *cidrList) String() string {
	parts := make([]string, 0, len(*c))
	for _, p := range *c {
		parts = append(parts, p.String())
	}
	return strings.Join(parts, ",")
}

func (c *cidrList) Set(value string) error {
	raw := strings.TrimSpace(value)
	if raw == "" {
		return fmt.Errorf("trusted proxy entry must not be empty")
	}
	if strings.Contains(raw, "/") {
		p, err := netip.ParsePrefix(raw)
		if err != nil {
			return fmt.Errorf("invalid trusted proxy CIDR %q: %w", value, err)
		}
		*c = append(*c, p)
		return nil
	}
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return fmt.Errorf("invalid trusted proxy address %q: %w", value, err)
	}
	*c = append(*c, netip.PrefixFrom(addr, addr.BitLen()))
	return nil
}

func validateWebFlags(bindAddr string, auth webserver.AuthConfig) (int32, error) {
	if bindAddr == "" {
		return 0, nil
	}
	if err := auth.Validate(); err != nil {
		return 0, fmt.Errorf("--web-bind-address %q: %w", bindAddr, err)
	}
	_, portStr, err := net.SplitHostPort(bindAddr)
	if err != nil {
		return 0, fmt.Errorf("--web-bind-address %q: %w", bindAddr, err)
	}
	port, err := strconv.ParseInt(portStr, 10, 32)
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("--web-bind-address %q: port must be between 1 and 65535", bindAddr)
	}
	return int32(port), nil
}

const (
	leaderElectionID = "spawnery-operator.spawnery.cloud"
	// Below the chart's terminationGracePeriodSeconds: 10, so the lease is
	// released before SIGKILL; the remaining 3 s are for the release and the
	// exit.
	gracefulShutdownTimeout = 7 * time.Second
)

// The hostname, not POD_NAME, is what controller-runtime puts in front of the
// Lease's holder identity, which the publisher compares against.
func podIdentity(getenv func(string) string) (agentendpoint.Identity, error) {
	var missing []string
	for _, k := range []string{"POD_NAME", "POD_UID", "POD_IPS"} {
		if getenv(k) == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return agentendpoint.Identity{}, fmt.Errorf("%s unset: the agent endpoint names this pod, "+
			"so --publish-agent-endpoint needs them from the downward API", strings.Join(missing, ", "))
	}
	ips, err := agentendpoint.ParseIPs(getenv("POD_IPS"))
	if err != nil {
		return agentendpoint.Identity{}, fmt.Errorf("POD_IPS: %w", err)
	}
	hostname, err := os.Hostname()
	if err != nil {
		return agentendpoint.Identity{}, fmt.Errorf("hostname: %w", err)
	}
	return agentendpoint.Identity{
		Name:     getenv("POD_NAME"),
		Hostname: hostname,
		Node:     getenv("NODE_NAME"),
		UID:      types.UID(getenv("POD_UID")),
		IPs:      ips,
	}, nil
}

func agentPublisher(c client.Client, namespace string, pod agentendpoint.Identity, serving <-chan struct{}, leaderElect bool) *agentendpoint.Publisher {
	p := &agentendpoint.Publisher{
		Client:    c,
		Namespace: namespace,
		Service:   podspec.AgentServiceName,
		Port:      agentserver.DefaultPort,
		Pod:       pod,
		Serving:   serving,
		Interval:  agentendpoint.DefaultInterval,
	}
	if leaderElect {
		p.Lease = leaderElectionID
	}
	return p
}

func webPublisher(c client.Client, namespace string, port int32, pod agentendpoint.Identity, serving <-chan struct{}, leaderElect bool) *agentendpoint.Publisher {
	p := &agentendpoint.Publisher{
		Client:    c,
		Namespace: namespace,
		Service:   podspec.WebServiceName,
		PortName:  "web",
		Port:      port,
		Pod:       pod,
		Serving:   serving,
		Interval:  agentendpoint.DefaultInterval,
	}
	if leaderElect {
		p.Lease = leaderElectionID
	}
	return p
}

func leaseGuard(c client.Client, namespace, hostname string) *leaseguard.Guard {
	return &leaseguard.Guard{
		Client:    c,
		Namespace: namespace,
		Lease:     leaderElectionID,
		Hostname:  hostname,
		Interval:  leaseguard.DefaultInterval,
		Clock:     time.Now,
	}
}

// newDirectClient bypasses the cache: the role grants no list or watch on
// Secrets, and with --namespace set the cache does not cover the operator's
// own namespace.
func newDirectClient(cfg *rest.Config, mgr manager.Manager) (client.Client, error) {
	return client.New(cfg, client.Options{
		Scheme:     scheme,
		Mapper:     mgr.GetRESTMapper(),
		HTTPClient: mgr.GetHTTPClient(),
	})
}

type managerFlags struct {
	metricsAddr       string
	probeAddr         string
	leaderElect       bool
	watchNamespace    string
	operatorNamespace string
}

func managerOptions(f managerFlags) manager.Options {
	opts := manager.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: f.metricsAddr},
		HealthProbeBindAddress: f.probeAddr,
		LeaderElection:         f.leaderElect,
		LeaderElectionID:       leaderElectionID,
		// Left empty, controller-runtime reads it from the ServiceAccount
		// mount, which a local `go run` does not have.
		LeaderElectionNamespace:       f.operatorNamespace,
		LeaderElectionReleaseOnCancel: true,
		GracefulShutdownTimeout:       ptr.To(gracefulShutdownTimeout),
	}
	// Without warmup a standby's cache holds no informer until it leads.
	opts.Controller.EnableWarmup = ptr.To(true)
	if f.watchNamespace != "" {
		opts.Cache.DefaultNamespaces = map[string]cache.Config{f.watchNamespace: {}}
	}
	// Without the label restrictions the cache would hold every ConfigMap,
	// ServiceAccount and claim in the cluster.
	managed := labels.SelectorFromSet(labels.Set{podspec.LabelManagedBy: podspec.ManagedByValue})
	opts.Cache.ByObject = map[client.Object]cache.ByObject{
		&corev1.ConfigMap{}:      {Label: managed},
		&corev1.ServiceAccount{}: {Label: managed},
		// A claim missing the label is invisible to growClaim and
		// readResizePending.
		&corev1.PersistentVolumeClaim{}: {Label: managed},
		// status.images is tens of kilobytes per node and nothing reads it.
		&corev1.Node{}: {
			Transform: func(obj any) (any, error) {
				if node, ok := obj.(*corev1.Node); ok {
					node.Status.Images = nil
				}
				return obj, nil
			},
		},
		// The Role grants Jobs in the operator's namespace alone.
		&batchv1.Job{}: {
			Namespaces: map[string]cache.Config{f.operatorNamespace: {}},
			Label:      labels.SelectorFromSet(podspec.PrepareJobLabels()),
		},
	}
	return opts
}

// operatorDepotToken is where the chart projects the operator's token for the
// depot (audience spawnery-depot).
const operatorDepotToken = "/var/run/spawnery/depot/token"

func defaultDepotEndpoint(operatorNamespace string) string {
	return fmt.Sprintf("http://spawnery-depot.%s.svc:%d", operatorNamespace, podspec.DepotPort)
}

// softwareFlags checks the flags behind spec.software. An unset
// --depot-endpoint derives from the operator's namespace; one set to empty
// is refused like a missing default image.
func softwareFlags(
	depotEndpoint string, depotSet bool, operatorNamespace, serverImage, proxyImage string, refresh time.Duration,
) (string, error) {
	if !depotSet {
		depotEndpoint = defaultDepotEndpoint(operatorNamespace)
	}
	switch {
	case depotEndpoint == "":
		return "", fmt.Errorf("--depot-endpoint is empty: no pod of a group with spec.software could fetch its build")
	case serverImage == "":
		return "", fmt.Errorf("--server-image is empty: a ServerGroup with spec.software and no spec.image " +
			"would have nothing to run, and no build could be prepared")
	case proxyImage == "":
		return "", fmt.Errorf("--proxy-image is empty: a ProxyGroup with spec.software and no spec.image " +
			"would have nothing to run")
	case refresh <= 0:
		return "", fmt.Errorf("--software-refresh %s is not positive: every group with build latest "+
			"would ask upstream on every pass", refresh)
	}
	return depotEndpoint, nil
}

func newDepotClient(endpoint string) *depot.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// The depot is inside the cluster; HTTPS_PROXY is for upstream.
	transport.Proxy = nil
	return &depot.Client{
		Base: endpoint,
		HTTP: &http.Client{Timeout: 10 * time.Second, Transport: transport},
		Token: func() (string, error) {
			raw, err := os.ReadFile(operatorDepotToken)
			return strings.TrimSpace(string(raw)), err
		},
	}
}

func main() {
	var (
		metricsAddr             string
		probeAddr               string
		leaderElect             bool
		watchNamespace          string
		reportInterval          time.Duration
		startupDeadline         time.Duration
		playerStatusInterval    time.Duration
		orphanInterval          time.Duration
		operatorNamespace       string
		agentBindAddress        string
		permissionCheckInterval time.Duration
		renewAfter              time.Duration
		hardDeadline            time.Duration
		drainTaints             taintKeys
		allowPluginVolumes      bool
		allowFileVolumes        bool
		allowMountVolumes       bool
		aotCache                bool
		worldSync               bool
		worldSyncInterval       time.Duration
		publishAgentEndpoint    bool
		serverImage             string
		proxyImage              string
		depotEndpoint           string
		softwareRefresh         time.Duration
		upstreamFill            string
		upstreamPurpur          string
		upstreamCanvas          string
		webBindAddress          string
		webUserHeader           string
		webGroupsHeader         string
		webGroupsSeparator      string
		webRoles                roleGrants
		webTrustedProxies       cidrList
	)

	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "address the metrics endpoint binds to")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "address the probe endpoint binds to")
	flag.BoolVar(&leaderElect, "leader-elect", true,
		"run leader election; on from the start so extra replicas are not an architecture change later")
	flag.StringVar(&watchNamespace, "namespace", "",
		"namespace to watch; empty means all namespaces")
	flag.DurationVar(&reportInterval, "report-interval", 5*time.Second,
		"how often agents report; a count older than twice this counts as stale")
	flag.DurationVar(&startupDeadline, "startup-deadline", 5*time.Minute,
		"how long a server may take to reach Ready before it counts as failed")
	flag.DurationVar(&playerStatusInterval, "player-status-interval", 30*time.Second,
		"how often unchanged player counts are written into the CR status")
	flag.DurationVar(&orphanInterval, "orphan-interval", controller.DefaultOrphanInterval,
		"how often the orphan sweep runs")
	flag.StringVar(&operatorNamespace, "operator-namespace", os.Getenv("POD_NAMESPACE"),
		"namespace the operator runs in; holds the TLS secret and the agent service")
	flag.DurationVar(&permissionCheckInterval, "permission-check-interval", rbacaudit.DefaultCheckInterval,
		"how often the operator asks the API server whether it still has the permissions it needs. "+
			"A negative value checks once at startup and never again, which is what it did before "+
			"0.2.4; the cost of the repeat is 73 SelfSubjectAccessReviews, measured at 54ms.")
	flag.StringVar(&agentBindAddress, "agent-bind-address", fmt.Sprintf(":%d", agentserver.DefaultPort),
		"address the agent gRPC endpoint binds to")
	flag.DurationVar(&renewAfter, "agent-session-renew-after", 8*time.Minute,
		"when an agent should open a fresh stream; must be below the hard deadline")
	flag.DurationVar(&hardDeadline, "agent-session-deadline", 10*time.Minute,
		"when the operator closes an agent stream regardless")
	flag.Var(&drainTaints, "drain-taint",
		"taint key that marks a node as departing, beside spec.unschedulable; repeatable. "+
			"A bare key, not key=value:Effect -- the value is ignored and only NoSchedule and "+
			"NoExecute are honoured. A key that is simply absent from the cluster cannot be told "+
			"from a typo by anything here, so confirm with `kubectl describe node` that the taint "+
			"is present with one of those two effects; the operator warns only for the well-known "+
			"keys it recognises.")

	flag.BoolVar(&allowPluginVolumes, "allow-plugin-volumes", false,
		"let a group name a spec.extraPlugins claim, whose contents are copied "+
			"into every server's plugins directory on start. Off by default -- an "+
			"installation that has not turned this on refuses a group that names a "+
			"claim, so \"this cluster runs no third-party plugins\" is a fact rather "+
			"than a convention. It is not a security boundary: a PersistentVolumeClaim "+
			"is a namespaced object in the same trust domain as the group that names "+
			"it. Until 0.2.x this flag also governed spec.mounts; that is now "+
			"--allow-mount-volumes.")

	flag.BoolVar(&allowFileVolumes, "allow-file-volumes", false,
		"let a group name a spec.extraFiles claim whose tree is copied into "+
			"every server's working directory on start. Not a security control: "+
			"a claim is a namespaced object in the same trust domain as the group "+
			"naming it. It lets an installation say it runs no administrator-supplied files.")

	flag.BoolVar(&allowMountVolumes, "allow-mount-volumes", false,
		"let a group's spec.mounts name a PersistentVolumeClaim. Not a security "+
			"control: a claim is a namespaced object in the same trust domain as the "+
			"group naming it. Until 0.2.x this was governed by --allow-plugin-volumes, "+
			"which now governs only spec.extraPlugins.")

	flag.BoolVar(&aotCache, "aot-cache", false,
		"mount the startup cache published with spawnery's own Purpur images "+
			"(0.23.0 and later) into their servers, as an image volume. Needs Kubernetes "+
			"with the ImageVolume feature and a runtime that supports it; without them the "+
			"API server drops the volume's source and refuses every server pod. Off by default.")

	flag.BoolVar(&worldSync, "world-sync", false,
		"serve groups with spec.storage.backend ObjectStore; needs spawnery-worldsync on the nodes "+
			"and WORLDSYNC_ENDPOINT, WORLDSYNC_REGION, WORLDSYNC_BUCKET, AWS_ACCESS_KEY_ID, "+
			"AWS_SECRET_ACCESS_KEY in the environment; WORLDSYNC_PREFIX, if set, is the key prefix in the bucket")
	flag.DurationVar(&worldSyncInterval, "world-sync-snapshot-interval", 5*time.Minute,
		"how often a member of an ObjectStore group asks for a snapshot; the most play a node loss costs")

	flag.BoolVar(&publishAgentEndpoint, "publish-agent-endpoint", true,
		"write the leader's address into the EndpointSlices of the agent Service, which has no "+
			"selector; needs POD_NAME, POD_UID and POD_IPS from the downward API. Off only for a run "+
			"outside a pod, where no agent can reach the operator through the Service anyway")

	upstream := software.DefaultEndpoints()
	flag.StringVar(&serverImage, "server-image", "",
		"image a ServerGroup with spec.software and no spec.image runs, and every preparation Job runs; required")
	flag.StringVar(&proxyImage, "proxy-image", "",
		"image a ProxyGroup with spec.software and no spec.image runs; required")
	flag.StringVar(&depotEndpoint, "depot-endpoint", "",
		"base URL of the depot that holds prepared builds; unset means "+
			"http://spawnery-depot.<operator-namespace>.svc:8080")
	flag.DurationVar(&softwareRefresh, "software-refresh", 1*time.Hour,
		"how often a group with build latest asks upstream for a newer build")
	flag.StringVar(&upstreamFill, "upstream-fill", upstream.Fill,
		"PaperMC's Fill API, for paper, folia and velocity")
	flag.StringVar(&upstreamPurpur, "upstream-purpur", upstream.Purpur, "the Purpur API")
	flag.StringVar(&upstreamCanvas, "upstream-canvas", upstream.Canvas, "the Canvas API")

	flag.StringVar(&webBindAddress, "web-bind-address", "",
		"address the web interface binds to (e.g. :8082); empty disables it")
	flag.StringVar(&webUserHeader, "web-user-header", "X-authentik-username",
		"request header carrying the authenticated username from ForwardAuth")
	flag.StringVar(&webGroupsHeader, "web-groups-header", "X-authentik-groups",
		"request header carrying the user's group memberships from ForwardAuth")
	flag.StringVar(&webGroupsSeparator, "web-groups-separator", "|",
		"separator splitting --web-groups-header into group names; empty treats each header line as one group")
	flag.Var(&webRoles, "web-role",
		"grant a web interface role to a group as <role>[@<namespace>]:<group>; repeatable. "+
			"Roles are view, logs, operate, console, and watch. Required when --web-bind-address is set")
	flag.Var(&webTrustedProxies, "web-trusted-proxy",
		"IP or CIDR allowed to connect to the web interface; repeatable. When set, peers outside every prefix receive 403")

	opts := zap.Options{Development: false}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	setupLog := ctrl.Log.WithName("setup")
	setupLog.Info("starting spawnery-operator", "version", version.Version)

	if err := validateAgentFlags(operatorNamespace, renewAfter, hardDeadline); err != nil {
		setupLog.Error(err, "refusing to start")
		os.Exit(1)
	}
	depotSet := false
	flag.Visit(func(f *flag.Flag) { depotSet = depotSet || f.Name == "depot-endpoint" })
	depotEndpoint, err := softwareFlags(depotEndpoint, depotSet, operatorNamespace, serverImage, proxyImage, softwareRefresh)
	if err != nil {
		setupLog.Error(err, "refusing to start")
		os.Exit(1)
	}
	webAuth := webserver.AuthConfig{
		UserHeader:      webUserHeader,
		GroupsHeader:    webGroupsHeader,
		GroupsSeparator: webGroupsSeparator,
		Grants:          webRoles,
		TrustedProxies:  webTrustedProxies,
		WatchNamespace:  watchNamespace,
	}
	webPort, err := validateWebFlags(webBindAddress, webAuth)
	if err != nil {
		setupLog.Error(err, "refusing to start")
		os.Exit(1)
	}

	mgrOptions := managerOptions(managerFlags{
		metricsAddr:       metricsAddr,
		probeAddr:         probeAddr,
		leaderElect:       leaderElect,
		watchNamespace:    watchNamespace,
		operatorNamespace: operatorNamespace,
	})
	restConfig := ctrl.GetConfigOrDie()
	mgr, err := ctrl.NewManager(restConfig, mgrOptions)
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}
	leaderonly.Watch(mgr.Elected())

	directClient, err := newDirectClient(restConfig, mgr)
	if err != nil {
		setupLog.Error(err, "unable to build the uncached client")
		os.Exit(1)
	}

	provider := certs.NewProvider(&certs.Store{
		Client:         directClient,
		Namespace:      operatorNamespace,
		Name:           certs.SecretName,
		DNSNames:       certs.ServingDNSNames(podspec.AgentServiceName, operatorNamespace),
		Clock:          time.Now,
		WatchNamespace: watchNamespace,
		// No cloudevent.Recorder: the operator's own namespace has no agents.
		Recorder: mgr.GetEventRecorder("certs"),
		// A CA rotation waits out the stream deadline before switching the
		// serving certificate, so it must be the same value.
		AgentSessionDeadline: hardDeadline,
	})
	if err := mgr.Add(provider); err != nil {
		setupLog.Error(err, "unable to add the certificate provider")
		os.Exit(1)
	}

	clientset, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		setupLog.Error(err, "unable to build the Kubernetes clientset")
		os.Exit(1)
	}

	if err := mgr.Add(&rbacaudit.Checker{
		Reviewer: clientset.AuthorizationV1().SelfSubjectAccessReviews(),
		Scopes:   rbacaudit.DefaultScopes(operatorNamespace),
		Interval: permissionCheckInterval,
	}); err != nil {
		setupLog.Error(err, "unable to add the permission self-check")
		os.Exit(1)
	}

	if warning := rescueWindowWarning(reportInterval); warning != "" {
		setupLog.Info("the rescue window for a dead node is short", "warning", warning)
	}

	registry := agent.New(time.Now, reportInterval)

	matches := match.New(time.Now)

	// One Source for both fan-outs, so backends and proxies get the same
	// picture.
	state := netstate.Source{Reader: mgr.GetClient(), Agents: registry, Matches: matches}
	statusSource := netstatus.Source{
		Reader:  mgr.GetClient(),
		Agents:  registry,
		Matches: matches,
		Metrics: netstatus.APIMetrics{REST: clientset.Discovery().RESTClient()},
		Clock:   time.Now,
		Log:     ctrl.Log.WithName("netstatus"),
	}

	proxies := proxyreg.New(proxyreg.Options{Reader: mgr.GetClient(), State: state})

	servers := serverreg.New(serverreg.Options{State: state})
	if err := mgr.Add(servers); err != nil {
		setupLog.Error(err, "unable to add the server fanout")
		os.Exit(1)
	}
	if err := mgr.Add(proxies); err != nil {
		setupLog.Error(err, "unable to add the proxy resync")
		os.Exit(1)
	}

	var (
		webSnapshots *webserver.SnapshotSource
		webHub       *webserver.Hub
		webHistory   *webserver.History
		webWorlds    *worldview.Registry
		worldViews   agentserver.WorldViews
	)
	if webBindAddress != "" {
		webSnapshots = &webserver.SnapshotSource{
			Reader:  mgr.GetClient(),
			Agents:  registry,
			Matches: matches,
			State:   state,
			Status:  statusSource,
			Clock:   time.Now,
		}
		webHub = webserver.NewHub(webSnapshots, webserver.DefaultRefreshInterval)
		if err := mgr.Add(webHub); err != nil {
			setupLog.Error(err, "unable to add the web interface hub")
			os.Exit(1)
		}
		webHistory = webserver.NewHistory(webSnapshots, mgr.GetClient(), webAuth.WatchNamespace)
		if err := mgr.Add(webHistory); err != nil {
			setupLog.Error(err, "unable to add the web interface history")
			os.Exit(1)
		}
		webWorlds = worldview.New(worldview.Options{
			Sender: servers,
			Down:   func(podUID string) time.Duration { return registry.Lookup(podUID).StreamDownFor },
			Clock:  time.Now,
		})
		worldViews = webWorlds
		if err := mgr.Add(webWorlds); err != nil {
			setupLog.Error(err, "unable to add the world view")
			os.Exit(1)
		}
	}

	cloudEvents := cloudevent.Fanout{Backends: servers, Proxies: proxies}
	statePushOpts := statepush.Options{Proxies: proxies, Servers: servers}
	if webHub != nil {
		cloudEvents.Web = webHub
		statePushOpts.Web = webHub
	}

	statePush := statepush.New(statePushOpts)
	if err := mgr.Add(statePush); err != nil {
		setupLog.Error(err, "unable to add the state push")
		os.Exit(1)
	}

	fleet := &agentserver.FleetCounter{Pods: mgr.GetClient()}
	if err := mgr.Add(fleet); err != nil {
		setupLog.Error(err, "unable to add the fleet counter")
		os.Exit(1)
	}

	var worlds agentserver.WorldDeleter
	var history agentserver.WorldHistory
	var retention controller.RetentionPublisher
	if worldSync {
		cfg, base, err := worldsync.S3ConfigFromEnv(os.Getenv)
		if err != nil {
			setupLog.Error(err, "--world-sync needs the bucket")
			os.Exit(1)
		}
		st, err := worldsync.NewS3Store(cfg)
		if err != nil {
			setupLog.Error(err, "world sync store")
			os.Exit(1)
		}
		bucket := worldsync.BucketWorlds{Store: st, Base: base}
		worlds, history = bucket, bucket
		policies := &worldsync.Policies{Store: st, Base: base}
		retention = policies
		if err := mgr.Add(&worldsync.Sweeper{Store: st, Base: base, Interval: time.Minute,
			StaleAfter: worldsync.StaleAfter, Log: ctrl.Log.WithName("worldsync")}); err != nil {
			setupLog.Error(err, "add world deletion sweeper")
			os.Exit(1)
		}
		ctrlmetrics.Registry.MustRegister(leaderonly.Wrap(worldsync.OperatorCollectors()...))
		if err := mgr.Add(&worldsync.Ager{Store: st, Base: base, Policies: policies, Interval: time.Hour,
			StaleAfter: worldsync.StaleAfter, Clock: time.Now, Log: ctrl.Log.WithName("worldsync")}); err != nil {
			setupLog.Error(err, "add world history aging")
			os.Exit(1)
		}
	}

	// Without leader election there is no Lease to read, and the guard would
	// stop the manager.
	var guard *leaseguard.Guard
	if leaderElect {
		hostname, err := os.Hostname()
		if err != nil {
			setupLog.Error(err, "the lease guard needs the hostname")
			os.Exit(1)
		}
		guard = leaseGuard(directClient, operatorNamespace, hostname)
		if err := mgr.Add(guard); err != nil {
			setupLog.Error(err, "unable to add the lease guard")
			os.Exit(1)
		}
	}

	kubeWriter := agentserver.KubeWriter{
		Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), Clock: time.Now,
		Worlds: worlds, History: history, Lease: guard,
	}

	agentServer := agentserver.New(agentserver.Options{
		Addr:     agentBindAddress,
		Provider: provider,
		Auth: &grpcauth.Authenticator{
			Reviews:  clientset.AuthenticationV1().TokenReviews(),
			Pods:     &grpcauth.ClientPodChecker{Client: mgr.GetClient()},
			Audience: podspec.AgentTokenAudience,
			Cache:    grpcauth.NewReviewCache(time.Now),
			Limiter:  grpcauth.NewPeerLimiter(time.Now),
		},
		Agents:         registry,
		Matches:        matches,
		MatchesChanged: statePush.MatchesChanged,
		Proxies:        proxies,
		Servers:        servers,
		State:          state,
		Writer:         kubeWriter,
		Status:         statusSource,
		WorldViews:     worldViews,
		Recorder:       mgr.GetEventRecorder("agentserver"),
		Fleet:          fleet.Size,
		ReportInterval: reportInterval,
		ReconcileLag:   controller.ResyncInterval,
		RenewAfter:     renewAfter,
		HardDeadline:   hardDeadline,
		Clock:          time.Now,
	})
	matches.Observe(match.Observers{
		matchevents.Observer{
			Reader:   mgr.GetClient(),
			Recorder: mgr.GetEventRecorder("matches"),
			Sink:     cloudEvents,
			Log:      ctrl.Log.WithName("matchevents"),
		},
		agentServer.Keeper(),
	})
	if err := mgr.Add(agentServer); err != nil {
		setupLog.Error(err, "unable to add the agent endpoint")
		os.Exit(1)
	}
	if err := mgr.Add(agentServer.Keeper()); err != nil {
		setupLog.Error(err, "unable to add the keeper of waiting rounds")
		os.Exit(1)
	}

	var webServer *webserver.Server
	if webBindAddress != "" {
		var webLease webserver.LeaseChecker
		if guard != nil {
			webLease = guard
		}
		webStdin := webserver.NewStdinPool(webserver.KubeAttacher{
			Config:    restConfig,
			Clientset: clientset,
		})
		webServer, err = webserver.New(webserver.Options{
			Addr:      webBindAddress,
			Auth:      webAuth,
			Reader:    mgr.GetClient(),
			Snapshots: webSnapshots,
			Hub:       webHub,
			History:   webHistory,
			Writer:    kubeWriter,
			Matches:   agentServer,
			Logs:      webserver.KubeLogOpener{Clientset: clientset},
			Stdin:     webStdin,
			Worlds:    webWorlds,
			Lease:     webLease,
			Recorder:  mgr.GetEventRecorder("webserver"),
			StaticFS:  ui.FS(),
			Clock:     time.Now,
		})
		if err != nil {
			setupLog.Error(err, "unable to build the web interface")
			os.Exit(1)
		}
		if err := mgr.Add(webServer); err != nil {
			setupLog.Error(err, "unable to add the web interface")
			os.Exit(1)
		}
	}

	if publishAgentEndpoint {
		pod, err := podIdentity(os.Getenv)
		if err != nil {
			setupLog.Error(err, "refusing to start")
			os.Exit(1)
		}
		if err := mgr.Add(agentPublisher(directClient, operatorNamespace, pod, agentServer.Serving(), leaderElect)); err != nil {
			setupLog.Error(err, "unable to add the agent endpoint publisher")
			os.Exit(1)
		}
		if webServer != nil {
			if err := mgr.Add(webPublisher(directClient, operatorNamespace, webPort, pod, webServer.Serving(), leaderElect)); err != nil {
				setupLog.Error(err, "unable to add the web endpoint publisher")
				os.Exit(1)
			}
		}
	}

	if err := controller.SetupAll(mgr, controller.Options{
		Agents:               registry,
		Matches:              matches,
		OpenMatches:          agentServer.Keeper(),
		MatchEnder:           agentServer,
		Events:               cloudEvents,
		AllowPluginVolumes:   allowPluginVolumes,
		AllowFileVolumes:     allowFileVolumes,
		AllowMountVolumes:    allowMountVolumes,
		AOTCache:             aotCache,
		WorldSync:            worldSync,
		WorldSyncInterval:    worldSyncInterval,
		Retention:            retention,
		ReportInterval:       reportInterval,
		Clock:                time.Now,
		StartupDeadline:      startupDeadline,
		PlayerStatusInterval: playerStatusInterval,
		OrphanInterval:       orphanInterval,
		Registrar:            proxies,
		Bootstrapper: &controller.Bootstrapper{
			Client: mgr.GetClient(),
			Reader: mgr.GetAPIReader(),
			CA:     provider.CABundle,
		},
		AgentEndpoint:     agentEndpoint(operatorNamespace),
		DepotEndpoint:     depotEndpoint,
		Upstream:          software.NewUpstream(software.Endpoints{Fill: upstreamFill, Purpur: upstreamPurpur, Canvas: upstreamCanvas}),
		Depot:             newDepotClient(depotEndpoint),
		ServerImage:       serverImage,
		ProxyImage:        proxyImage,
		SoftwareRefresh:   softwareRefresh,
		ProxyEnv:          controller.ProxyEnv(os.Getenv),
		OperatorNamespace: operatorNamespace,
		Proxies:           proxies,
		State:             statePush,
		DrainTaintKeys:    drainTaints,
		Lease:             guard,
	}); err != nil {
		setupLog.Error(err, "unable to set up controllers")
		os.Exit(1)
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to add health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("caches", readyzCheck(mgr)); err != nil {
		setupLog.Error(err, "unable to add ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager", "agentEndpoint", agentEndpoint(operatorNamespace))
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "manager exited with an error")
		os.Exit(1)
	}
}
