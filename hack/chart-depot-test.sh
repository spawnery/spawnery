#!/usr/bin/env bash
# Renders the chart and checks what the depot must hold.
set -euo pipefail
cd "$(dirname "$0")/.."

fail() {
	echo "$1" >&2
	exit 1
}

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

helm template t charts/spawnery --namespace ops >"$tmp/default.yaml"
helm template t charts/spawnery --namespace ops --set networkPolicy.enabled=false \
	--set depot.storageClassName=fast --set depot.storage=50Gi \
	--set depot.image.digest=sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef \
	--set httpsProxy=http://proxy.example:3128 --set-string 'noProxy=.svc\,10.0.0.0/8' >"$tmp/custom.yaml"
helm template t charts/spawnery --namespace ops \
	--set-json 'networkPolicy.prepareEgressExtra=[{"to":[{"ipBlock":{"cidr":"10.0.0.5/32"}}],"ports":[{"protocol":"TCP","port":3128}]}]' \
	>"$tmp/extra.yaml"

python3 - "$tmp/default.yaml" "$tmp/custom.yaml" "$tmp/extra.yaml" <<'PY' || fail "the depot render is wrong"
import sys

import yaml


def load(path):
    return [d for d in yaml.safe_load_all(open(path)) if d]


def find(docs, kind, name):
    for d in docs:
        if d["kind"] == kind and d["metadata"]["name"] == name:
            return d
    raise SystemExit(f"no {kind} {name}")


docs = load(sys.argv[1])

for kind in ("ServiceAccount", "Role", "RoleBinding", "PersistentVolumeClaim", "Service", "Deployment", "NetworkPolicy"):
    d = find(docs, kind, "spawnery-depot")
    if d["metadata"]["namespace"] != "ops":
        raise SystemExit(f"{kind} is in {d['metadata']['namespace']!r}, want the release namespace")
    labels = d["metadata"]["labels"]
    if labels["app.kubernetes.io/component"] != "depot" or labels["app.kubernetes.io/name"] != "spawnery":
        raise SystemExit(f"{kind}: labels {labels!r}")
prepare = find(docs, "ServiceAccount", "spawnery-prepare")
if prepare.get("automountServiceAccountToken") is not False:
    raise SystemExit("spawnery-prepare mounts a token by default")

crbs = [d for d in docs if d["kind"] == "ClusterRoleBinding" and d["subjects"][0]["name"] == "spawnery-depot"]
if len(crbs) != 1 or crbs[0]["roleRef"]["name"] != "system:auth-delegator" or crbs[0]["subjects"][0]["namespace"] != "ops":
    raise SystemExit(f"the depot's ClusterRoleBinding is {crbs!r}")
if find(docs, "RoleBinding", "spawnery-depot")["roleRef"]["name"] != "spawnery-depot":
    raise SystemExit("the depot's RoleBinding names another Role")
rules = find(docs, "Role", "spawnery-depot")["rules"]
if rules != [{"apiGroups": [""], "resources": ["pods"], "verbs": ["get"]}]:
    raise SystemExit(f"the depot's Role grants {rules!r}")

dep = find(docs, "Deployment", "spawnery-depot")
spec = dep["spec"]
if spec["strategy"]["type"] != "Recreate" or spec["replicas"] != 1:
    raise SystemExit("the depot must be one pod that is replaced, not rolled: its claim is ReadWriteOnce")
pod = spec["template"]["spec"]
if pod["serviceAccountName"] != "spawnery-depot" or not pod["securityContext"]["runAsNonRoot"]:
    raise SystemExit("the depot runs as the wrong account or as root")
c = pod["containers"][0]
if not c["securityContext"]["readOnlyRootFilesystem"] or c["securityContext"]["allowPrivilegeEscalation"]:
    raise SystemExit("the depot's root filesystem is writable")
app_version = yaml.safe_load(open("charts/spawnery/Chart.yaml"))["appVersion"]
if c["image"] != f"ghcr.io/spawnery/spawnery-depot:{app_version}":
    raise SystemExit(f"the depot image is {c['image']!r}, want the chart's appVersion")
if {"name": "POD_NAMESPACE", "valueFrom": {"fieldRef": {"fieldPath": "metadata.namespace"}}} not in c["env"]:
    raise SystemExit("the depot does not learn its namespace")
if pod["volumes"][0]["persistentVolumeClaim"]["claimName"] != "spawnery-depot":
    raise SystemExit("the depot does not mount its claim")
if spec["selector"]["matchLabels"].get("app.kubernetes.io/component") != "depot":
    raise SystemExit("the depot Deployment does not select its own pods alone")
claim = find(docs, "PersistentVolumeClaim", "spawnery-depot")["spec"]
if claim["resources"]["requests"]["storage"] != "20Gi" or "storageClassName" in claim or claim["accessModes"] != ["ReadWriteOnce"]:
    raise SystemExit(f"default claim: {claim!r}")

operator = find(docs, "Deployment", "spawnery-operator")["spec"]["selector"]["matchLabels"]
for d in docs:
    if d["kind"] == "Service" and d["metadata"]["name"] == "spawnery-depot":
        if d["spec"]["selector"] == operator or d["spec"]["ports"][0]["port"] != 8080:
            raise SystemExit(f"the depot Service: {d['spec']!r}")

policy = find(docs, "NetworkPolicy", "spawnery-depot")["spec"]
if policy["policyTypes"] != ["Ingress"] or len(policy["ingress"]) != 1:
    raise SystemExit(f"the depot policy: {policy!r}")
rule = policy["ingress"][0]
if rule["ports"] != [{"protocol": "TCP", "port": 8080}]:
    raise SystemExit(f"the depot policy admits {rule['ports']!r}")
want = [
    {"namespaceSelector": {}, "podSelector": {"matchLabels": {"spawnery.cloud/managed-by": "spawnery-operator"}}},
    {"podSelector": {"matchLabels": operator}},
    {"podSelector": {"matchLabels": {"app.kubernetes.io/component": "prepare"}}},
]
if rule["from"] != want:
    raise SystemExit(f"the depot policy admits {rule['from']!r}, want {want!r}")

prepare_policy = find(docs, "NetworkPolicy", "spawnery-prepare")
if prepare_policy["metadata"]["namespace"] != "ops":
    raise SystemExit("the preparation policy is not in the release namespace")
spec = prepare_policy["spec"]
if spec["podSelector"] != {"matchLabels": {"app.kubernetes.io/component": "prepare"}} or spec["policyTypes"] != ["Egress"]:
    raise SystemExit(f"the preparation policy selects {spec['podSelector']!r} for {spec['policyTypes']!r}")
private4 = ["10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "100.64.0.0/10"]
prepare_egress = [
    {"to": [{"namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": "kube-system"}}}],
     "ports": [{"protocol": "UDP", "port": 53}, {"protocol": "TCP", "port": 53}]},
    {"to": [{"podSelector": {"matchLabels": {"app.kubernetes.io/name": "spawnery", "app.kubernetes.io/component": "depot"}}}],
     "ports": [{"protocol": "TCP", "port": 8080}]},
    {"to": [{"ipBlock": {"cidr": "0.0.0.0/0", "except": private4}},
            {"ipBlock": {"cidr": "::/0", "except": ["fc00::/7", "fe80::/10"]}}],
     "ports": [{"protocol": "TCP", "port": 443}, {"protocol": "TCP", "port": 80}]},
]
if spec["egress"] != prepare_egress:
    raise SystemExit(f"the preparation policy allows {spec['egress']!r}, want {prepare_egress!r}")

extra = find(load(sys.argv[3]), "NetworkPolicy", "spawnery-prepare")["spec"]["egress"]
want = prepare_egress + [{"to": [{"ipBlock": {"cidr": "10.0.0.5/32"}}], "ports": [{"protocol": "TCP", "port": 3128}]}]
if extra != want:
    raise SystemExit(f"networkPolicy.prepareEgressExtra renders {extra!r}, want {want!r}")

custom = load(sys.argv[2])
for name in ("spawnery-depot", "spawnery-prepare"):
    if [d for d in custom if d["kind"] == "NetworkPolicy" and d["metadata"]["name"] == name]:
        raise SystemExit(f"networkPolicy.enabled=false still renders the {name} policy")
claim = find(custom, "PersistentVolumeClaim", "spawnery-depot")["spec"]
if claim["storageClassName"] != "fast" or claim["resources"]["requests"]["storage"] != "50Gi":
    raise SystemExit(f"custom claim: {claim!r}")
image = find(custom, "Deployment", "spawnery-depot")["spec"]["template"]["spec"]["containers"][0]["image"]
if not image.startswith("ghcr.io/spawnery/spawnery-depot@sha256:"):
    raise SystemExit(f"a digest did not win over the tag: {image!r}")


def operator_container(docs):
    pod = find(docs, "Deployment", "spawnery-operator")["spec"]["template"]["spec"]
    return pod, pod["containers"][0]


values = yaml.safe_load(open("charts/spawnery/values.yaml"))
pod, c = operator_container(docs)
for arg in (f"--server-image={values['images']['server']}", f"--proxy-image={values['images']['proxy']}",
            f"--software-refresh={values['software']['refresh']}"):
    if arg not in c["args"]:
        raise SystemExit(f"the operator is not started with {arg}")
if any(e["name"] in ("HTTPS_PROXY", "NO_PROXY") for e in c["env"]):
    raise SystemExit("the default render sets a proxy on the operator")
mount = [m for m in c.get("volumeMounts", []) if m["name"] == "depot-token"]
if mount != [{"name": "depot-token", "mountPath": "/var/run/spawnery/depot", "readOnly": True}]:
    raise SystemExit(f"the operator's depot token mount is {mount!r}")
token = [v for v in pod.get("volumes", []) if v["name"] == "depot-token"]
want = [{"name": "depot-token", "projected": {"sources": [{"serviceAccountToken": {
    "audience": "spawnery-depot", "expirationSeconds": 600, "path": "token"}}]}}]
if token != want:
    raise SystemExit(f"the operator's depot token volume is {token!r}, want {want!r}")

_, c = operator_container(custom)
for env in ({"name": "HTTPS_PROXY", "value": "http://proxy.example:3128"}, {"name": "NO_PROXY", "value": ".svc,10.0.0.0/8"}):
    if env not in c["env"]:
        raise SystemExit(f"the operator's env lacks {env!r}")
PY

[ "$(helm template t charts/spawnery | grep -c 'name: spawnery-depot')" -ge 3 ] ||
	fail "the render names spawnery-depot fewer than three times"
echo ok
