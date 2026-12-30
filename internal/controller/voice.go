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

package controller

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/log"

	spawneryv1alpha1 "github.com/spawnery/spawnery/api/v1alpha1"
	"github.com/spawnery/spawnery/internal/agent"
	"github.com/spawnery/spawnery/internal/agentendpoint"
	"github.com/spawnery/spawnery/internal/podspec"
	"github.com/spawnery/spawnery/internal/voice"
)

// voiceServicePort is the UDP twin of the game's port: the same number and,
// for NodePort, the same node port. Port uniqueness within a Service is per
// (port, protocol), but the node-port allocator ignores protocol across
// Services, so the twin may reuse the game's node port only inside the same
// Service.
func voiceServicePort(nodePort int32) corev1.ServicePort {
	return corev1.ServicePort{
		Name:       podspec.VoicePortName,
		Port:       voice.RelayPort,
		TargetPort: intstr.FromString(podspec.VoicePortName),
		Protocol:   corev1.ProtocolUDP,
		NodePort:   nodePort,
	}
}

// voiceOwnExpose is the override voice leaves by, nil when it takes the
// game's way out or is off.
func voiceOwnExpose(network *spawneryv1alpha1.Network, group *spawneryv1alpha1.ProxyGroup) *spawneryv1alpha1.ExposeSpec {
	if _, on := network.VoiceBackendPort(); !on {
		return nil
	}
	if spec, own := group.VoiceExpose(); own {
		return &spec
	}
	return nil
}

// reconcileVoiceService keeps voice's own Service without a selector and
// writes its endpoints, because those of a selector follow readiness and a
// leaving proxy loses its players' voice with it.
func (r *ProxyGroupReconciler) reconcileVoiceService(
	ctx context.Context,
	network *spawneryv1alpha1.Network,
	group *spawneryv1alpha1.ProxyGroup,
	pods []corev1.Pod,
) (*corev1.Service, error) {
	name := podspec.VoiceServiceName(group.Name)
	spec := voiceOwnExpose(network, group)

	if spec != nil && spec.Type != spawneryv1alpha1.ExposeHostPort {
		old := &corev1.Service{}
		err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: group.Namespace}, old)
		if err != nil && !apierrors.IsNotFound(err) {
			return nil, err
		}
		// Slices before the selector goes: refused, by a ClusterRole older than
		// this operator, they leave the Service working as it did.
		if err == nil && serviceIsOurs(old, group) && len(old.Spec.Selector) > 0 {
			if err := r.syncVoiceEndpoints(ctx, old, pods); err != nil {
				return old, err
			}
		}
	}

	svc, err := r.reconcileSideService(ctx, group, name, spec, nil, voiceServicePort(0))
	if err != nil || svc == nil {
		return svc, err
	}
	if err := r.syncVoiceEndpoints(ctx, svc, pods); err != nil {
		return svc, err
	}
	return svc, agentendpoint.RemoveControllerEndpoints(ctx, r.EndpointReader, r.Client, svc.Namespace, svc.Name)
}

// refreshVoiceEndpoints is for the passes that stop before
// reconcileVoiceService: proxies still turn ready and go meanwhile, and nothing
// else maintains the endpoints of a Service without a selector. A failure is
// only logged, because it must not hold up the drain.
func (r *ProxyGroupReconciler) refreshVoiceEndpoints(ctx context.Context, group *spawneryv1alpha1.ProxyGroup) {
	svc := &corev1.Service{}
	err := r.Get(ctx, types.NamespacedName{Name: podspec.VoiceServiceName(group.Name), Namespace: group.Namespace}, svc)
	if apierrors.IsNotFound(err) || err == nil && (!serviceIsOurs(svc, group) || len(svc.Spec.Selector) > 0) {
		return
	}
	var pods []corev1.Pod
	if err == nil {
		pods, err = r.pods(ctx, group)
	}
	if err == nil {
		err = r.syncVoiceEndpoints(ctx, svc, pods)
	}
	if err != nil {
		log.FromContext(ctx).Error(err, "refreshing the voice endpoints")
	}
}

func voiceAddress(
	network *spawneryv1alpha1.Network,
	group *spawneryv1alpha1.ProxyGroup,
	pods []corev1.Pod,
	voiceSvc *corev1.Service,
) string {
	if _, on := network.VoiceBackendPort(); !on {
		return ""
	}
	spec, own := group.VoiceExpose()
	if !own {
		if group.Status.Address == "" {
			return ""
		}
		host, _, err := net.SplitHostPort(group.Status.Address)
		if err != nil {
			host = group.Status.Address
		}
		port := voice.PublicPort(group)
		if port == 0 {
			return ""
		}
		return net.JoinHostPort(host, strconv.Itoa(int(port)))
	}
	return exposedAddress(spec, pods, voiceSvc, podspec.VoicePortName, voice.RelayPort)
}

// voicePluginPod names a connected proxy of the group that has Simple Voice
// Chat's own Velocity plugin loaded, or "".
func voicePluginPod(agents *agent.Registry, pods []corev1.Pod) string {
	for i := range pods {
		snap := agents.Lookup(string(pods[i].UID))
		if snap.Connected && snap.VoicePluginLoaded {
			return pods[i].Name
		}
	}
	return ""
}

// voiceRelays sorts the group's proxies by what each last said about its
// relay. A proxy whose stream is down keeps serving and cannot retry a failed
// bind, so its last report counts.
type voiceRelays struct {
	running     int
	bindFailed  []string
	unconfirmed []string
}

func voiceRelayReports(agents *agent.Registry, pods []corev1.Pod) voiceRelays {
	var out voiceRelays
	for i := range pods {
		switch agents.Lookup(string(pods[i].UID)).VoiceRelay {
		case agent.VoiceRelayRunning:
			out.running++
		case agent.VoiceRelayBindFailed:
			out.bindFailed = append(out.bindFailed, pods[i].Name)
		default:
			out.unconfirmed = append(out.unconfirmed, pods[i].Name)
		}
	}
	return out
}

func setVoiceCondition(group *spawneryv1alpha1.ProxyGroup, network *spawneryv1alpha1.Network, serviceErr error,
	conflictPod string, relays voiceRelays) {
	_, on := network.VoiceBackendPort()
	cond := metav1.Condition{Type: spawneryv1alpha1.ConditionVoice, Status: metav1.ConditionTrue,
		Reason: spawneryv1alpha1.ReasonVoiceRelaying, Message: "this group's proxies relay voice chat"}
	switch {
	case !on && group.Spec.Voice == nil:
		meta.RemoveStatusCondition(&group.Status.Conditions, spawneryv1alpha1.ConditionVoice)
		return
	case !on:
		cond.Status, cond.Reason = metav1.ConditionFalse, spawneryv1alpha1.ReasonVoiceOffInNetwork
		cond.Message = fmt.Sprintf("network %q has no spec.voice; this group's spec.voice is ignored", network.Name)
	case errors.Is(serviceErr, errForeignService):
		cond.Status, cond.Reason = metav1.ConditionFalse, spawneryv1alpha1.ReasonVoiceServiceNotOurs
		cond.Message = fmt.Sprintf("Service %q exists and is not controlled by this group; voice has no way out",
			podspec.VoiceServiceName(group.Name))
	case serviceErr != nil:
		cond.Status, cond.Reason = metav1.ConditionFalse, spawneryv1alpha1.ReasonVoiceServiceRejected
		cond.Message = serviceErr.Error()
	case conflictPod != "":
		cond.Status, cond.Reason = metav1.ConditionFalse, spawneryv1alpha1.ReasonVoicePluginConflict
		cond.Message = fmt.Sprintf("proxy %s has Simple Voice Chat's own Velocity plugin loaded; "+
			"remove it, spawnery relays voice itself", conflictPod)
	case len(relays.bindFailed) > 0:
		cond.Status, cond.Reason = metav1.ConditionFalse, spawneryv1alpha1.ReasonVoiceRelayBindFailed
		cond.Message = fmt.Sprintf("proxy %s could not bind the relay's UDP port %d and retries", strings.Join(relays.bindFailed, ", "), voice.RelayPort)
	case len(relays.unconfirmed) > 0:
		cond.Status, cond.Reason = metav1.ConditionUnknown, spawneryv1alpha1.ReasonVoiceRelayNotReported
		cond.Message = fmt.Sprintf("proxy %s has not reported a running relay; an agent older than the "+
			"relay report never does", strings.Join(relays.unconfirmed, ", "))
	case relays.running == 0:
		cond.Status, cond.Reason = metav1.ConditionUnknown, spawneryv1alpha1.ReasonVoiceRelayNotReported
		cond.Message = "no proxy of this group has reported its relay yet"
	}
	meta.SetStatusCondition(&group.Status.Conditions, cond)
}

// proxyHostPortRefusal checks every host port the group's proxies bind against
// the network's range: the game's, then voice's override, then Bedrock's.
func proxyHostPortRefusal(network *spawneryv1alpha1.Network, group *spawneryv1alpha1.ProxyGroup) (string, bool) {
	refusal := func(prefix string, spec *spawneryv1alpha1.ExposeSpec) (string, bool) {
		if spec == nil || spec.Type != spawneryv1alpha1.ExposeHostPort || spec.HostPort == nil {
			return "", true
		}
		message, ok := podspec.HostPortRefusal(network, spec.HostPort.Port)
		if !ok {
			message = prefix + message
		}
		return message, ok
	}
	if message, ok := refusal("", &group.Spec.Expose); !ok {
		return message, false
	}
	if message, ok := refusal("spec.voice.expose: ", voiceOwnExpose(network, group)); !ok {
		return message, false
	}
	return refusal("spec.bedrock.expose: ", bedrockExpose(group))
}
