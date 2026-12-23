#!/usr/bin/env bash
# A local kind cluster with Calico (NetworkPolicies enforced) on a machine whose Docker daemon cannot reach Docker Hub
# or quay.io but whose shell can (an https_proxy): the node and Calico images are fetched with crane through the
# proxy and loaded from tarballs. No root needed: kind, kubectl and crane go to ~/.local/bin.
#   bash tests/kind/local-cluster.sh            create "kind"
#   LOAD_LOCAL_IMAGES=1 bash tests/kind/smoke.sh  then run the Kubernetes backend checks against it
#   kind delete cluster --name kind              remove it
# KIND_CLUSTER=NAME makes (or completes) a cluster of another name beside "kind" and leaves kubectl's current context as it was:
#   KIND_CLUSTER=try bash tests/kind/local-cluster.sh    create "try"; reach it with kubectl --context kind-try
#   kind delete cluster --name try                       remove it ("kind" keeps running)
set -euo pipefail
cd "$(dirname "$0")/../.."
KIND_CLUSTER="${KIND_CLUSTER:-kind}"
BIN="$HOME/.local/bin"; mkdir -p "$BIN"; export PATH="$BIN:$PATH"
NODE=ghcr.io/idp-xyz/mirror:docker.io__kindest__node__v1.35.0 CALICO=v3.30.3
command -v kubectl >/dev/null || curl -sL -o "$BIN/kubectl" "https://dl.k8s.io/release/$(curl -s https://dl.k8s.io/release/stable.txt)/bin/linux/amd64/kubectl" && chmod +x "$BIN/kubectl"
command -v kind >/dev/null || GOBIN="$BIN" go install sigs.k8s.io/kind@v0.31.0
command -v crane >/dev/null || GOBIN="$BIN" go install github.com/google/go-containerregistry/cmd/crane@latest
k() { kubectl --context "kind-$KIND_CLUSTER" "$@"; }
PREV="$(kubectl config current-context 2>/dev/null || true)"
# kind create switches kubectl's current context; a cluster of another name gives it back, also when the script fails
restore() { [[ "$KIND_CLUSTER" == kind || -z "$PREV" ]] || kubectl config use-context "$PREV" >/dev/null 2>&1 || true; }
T="$(mktemp -d)"; trap 'rm -rf "$T"; restore' EXIT
# crane through the shell's proxy, a few times: a registry that drops the connection once is common here. A pull that fails stops the script
# with its reason; left to go on, the node would try the image itself, could not, and the failure would show five minutes later as a timeout
pull() { local i; for i in 1 2 3; do crane pull "${@:3}" "$1" "$2" && return 0; sleep $((i * 5)); done; echo "BLOCKED: crane could not pull $1 (3 tries; https_proxy?)" >&2; exit 2; }
docker image inspect "$NODE" >/dev/null 2>&1 || { pull "$NODE" "$T/node.tar" --format=tarball; docker load -i "$T/node.tar" >/dev/null; }
kind get clusters 2>/dev/null | grep -qxF -- "$KIND_CLUSTER" || kind create cluster --name "$KIND_CLUSTER" --config tests/kind/kind.yaml --image "$NODE" --wait 0s
restore
# Docker hands out addresses on the kind network anew at every start; pin the node's, which NetworkPolicies name as the API server's
N="$KIND_CLUSTER-control-plane"
if [[ -z "$(docker inspect $N -f '{{with .NetworkSettings.Networks.kind.IPAMConfig}}{{.IPv4Address}}{{end}}')" ]]; then
  IP="$(docker inspect $N -f '{{.NetworkSettings.Networks.kind.IPAddress}}')"
  docker stop $N >/dev/null && docker network disconnect kind $N && docker network connect --ip "$IP" kind $N && docker start $N >/dev/null
  for _ in $(seq 120); do k get --raw /readyz >/dev/null 2>&1 && break; sleep 1; done
fi
for i in cni node kube-controllers; do pull "ghcr.io/idp-xyz/mirror:quay.io__calico__${i}__$CALICO" "$T/$i.tar"; kind load image-archive "$T/$i.tar" --name "$KIND_CLUSTER" >/dev/null; done   # mirror:variable (cni, node, kube-controllers)
curl -s "https://raw.githubusercontent.com/projectcalico/calico/$CALICO/manifests/calico.yaml" | sed -E 's#docker\.io/calico/([a-z-]+):#ghcr.io/idp-xyz/mirror:quay.io__calico__\1__#' | k apply -f - >/dev/null   # mirror:variable
k -n kube-system rollout status ds/calico-node --timeout=300s
k wait --for=condition=Ready nodes --all --timeout=300s
echo "OK: kind cluster '$KIND_CLUSTER' with Calico"
