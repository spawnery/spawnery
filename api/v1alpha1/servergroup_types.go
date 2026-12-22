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

package v1alpha1

import (
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ServerGroupType selects the operating mode of a group.
// +kubebuilder:validation:Enum=Ephemeral;Persistent;OnDemand
type ServerGroupType string

const (
	// ServerGroupEphemeral loses its state on stop: minigames and lobbies.
	ServerGroupEphemeral ServerGroupType = "Ephemeral"
	// ServerGroupPersistent keeps its world on a PVC: survival and creative.
	ServerGroupPersistent ServerGroupType = "Persistent"
	// ServerGroupOnDemand is a template whose members are asked for by name
	// rather than counted: one world per key, started when somebody asks and
	// gone when they are done. The group itself never creates one.
	ServerGroupOnDemand ServerGroupType = "OnDemand"
)

// +kubebuilder:validation:Enum=Required;DenyOnly
type JoinPermissionMode string

const (
	JoinPermissionRequired JoinPermissionMode = "Required"
	JoinPermissionDenyOnly JoinPermissionMode = "DenyOnly"
)

// JoinPermission is the permission that decides who may join a group's
// servers. It is read at runtime over the agent channel; changing it
// restarts no server.
type JoinPermission struct {
	// Node is the permission node. Empty means spawnery.join.<group name>.
	// +kubebuilder:validation:MaxLength=128
	// +kubebuilder:validation:Pattern=`^[a-z0-9_.-]+$`
	// +optional
	Node string `json:"node,omitempty"`

	// Mode Required admits only players who hold the node. DenyOnly admits
	// everyone except players for whom the node is explicitly set to false.
	// +kubebuilder:default=Required
	// +optional
	Mode JoinPermissionMode `json:"mode,omitempty"`
}

func (j *JoinPermission) ResolvedNode(group string) string {
	if j == nil {
		return ""
	}
	if j.Node != "" {
		return j.Node
	}
	return "spawnery.join." + group
}

func (j *JoinPermission) DenyOnly() bool {
	return j != nil && j.Mode == JoinPermissionDenyOnly
}

// AnnotationRetry on a ServerGroup resets its failure streak whenever its
// value changes. It is the way to retry after fixing a cause outside the
// group, such as a Secret or a registry, which moves nothing the operator
// reads.
const AnnotationRetry = "spawnery.cloud/retry"

// ScalingSpec drives slot-based scaling of ephemeral groups.
type ScalingSpec struct {
	// MinReplicas is the number of servers kept running at all times.
	// +kubebuilder:validation:Minimum=0
	MinReplicas int32 `json:"minReplicas"`

	// MaxReplicas caps the number of servers.
	// +kubebuilder:validation:Minimum=1
	MaxReplicas int32 `json:"maxReplicas"`

	// SpareSlots is the number of free player slots kept available, counted
	// in playable seats when the group sets playableSlots.
	// +kubebuilder:validation:Minimum=0
	SpareSlots int32 `json:"spareSlots"`

	// ScaleDownStabilizationSeconds is how long a server must be empty before
	// it is eligible for scale-down. In a group with spec.matches it must also
	// have held no match for as long.
	// +kubebuilder:default=300
	// +kubebuilder:validation:Minimum=0
	// +optional
	ScaleDownStabilizationSeconds int32 `json:"scaleDownStabilizationSeconds,omitempty"`
}

// RoutingStrategy is how the proxies pick a server for a joining player.
// +kubebuilder:validation:Enum=Spread;Fill
type RoutingStrategy string

const (
	// RoutingSpread sends a player to the least-loaded server.
	RoutingSpread RoutingStrategy = "Spread"
	// RoutingFill sends a player to the fullest server that still has room, so
	// the others empty and the autoscaler can retire them.
	RoutingFill RoutingStrategy = "Fill"
)

// ServerRoutingSpec controls how players are routed into the group's servers.
type ServerRoutingSpec struct {
	// Strategy is the routing rule. Fill packs players onto as few servers as
	// possible and leaves the rest empty for scale-down. Proxy images older
	// than 0.36.0 ignore it and keep spreading.
	// +kubebuilder:default=Spread
	// +optional
	Strategy RoutingStrategy `json:"strategy,omitempty"`
}

// MatchesSpec lets one server of a group host several short game rounds, so
// called matches, at once.
type MatchesSpec struct {
	// PerServer is how many matches one server carries at once.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=256
	PerServer int32 `json:"perServer"`

	// MinFreeHeap makes a server refuse a new match while its free heap is
	// below this. Unset, free heap is not looked at. A server that refused
	// three start orders in a row for heap is asked last and counts no free
	// match place until it accepts one.
	// +optional
	MinFreeHeap *resource.Quantity `json:"minFreeHeap,omitempty"`

	// SpareMatches is the free match places the group keeps on servers that
	// could take a match now. A server whose last three orders were refused
	// for heap has none. 0 keeps none, and the group then grows by its slots
	// and minReplicas only. Either way the group removes no server that runs
	// a match for lack of demand, and one retired while it holds a match
	// stays Ready and registered until its last match has ended or
	// spec.update.maxStaleSeconds ends them.
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=1024
	// +optional
	SpareMatches *int32 `json:"spareMatches,omitempty"`

	// Games is what this group may host. A game belongs to one group of a
	// network: when two list it, the older keeps it, and the younger carries
	// the GameConflict condition and hosts no match of it. A group being
	// deleted gives way to any other that lists the game. Removing a game,
	// or losing it to another group, ends its running matches on this
	// group's servers. Adding, removing, renaming or reordering games
	// restarts the group's servers through a rolling update, because the
	// operator passes the names to the pods as SPAWNERY_GAMES; a change to
	// maxPlayers, maxMatches, maxSeconds, rejoinSeconds or openMatches restarts
	// nothing. The first four apply to matches started afterwards, openMatches
	// at the operator's next look.
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=32
	Games []GameSpec `json:"games"`

	// SwitchSkipPlugins names plugins whose listeners do not hear the
	// PlayerQuitEvent and PlayerJoinEvent the agent replays when it switches
	// a player between two matches on one server; see the plugin API guide.
	// Typically plugins that tie state to the connection: a permissions
	// plugin, a protocol library, a version translator. A name is what the
	// server calls the plugin (Plugin.getName()): the name in its plugin.yml
	// with a space turned into an underscore, compared case-sensitively. The
	// operator passes the list to the pods
	// as SPAWNERY_SWITCH_SKIP_PLUGINS, so an edit restarts the group's
	// servers through a rolling update.
	// +listType=set
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=64
	// +kubebuilder:validation:items:Pattern=`^[A-Za-z0-9_.-]+$`
	// +optional
	SwitchSkipPlugins []string `json:"switchSkipPlugins,omitempty"`

	// AttachWorldsOf names an OnDemand group of the same network with
	// storage.backend ObjectStore. A plugin on this group's servers may then
	// attach that group's saved worlds by key, one server at a time, with
	// SpawneryApi.attachWorld. It needs the operator to run with --world-sync
	// and a game image of 0.44.0 or later. Setting, changing or removing it
	// restarts the group's servers through a rolling update, and so does a
	// change to the named group's storage.keep. A server refuses to attach a
	// world that holds a file outside the storage.keep it started with, since
	// its next snapshot would drop that file.
	// +kubebuilder:validation:MaxLength=63
	// +optional
	AttachWorldsOf string `json:"attachWorldsOf,omitempty"`
}

// GameSpec describes one game a group hosts matches of.
type GameSpec struct {
	// Name is what a match of this game is asked for by. A match is named
	// <name>-<number>.
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:MaxLength=40
	Name string `json:"name"`

	// MaxPlayers is the seats of one match. It may not exceed
	// spec.maxPlayers, which stays the limit of the whole server.
	// +kubebuilder:validation:Minimum=1
	MaxPlayers int32 `json:"maxPlayers"`

	// MaxMatches is a ceiling on the live matches of this game. Unset, there
	// is none. While the operator moves a waiting match off an outdated server,
	// the game can briefly hold one match more.
	// +kubebuilder:validation:Minimum=1
	// +optional
	MaxMatches *int32 `json:"maxMatches,omitempty"`

	// MaxSeconds is how long a match may live, counted from when it was
	// ordered, before its server ends it. 0 means no limit. A server retired
	// or outdated while it runs such a match then waits for it without bound
	// unless the group sets spec.update.maxStaleSeconds. WhenEmpty does not
	// allow that field, so under it the roll does not finish while such a
	// match runs.
	// +kubebuilder:default=3600
	// +kubebuilder:validation:Minimum=0
	// +optional
	MaxSeconds *int32 `json:"maxSeconds,omitempty"`

	// RejoinSeconds is how long a player's seat survives a disconnect. A seat
	// is the record that a player belongs to a match, and it is what lets them
	// log in to the match's server. During this time the seat still counts
	// against the game's maxPlayers, and the player can come back to it. The
	// time also covers a player whom a leaving proxy hands to another proxy.
	// 0 ends the seat with the disconnect.
	// +kubebuilder:default=60
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=3600
	// +optional
	RejoinSeconds *int32 `json:"rejoinSeconds,omitempty"`

	// OpenMatches is how many matches of this game the operator keeps waiting
	// for players. When fewer wait, it starts one the way startMatch does, so
	// players arriving find a match to join. 0 leaves starting matches to
	// whichever plugin calls startMatch. A network whose plugin starts its own
	// matches sets 0: otherwise every round costs an extra start and end, and
	// under maxMatches the operator's match takes the slot the plugin's
	// startMatch needs. Matches beyond this number, after a lowered value, an
	// operator restart or a late report, are ended only when they are empty
	// and the operator started them itself, never one with a player seated or
	// one a plugin started.
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=16
	// +optional
	OpenMatches *int32 `json:"openMatches,omitempty"`
}

// SpareMatchPlaces is SpareMatches with its default applied.
func (m *MatchesSpec) SpareMatchPlaces() int32 {
	if m.SpareMatches == nil {
		return 1
	}
	return *m.SpareMatches
}

// LifetimeSeconds is MaxSeconds with its default applied; 0 means no limit.
func (g *GameSpec) LifetimeSeconds() int32 {
	if g.MaxSeconds == nil {
		return 3600
	}
	return *g.MaxSeconds
}

// RejoinWindowSeconds is RejoinSeconds with its default applied.
func (g *GameSpec) RejoinWindowSeconds() int32 {
	if g.RejoinSeconds == nil {
		return 60
	}
	return *g.RejoinSeconds
}

// WaitingMatches is OpenMatches with its default applied.
func (g *GameSpec) WaitingMatches() int32 {
	if g.OpenMatches == nil {
		return 1
	}
	return *g.OpenMatches
}

// UpdateStrategy is how a changeover replaces stale servers. A persistent
// group restarts a stale ordinal in place, one at a time.
// +kubebuilder:validation:Enum=RollingUpdate;WhenEmpty
type UpdateStrategy string

const (
	// UpdateRollingUpdate retires stale servers whether or not they have
	// players; the players stay until they leave.
	UpdateRollingUpdate UpdateStrategy = "RollingUpdate"
	// UpdateWhenEmpty retires only stale servers known to be empty. An
	// occupied stale server stays Ready and joinable until it empties.
	UpdateWhenEmpty UpdateStrategy = "WhenEmpty"
)

// UpdateSpec controls how an ephemeral group rolls out a new generation. A
// persistent group takes only the strategy.
// +kubebuilder:validation:XValidation:rule="!has(self.strategy) || self.strategy != 'WhenEmpty' || !has(self.maxStaleSeconds) || self.maxStaleSeconds == 0",message="spec.update.maxStaleSeconds must be 0 with strategy WhenEmpty: it drains the occupied servers WhenEmpty leaves alone"
type UpdateSpec struct {
	// Strategy is how stale servers are replaced. WhenEmpty retires only
	// servers known to be empty; in a group with spec.matches that means
	// servers without a match.
	// +kubebuilder:default=RollingUpdate
	// +optional
	Strategy UpdateStrategy `json:"strategy,omitempty"`

	// MaxUnavailable is how many servers may be draining or terminating at the
	// same time because of a generation change.
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=1
	// +optional
	MaxUnavailable int32 `json:"maxUnavailable,omitempty"`

	// MaxStaleSeconds forces an active drain of stale servers after this many
	// seconds. 0 means stale servers are never actively emptied. The window
	// also bounds any other retirement, and on a match host still waiting for
	// its matches it ends them before the drain.
	// +kubebuilder:default=0
	// +kubebuilder:validation:Minimum=0
	// +optional
	MaxStaleSeconds int32 `json:"maxStaleSeconds,omitempty"`

	// MinAvailable is how many servers must stay joinable while the group
	// changes over: Ready, registered, door open, and not on their way out,
	// of either generation. The group builds one extra server at a time to
	// keep it. Unset keeps no floor beyond one Ready server of the current
	// generation.
	// +kubebuilder:validation:Minimum=1
	// +optional
	MinAvailable *int32 `json:"minAvailable,omitempty"`
}

// DrainSpec bounds how long players may be moved off a server.
type DrainSpec struct {
	// TimeoutSeconds is the upper bound for the drain.
	// +kubebuilder:validation:Minimum=1
	TimeoutSeconds int32 `json:"timeoutSeconds"`
}

type StorageBackend string

const (
	StorageBackendClaim       StorageBackend = "Claim"
	StorageBackendObjectStore StorageBackend = "ObjectStore"
)

// RetentionSpec keeps older generations of an ObjectStore world, with the
// prune options of Proxmox Backup Server.
type RetentionSpec struct {
	// Last keeps the newest generations; the current one counts as one.
	// +kubebuilder:validation:Minimum=0
	// +optional
	Last int32 `json:"last,omitempty"`
	// Hourly keeps the newest generation of each of that many hours.
	// +kubebuilder:validation:Minimum=0
	// +optional
	Hourly int32 `json:"hourly,omitempty"`
	// Daily keeps the newest generation of each of that many days.
	// +kubebuilder:validation:Minimum=0
	// +optional
	Daily int32 `json:"daily,omitempty"`
	// Weekly keeps the newest generation of each of that many ISO weeks.
	// +kubebuilder:validation:Minimum=0
	// +optional
	Weekly int32 `json:"weekly,omitempty"`
	// Monthly keeps the newest generation of each of that many months.
	// +kubebuilder:validation:Minimum=0
	// +optional
	Monthly int32 `json:"monthly,omitempty"`
	// Yearly keeps the newest generation of each of that many years.
	// +kubebuilder:validation:Minimum=0
	// +optional
	Yearly int32 `json:"yearly,omitempty"`
	// MaxAgeDays drops an older generation, whatever the counts keep, once
	// the generation that replaced it is older than that many days. The
	// operator applies it hourly to worlds nobody plays. Unset, no limit;
	// at most 36500, a hundred years.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=36500
	// +optional
	MaxAgeDays int32 `json:"maxAgeDays,omitempty"`
}

// StorageSpec describes where a persistent or on-demand group keeps its
// members' worlds: a PersistentVolumeClaim per member, or the object store.
// +kubebuilder:validation:XValidation:rule="!has(self.replace) || has(self.keep)",message="spec.storage.replace needs spec.storage.keep"
// +kubebuilder:validation:XValidation:rule="!has(self.replace) || !has(self.keep) || self.replace.all(r, !(r in self.keep))",message="a path cannot be in both spec.storage.keep and spec.storage.replace"
// +kubebuilder:validation:XValidation:rule="!has(self.retention) || (has(self.backend) && self.backend == 'ObjectStore')",message="spec.storage.retention needs spec.storage.backend ObjectStore"
type StorageSpec struct {
	// Backend is where a member's world lives between runs. Claim, the
	// default, keeps it on a PersistentVolumeClaim per member. ObjectStore
	// keeps it in the object store configured for the operator (chart value
	// worldSync) and gives /data from a directory on the node that runs the
	// member; it needs type OnDemand or Persistent and keep, and
	// synchronises exactly what keep matches. It also needs spawnery's game images 0.24.3 or later,
	// whose bootstrapper holds the server until the world is on disk and
	// whose entrypoint leaves the node agent's files alone: an older or a
	// custom image starts on a half-downloaded world and can corrupt it, or
	// fails to resume a world at all. Size, storageClassName, accessModes and
	// annotations are ignored under ObjectStore and stay valid for switching
	// back. The backend is immutable on a Persistent group and may change
	// either way on an OnDemand one; nothing is moved across.
	// +kubebuilder:validation:Enum=Claim;ObjectStore
	// +optional
	Backend StorageBackend `json:"backend,omitempty"`

	// Size of each new claim. Raising it grows existing claims up to the new
	// size (needs allowVolumeExpansion on the StorageClass); lowering it
	// changes only claims created afterwards and never shrinks one. A claim
	// larger than this, grown by hand or by an autoresizer, is left alone.
	Size resource.Quantity `json:"size"`

	// Annotations are copied onto each data claim when it is created, e.g. for
	// a volume autoresizer's per-claim ceiling. Existing claims are not changed.
	// +kubebuilder:validation:MaxProperties=64
	// +kubebuilder:validation:XValidation:rule="self.all(k, k.matches('^([A-Za-z0-9]([-A-Za-z0-9]*[A-Za-z0-9])?(\\\\.[A-Za-z0-9]([-A-Za-z0-9]*[A-Za-z0-9])?)*/)?[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?$') && k.split('/')[size(k.split('/')) - 1].size() <= 63 && (!k.contains('/') || k.split('/')[0].size() <= 253))",message="every key must be a valid Kubernetes annotation key: an optional DNS subdomain prefix and '/', then a name of at most 63 characters"
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`

	// StorageClassName is immutable once set.
	// +optional
	StorageClassName *string `json:"storageClassName,omitempty"`

	// AccessModes are immutable once set.
	// +kubebuilder:default={ReadWriteOnce}
	// +optional
	AccessModes []corev1.PersistentVolumeAccessMode `json:"accessModes,omitempty"`

	// Keep lists the paths on the data claim, relative to /data, that survive
	// a start. When set, each start first deletes everything on the claim that
	// no entry matches, then renders and copies as before. Unset, everything
	// is kept.
	//
	// An entry is a path whose segments may use * and ? (path.Match per
	// segment). A matched directory is kept whole. Mount points, their parent
	// directories and the root lost+found are never deleted. The start is
	// refused when a path no entry keeps is, or holds, a level.dat* file, a
	// region directory or an .mca file, unless extraFiles and extraPlugins
	// ship every file and directory at and below it at the same path, which
	// the copy then writes back, or a replace entry matches it.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=256
	// +kubebuilder:validation:items:XValidation:rule="!self.startsWith('/') && !self.contains('[') && !self.contains(']') && !self.contains('\\\\') && !self.contains('\\n') && !self.contains('\\r') && self.split('/').all(s, s != '' && s != '.' && s != '..')",message="a keep entry is a relative path without [ ] \\, line breaks or empty, . and .. segments"
	// +optional
	Keep []string `json:"keep,omitempty"`

	// Replace lists paths on the data claim, relative to /data, that the
	// sources own. A start deletes them like any other path keep does not
	// match, without the check for worlds, and the copy after it writes
	// back what extraFiles and extraPlugins ship now. Meant for world
	// templates the server copies from and never loads, whose shipped form
	// changes between releases. Same syntax as keep; where both match, keep
	// wins. Needs keep.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=256
	// +kubebuilder:validation:items:XValidation:rule="!self.startsWith('/') && !self.contains('[') && !self.contains(']') && !self.contains('\\\\') && !self.contains('\\n') && !self.contains('\\r') && self.split('/').all(s, s != '' && s != '.' && s != '..')",message="a replace entry is a relative path without [ ] \\, line breaks or empty, . and .. segments"
	// +optional
	Replace []string `json:"replace,omitempty"`

	// Retention keeps older generations of each member's world restorable,
	// with the prune options of Proxmox Backup Server, applied in the order
	// last, hourly, daily, weekly, monthly, yearly. Each counts only periods
	// that hold a generation and skips a period an earlier option already
	// kept one from. Periods are UTC. The current generation is always kept
	// and counts as one of last. Unset, or all zero, a world keeps only its
	// current generation. A change reaches each world at its next upload and
	// restarts no member. Needs backend ObjectStore.
	// +optional
	Retention *RetentionSpec `json:"retention,omitempty"`
}

// MemberResourcesSpec bounds what a startServer call may choose for one
// member of an OnDemand group.
// +kubebuilder:validation:XValidation:rule="'memory' in self.max",message="spec.memberResources.max.memory is required"
// +kubebuilder:validation:XValidation:rule="!('memory' in self.max) || !has(self.nonHeap) || quantity(string(self.max['memory'])).isGreaterThan(quantity(string(self.nonHeap)))",message="spec.memberResources.max.memory must be above nonHeap"
type MemberResourcesSpec struct {
	// Max bounds every request and every limit a start sets, and the group's
	// own spec.resources combined with them. memory is required, cpu is
	// optional; a resource not named here cannot be set at a start.
	Max corev1.ResourceList `json:"max"`

	// NonHeap is what a member's JVM holds outside the heap. When a start sets
	// a memory limit and no heap, the heap is the limit minus NonHeap.
	// +kubebuilder:default="2Gi"
	// +optional
	NonHeap *resource.Quantity `json:"nonHeap,omitempty"`
}

// ServerGroupSpec describes a group of Minecraft servers.
// +kubebuilder:validation:XValidation:rule="self.type == oldSelf.type",message="spec.type is immutable"
// +kubebuilder:validation:XValidation:rule="self.type != 'Ephemeral' || !has(self.storage)",message="spec.storage is not allowed for type Ephemeral"
// +kubebuilder:validation:XValidation:rule="self.type != 'Ephemeral' || !has(self.replicas)",message="spec.replicas is not allowed for type Ephemeral"
// +kubebuilder:validation:XValidation:rule="self.type != 'Ephemeral' || has(self.scaling)",message="spec.scaling is required for type Ephemeral"
// +kubebuilder:validation:XValidation:rule="self.type != 'Persistent' || !has(self.scaling)",message="spec.scaling is not allowed for type Persistent"
// +kubebuilder:validation:XValidation:rule="self.type != 'Persistent' || !has(self.update) || !has(self.update.maxUnavailable) || self.update.maxUnavailable == 1",message="spec.update.maxUnavailable must be 1 for type Persistent: one ordinal is down at a time"
// +kubebuilder:validation:XValidation:rule="self.type != 'Persistent' || !has(self.update) || !has(self.update.maxStaleSeconds) || self.update.maxStaleSeconds == 0",message="spec.update.maxStaleSeconds must be 0 for type Persistent: a persistent server is never drained for staleness"
// +kubebuilder:validation:XValidation:rule="self.type != 'Persistent' || !has(self.update) || !has(self.update.minAvailable)",message="spec.update.minAvailable is not allowed for type Persistent: a persistent group builds no extra server"
// +kubebuilder:validation:XValidation:rule="self.type != 'Persistent' || has(self.storage)",message="spec.storage is required for type Persistent"
// +kubebuilder:validation:XValidation:rule="self.type != 'Persistent' || has(self.replicas)",message="spec.replicas is required for type Persistent"
// +kubebuilder:validation:XValidation:rule="self.type != 'OnDemand' || !has(self.scaling)",message="spec.scaling is not allowed for type OnDemand"
// +kubebuilder:validation:XValidation:rule="self.type != 'OnDemand' || !has(self.replicas)",message="spec.replicas is not allowed for type OnDemand"
// +kubebuilder:validation:XValidation:rule="self.type != 'OnDemand' || !has(self.routing)",message="spec.routing is not allowed for type OnDemand: its members are addressed by name, not routed into"
// +kubebuilder:validation:XValidation:rule="self.type != 'OnDemand' || !has(self.update)",message="spec.update is not allowed for type OnDemand"
// +kubebuilder:validation:XValidation:rule="self.type != 'OnDemand' || has(self.storage)",message="spec.storage is required for type OnDemand"
// +kubebuilder:validation:XValidation:rule="self.type != 'OnDemand' || has(self.maxInstances)",message="spec.maxInstances is required for type OnDemand"
// +kubebuilder:validation:XValidation:rule="self.type == 'OnDemand' || !has(self.maxInstances)",message="spec.maxInstances is only allowed for type OnDemand"
// +kubebuilder:validation:XValidation:rule="self.type != 'OnDemand' || !has(self.changeoverStage) || self.changeoverStage == 0",message="spec.changeoverStage is not allowed for type OnDemand"
// +kubebuilder:validation:XValidation:rule="!has(self.scaling) || self.scaling.minReplicas <= self.scaling.maxReplicas",message="scaling.minReplicas must not exceed scaling.maxReplicas"
// +kubebuilder:validation:XValidation:rule="!has(self.update) || !has(self.update.minAvailable) || !has(self.scaling) || self.update.minAvailable < self.scaling.maxReplicas",message="spec.update.minAvailable must be less than spec.scaling.maxReplicas: keeping the floor needs room for one extra server"
// +kubebuilder:validation:XValidation:rule="!has(self.storage) || !has(oldSelf.storage) || (has(self.storage.storageClassName) == has(oldSelf.storage.storageClassName) && (!has(self.storage.storageClassName) || self.storage.storageClassName == oldSelf.storage.storageClassName))",message="storage.storageClassName is immutable"
// +kubebuilder:validation:XValidation:rule="!has(self.storage) || !has(oldSelf.storage) || self.storage.accessModes == oldSelf.storage.accessModes",message="storage.accessModes is immutable"
// +kubebuilder:validation:XValidation:rule="!has(self.storage) || !has(self.storage.backend) || self.storage.backend != 'ObjectStore' || ((self.type == 'OnDemand' || self.type == 'Persistent') && has(self.storage.keep))",message="storage.backend ObjectStore needs type OnDemand or Persistent, and storage.keep"
// +kubebuilder:validation:XValidation:rule="self.type != 'Persistent' || ((has(self.storage) && has(self.storage.backend) ? self.storage.backend : 'Claim') == (has(oldSelf.storage) && has(oldSelf.storage.backend) ? oldSelf.storage.backend : 'Claim'))",message="storage.backend is immutable for type Persistent: a new backend would start every ordinal on a world it does not hold; see the persistent-worlds guide for moving a world"
// +kubebuilder:validation:XValidation:rule="self.type == 'OnDemand' || !has(self.memberResources)",message="spec.memberResources is only allowed for type OnDemand"
// +kubebuilder:validation:XValidation:rule="!has(self.playableSlots) || (self.playableSlots >= 1 && self.playableSlots <= self.maxPlayers)",message="spec.playableSlots must be between 1 and spec.maxPlayers"
// +kubebuilder:validation:XValidation:rule="self.type == 'Ephemeral' || !has(self.matches)",message="spec.matches is only allowed for type Ephemeral"
// +kubebuilder:validation:XValidation:rule="!has(self.matches) || (!has(self.playableSlots) && (!has(self.enforcePlayableSlots) || !self.enforcePlayableSlots))",message="spec.playableSlots and spec.enforcePlayableSlots are not allowed with spec.matches: a match's seats are its game's maxPlayers"
// +kubebuilder:validation:XValidation:rule="!has(self.matches) || self.matches.games.all(g, g.maxPlayers <= self.maxPlayers)",message="a game's maxPlayers must not exceed spec.maxPlayers"
// +kubebuilder:validation:XValidation:rule="has(self.software) || (has(self.image) && size(self.image) > 0)",message="one of spec.software and spec.image must be set"
// +kubebuilder:validation:XValidation:rule="!has(self.software) || self.software.type != 'velocity'",message="spec.software.type velocity is for a ProxyGroup"
type ServerGroupSpec struct {
	// NetworkRef names the Network this group belongs to.
	NetworkRef ObjectRef `json:"networkRef"`

	// Type selects ephemeral, persistent or on-demand operation. Immutable.
	Type ServerGroupType `json:"type"`

	// Image is the single-build Paper image when software is unset, and a
	// digest reference is recommended. With software set it names the runtime
	// image to use instead of the operator's default.
	// +optional
	Image string `json:"image,omitempty"`

	// Software names the server software to run, fetched and prepared by the
	// operator. Unset, the image carries the server and decides what runs.
	// Editing it rolls the group.
	// +optional
	Software *SoftwareSpec `json:"software,omitempty"`

	// MaxPlayers is the player capacity of a single server of this group.
	// +kubebuilder:validation:Minimum=1
	MaxPlayers int32 `json:"maxPlayers"`

	// PlayableSlots is how many seats of each server count as capacity: what
	// spareSlots, status.freeSlots and a connect to the group measure. Unset,
	// every seat up to maxPlayers counts. A plugin can set its own server's
	// figure at runtime, which wins over this one.
	//
	// maxPlayers stays the limit a server enforces, so the seats between the
	// two are room for players the group is not sized by, such as spectators --
	// unless enforcePlayableSlots makes this number the limit too.
	// +optional
	PlayableSlots *int32 `json:"playableSlots,omitempty"`

	// EnforcePlayableSlots refuses a login once a server holds as many players
	// as its playable slots, except for players with the permission
	// spawnery.join.full.<group>, who never take a seat. Read at runtime over
	// the agent channel; changing it restarts no server.
	// +optional
	EnforcePlayableSlots bool `json:"enforcePlayableSlots,omitempty"`

	// JoinPermission limits who may join this group's servers. A proxy routes
	// a player around a group they may not join; the server refuses the login.
	// On an OnDemand group only the proxy checks it. Agents older than 0.18.0
	// ignore the rule, so the game and proxy images must carry 0.18.0 or later.
	// +optional
	JoinPermission *JoinPermission `json:"joinPermission,omitempty"`

	// Replicas is the fixed number of persistent servers. Ephemeral groups are
	// sized by scaling instead.
	//
	// Lowering it takes the top ordinal whoever is on it. Its players are
	// moved by the ordinary drain, and anyone still connected when
	// spec.drain.timeoutSeconds passes is disconnected with the pod. Empty the
	// ordinal first or raise spec.drain.timeoutSeconds beforehand.
	// +kubebuilder:validation:Minimum=0
	// +optional
	Replicas *int32 `json:"replicas,omitempty"`

	// MaxInstances is how many members this group may have at once.
	//
	// A fleet ceiling, not a per-player quota. Zero closes the group: new
	// starts are refused and every world stays where it is. Required, with no
	// default.
	// +kubebuilder:validation:Minimum=0
	// +optional
	MaxInstances *int32 `json:"maxInstances,omitempty"`

	// Resources overrides Network.spec.defaults.resources.
	// +optional
	Resources *corev1.ResourceRequirements `json:"resources,omitempty"`

	// MemberResources lets a startServer call choose resources for one member,
	// within these bounds. Without it a start may not set any value. Only for
	// type OnDemand.
	// +optional
	MemberResources *MemberResourcesSpec `json:"memberResources,omitempty"`

	// Scheduling overrides Network.spec.defaults.scheduling.
	// +optional
	Scheduling *Scheduling `json:"scheduling,omitempty"`

	// Mounts are extra ConfigMap, Secret and PersistentVolumeClaim mounts.
	// +optional
	// +listType=map
	// +listMapKey=name
	Mounts []Mount `json:"mounts,omitempty"`

	// Env are extra environment variables for the server container, appended
	// to the ones the operator sets. A name may not begin with SPAWNERY_.
	//
	// JVM options go in JAVA_TOOL_OPTIONS. The entrypoint's own command-line
	// flags win over the same option there, so a group can add a -D but not
	// displace the heap and GC flags.
	//
	// Editing it replaces every server of the group, like an image bump. A
	// valueFrom reference is digested, not its value: rotating the Secret or
	// ConfigMap reaches only new pods.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:XValidation:rule="self.all(e, !e.name.startsWith('SPAWNERY_'))",message="the SPAWNERY_ prefix is reserved for the environment variables the operator sets itself"
	Env []corev1.EnvVar `json:"env,omitempty"`

	// DisplayName is what this group is called where a person reads it:
	// a scoreboard, a chat message, a playtime key.
	//
	// The operator carries it and reads none of it. Empty, a plugin shows the
	// group's own name.
	// +optional
	// +kubebuilder:validation:MaxLength=64
	DisplayName string `json:"displayName,omitempty"`

	// Attributes is what plugins are told about this group. See
	// GroupAttributes. Editing it replaces and restarts nothing.
	// +optional
	Attributes GroupAttributes `json:"attributes,omitempty"`

	// ExtraPlugins names a volume whose plugins and their configuration are
	// copied into this group's servers on every start. See ExtraPlugins.
	// +optional
	ExtraPlugins *ExtraPlugins `json:"extraPlugins,omitempty"`

	// ExtraFiles names a volume whose tree is copied into this group's
	// servers on every start, replacing what the server wrote there. A world
	// does not belong in it. See ExtraFiles.
	// +optional
	ExtraFiles *ExtraFiles `json:"extraFiles,omitempty"`

	// Substitution fills placeholders in the files the entrypoint copies from
	// extraPlugins and extraFiles. See Substitution.
	// +optional
	Substitution *Substitution `json:"substitution,omitempty"`

	// ConfigOverlay names a ConfigMap whose keys are configuration files to
	// merge over the rendered defaults — "server.properties",
	// "paper-global.yml" or "paper-world-defaults.yml", in the target's own
	// dialect. Any other key is refused.
	//
	// paper-world-defaults.yml is written only when an overlay names it, and
	// this is its only route: a mount under /data/config keeps the server
	// from starting.
	//
	// It outranks the rendered defaults and is outranked by the operationally
	// critical fields.
	//
	// A key Paper does not declare is refused, since Paper silently ignores
	// it. The declared keys come from its captured default configuration, so a
	// Paper bump can refuse a new key until that capture is updated.
	// server.properties keys are not checked.
	// +optional
	ConfigOverlay *ObjectRef `json:"configOverlay,omitempty"`

	// Scaling configures slot-based scaling. Ephemeral only. Editing it
	// replaces no server.
	// +optional
	Scaling *ScalingSpec `json:"scaling,omitempty"`

	// ChangeoverStage orders this group's changeover against the network's
	// other groups: a group waits while any group of a lower stage is still
	// changing over. Groups of one stage change over together, within
	// Network.spec.update.maxConcurrentChangeovers. Not for type OnDemand.
	// +optional
	ChangeoverStage int32 `json:"changeoverStage,omitempty"`

	// Update configures the rolling update. Ephemeral groups take all of it,
	// Persistent groups only strategy, OnDemand groups refuse it.
	// +optional
	Update *UpdateSpec `json:"update,omitempty"`

	// Routing configures how players are routed into the group's servers.
	// Not for type OnDemand.
	// +optional
	Routing *ServerRoutingSpec `json:"routing,omitempty"`

	// Matches lets one server of this group host several matches at once.
	// Ephemeral only, and not together with playableSlots or
	// enforcePlayableSlots. The game images must come from the release that
	// ships matches or a later one; a server on an older image is never given
	// one.
	// +optional
	Matches *MatchesSpec `json:"matches,omitempty"`

	// Storage configures where members' worlds live: a claim per member, or
	// the object store with backend ObjectStore. Persistent and OnDemand only.
	// +optional
	Storage *StorageSpec `json:"storage,omitempty"`

	// Drain bounds how long players may be moved off a server.
	// +kubebuilder:default={timeoutSeconds:60}
	// +optional
	Drain *DrainSpec `json:"drain,omitempty"`

	// TerminationGracePeriodSeconds is the time the pod gets to save its world.
	// +kubebuilder:default=60
	// +kubebuilder:validation:Minimum=1
	// +optional
	TerminationGracePeriodSeconds int64 `json:"terminationGracePeriodSeconds,omitempty"`

	// FailedRetentionSeconds is how long a Failed server is kept for diagnosis.
	// A Pending pod of a Failed server is stopped at once, so it neither holds
	// its requests on a node nor takes room that frees up ahead of the server
	// that replaces it; a pod that comes up after its server failed is stopped
	// as soon as another server of the group is Ready. The Server object stays
	// for the retention.
	// +kubebuilder:default=3600
	// +kubebuilder:validation:Minimum=0
	// +optional
	FailedRetentionSeconds int32 `json:"failedRetentionSeconds,omitempty"`

	// FinishedRetentionSeconds is how long a Finished server is kept.
	// +kubebuilder:default=300
	// +kubebuilder:validation:Minimum=0
	// +optional
	FinishedRetentionSeconds int32 `json:"finishedRetentionSeconds,omitempty"`
}

// ServerGroupStatus is the observed state of a ServerGroup.
type ServerGroupStatus struct {
	// Phase says whether players can join: Ready means the group's *floor* is
	// met -- spec.replicas for a persistent group, spec.scaling.minReplicas
	// for an ephemeral one -- not that every server the scaler decided to run
	// is up. Compare readyReplicas against replicas for that, or see the
	// Progressing condition.
	// +optional
	Phase string `json:"phase,omitempty"`

	// Replicas is the number of Server objects owned by this group.
	// +optional
	Replicas int32 `json:"replicas"`

	// ReadyReplicas is the number of servers in phase Ready.
	// +optional
	ReadyReplicas int32 `json:"readyReplicas"`

	// OnlinePlayers is the sum of players across all ready servers.
	// +optional
	OnlinePlayers int32 `json:"onlinePlayers"`

	// FreeSlots is the number of seats a proxy can send a player to right
	// now: the free playable seats of servers that are Ready, in the proxies'
	// routing tables, accepting joins, and rendered under the group's current
	// spec. It is the scaler's input.
	// +optional
	FreeSlots int32 `json:"freeSlots"`

	// Matches is the number of live matches on this group's servers, those
	// ordered and not yet reported included. Absent on a group without
	// spec.matches.
	// +optional
	Matches *int32 `json:"matches,omitempty"`

	// FreeMatchPlaces is how many more matches the group's servers could
	// start now, the figure the removal of a current server must leave at
	// spec.matches.spareMatches. It counts no place on a server that is not Ready or not registered,
	// whose pod is gone or whose agent has gone quiet, that is closed to
	// joins, that refused its last three start orders for heap, or that has
	// not reported its matches since the operator started; nor on one that
	// is retiring, held or on a departing node, or whose removal or
	// retirement the operator has already ordered. A server of an older spec
	// counts only while the group's update waits for its turn in the
	// network's changeover budget. While the operator cannot size the group,
	// as when its Network is missing, specs are not compared and every
	// server counts as current. Absent on a group without spec.matches.
	// +optional
	FreeMatchPlaces *int32 `json:"freeMatchPlaces,omitempty"`

	// Games is each game of spec.matches in the order listed, with the matches
	// of it the operator keeps waiting for players. Absent on a group without
	// spec.matches.
	// +optional
	// +listType=map
	// +listMapKey=name
	Games []GameStatus `json:"games,omitempty"`

	// BoostedReplicas is how much of this group's current floor comes from
	// ScaleBoost objects rather than from spec.scaling.minReplicas.
	// +optional
	BoostedReplicas int32 `json:"boostedReplicas"`

	// PinnedReplicas is the size an Exact ScaleBoost holds this group at,
	// which can be 0. Absent while no pin holds.
	// +optional
	PinnedReplicas *int32 `json:"pinnedReplicas,omitempty"`

	// PinnedUntil is when that pin ends. Absent without a pin, and for a pin
	// without an end.
	// +optional
	PinnedUntil *metav1.Time `json:"pinnedUntil,omitempty"`

	// ObservedGeneration is the spec generation this status was computed from.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// ConsecutiveFailures counts *rounds* in which at least one server failed
	// to start, with no success since. One pass adds one however many servers
	// it saw fail.
	// +optional
	ConsecutiveFailures int32 `json:"consecutiveFailures,omitempty"`

	// LastFailureAt is the newest status.failedAt this group has counted. It
	// is what makes the count idempotent across resyncs, and the instant the
	// backoff window runs from.
	// +optional
	LastFailureAt *metav1.Time `json:"lastFailureAt,omitempty"`

	// FailureStreakKey identifies what the servers counted in
	// consecutiveFailures started with: the desired pod hash, the
	// configOverlay ConfigMap's resourceVersion and the spawnery.cloud/retry
	// annotation. The streak is reset when any of them moves, and by nothing
	// else. Opaque; compare it, never parse it.
	// +optional
	FailureStreakKey string `json:"failureStreakKey,omitempty"`

	// Changeover is this group's changeover as the network's budget sees it;
	// written by its own reconcile and read by its siblings'.
	// +optional
	// +kubebuilder:validation:Enum="";Waiting;Begun;Deferred
	Changeover ChangeoverState `json:"changeover,omitempty"`

	// Software is the build the pods are made from, with latest resolved.
	// Absent without spec.software.
	// +optional
	Software *SoftwareStatus `json:"software,omitempty"`

	// Conditions follow the standard Kubernetes condition contract.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// GameStatus is what the operator sees of one game of a ServerGroup.
type GameStatus struct {
	// Name is the game's name, as in spec.matches.games.
	Name string `json:"name"`

	// OpenMatches is spec.matches.games[].openMatches with its default applied.
	OpenMatches int32 `json:"openMatches"`

	// Waiting is how many matches of the game wait for players now: starting,
	// or open with a free seat, on a server a player can be sent to. It is 0
	// for a game the operator has not looked at yet and for one that an older
	// group of the namespace also lists and so owns.
	Waiting int32 `json:"waiting"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=mcgroup
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=`.spec.type`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Ready",type=integer,JSONPath=`.status.readyReplicas`
// +kubebuilder:printcolumn:name="Replicas",type=integer,JSONPath=`.status.replicas`
// +kubebuilder:printcolumn:name="Players",type=integer,JSONPath=`.status.onlinePlayers`
// +kubebuilder:printcolumn:name="Free Slots",type=integer,JSONPath=`.status.freeSlots`
// +kubebuilder:printcolumn:name="Boosted",type=integer,JSONPath=`.status.boostedReplicas`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// ServerGroup is a group of interchangeable Minecraft servers.
type ServerGroup struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ServerGroupSpec   `json:"spec,omitempty"`
	Status ServerGroupStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ServerGroupList contains a list of ServerGroup.
type ServerGroupList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ServerGroup `json:"items"`
}

func (g *ServerGroup) RoutingStrategy() RoutingStrategy {
	if g.Spec.Routing == nil || g.Spec.Routing.Strategy == "" {
		return RoutingSpread
	}
	return g.Spec.Routing.Strategy
}

func (g *ServerGroup) IsEphemeral() bool {
	return g.Spec.Type == ServerGroupEphemeral
}

// IsOnDemand reports whether this group's members are asked for by name.
func (g *ServerGroup) IsOnDemand() bool {
	return g.Spec.Type == ServerGroupOnDemand
}

func (g *ServerGroup) HostsMatches() bool {
	return g.IsEphemeral() && g.Spec.Matches != nil
}

// AttachesWorldsOf is spec.matches.attachWorldsOf, or "".
func (g *ServerGroup) AttachesWorldsOf() string {
	if !g.HostsMatches() {
		return ""
	}
	return g.Spec.Matches.AttachWorldsOf
}

func (g *ServerGroup) UsesObjectStore() bool {
	return g.Spec.Storage != nil && g.Spec.Storage.Backend == StorageBackendObjectStore
}

// WorldRetention converts to worldsync.Retention field for field.
func (g *ServerGroup) WorldRetention() RetentionSpec {
	if !g.UsesObjectStore() || g.Spec.Storage.Retention == nil {
		return RetentionSpec{}
	}
	return *g.Spec.Storage.Retention
}

// UsesClaim reports whether members get a data claim of their own.
func (g *ServerGroup) UsesClaim() bool {
	return !g.IsEphemeral() && !g.UsesObjectStore()
}

// DesiredReplicas is the number of servers the group must have at minimum. For
// an ephemeral group it is the floor only; DecideSize decides the actual size.
func (g *ServerGroup) DesiredReplicas() int32 {
	if g.IsEphemeral() {
		if g.Spec.Scaling == nil {
			return 0
		}
		return g.Spec.Scaling.MinReplicas
	}
	if g.IsOnDemand() {
		return 0
	}
	if g.Spec.Replicas == nil {
		return 0
	}
	return *g.Spec.Replicas
}

func (g *ServerGroup) DrainTimeout() time.Duration {
	if g.Spec.Drain == nil {
		return 60 * time.Second
	}
	return time.Duration(g.Spec.Drain.TimeoutSeconds) * time.Second
}

func (g *ServerGroup) FailedRetention() time.Duration {
	return time.Duration(g.Spec.FailedRetentionSeconds) * time.Second
}

func (g *ServerGroup) FinishedRetention() time.Duration {
	return time.Duration(g.Spec.FinishedRetentionSeconds) * time.Second
}

// UpdateMaxUnavailable is how many servers a rolling update may have
// unavailable at once. With spec.update unset its +kubebuilder:default=1 never
// applies, so the 0 is floored here; a 0 would block every roll.
// selectRetirement floors its own copy again, for callers that bypass this.
func (g *ServerGroup) UpdateMaxUnavailable() int32 {
	if g.Spec.Update == nil || g.Spec.Update.MaxUnavailable < 1 {
		return 1
	}
	return g.Spec.Update.MaxUnavailable
}

// UpdateMaxStale is how long a server may wait in soft drain before its
// players are moved off. Zero means never.
func (g *ServerGroup) UpdateMaxStale() time.Duration {
	if g.Spec.Update == nil {
		return 0
	}
	return time.Duration(g.Spec.Update.MaxStaleSeconds) * time.Second
}

func (g *ServerGroup) UpdateWhenEmpty() bool {
	return g.Spec.Update != nil && g.Spec.Update.Strategy == UpdateWhenEmpty
}

// UpdateMinAvailable is spec.update.minAvailable, 0 when unset.
func (g *ServerGroup) UpdateMinAvailable() int32 {
	if g.Spec.Update == nil || g.Spec.Update.MinAvailable == nil {
		return 0
	}
	return *g.Spec.Update.MinAvailable
}

func init() {
	SchemeBuilder.Register(&ServerGroup{}, &ServerGroupList{})
}
