#!/usr/bin/env bash
# Turn freshly provisioned VMs into benchmark clusters and start the run queues.
# Runs on the operator machine (gcloud logged in, IAP SSH to the VMs), from this
# checkout. Every step is idempotent, so a failed step can simply be re-run.
#   PROJECT=edgenet-ta ./setup.sh images                 # build + save the 10 :bench images
#   PROJECT=edgenet-ta ./setup.sh cluster <i> <zone>     # images on both nodes, kubeconfig to gen
#   PROJECT=edgenet-ta ./setup.sh gen                    # code, manifests, add-ons on every context
#   PROJECT=edgenet-ta ./setup.sh queues <i>:<zone> ...  # start one systemd queue per cluster
# Versions are pinned below; change them only together with the paper's IV-B.
set -euo pipefail
: "${PROJECT:?}"
GEN_ZONE=${GEN_ZONE:-us-west4-b}
BUCKET=${BUCKET:-gs://$PROJECT-bench}
CERT_MANAGER=${CERT_MANAGER:-v1.21.3}
METRICS_SERVER=${METRICS_SERVER:-v0.9.1}
IMAGES=(admissioncontrol clusterrolerequest rolerequest slice sliceclaim subnamespace
        tenant tenantrequest tenantresourcequota quotareallocation)
DIR=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$DIR/../.." && pwd)
STATE=${STATE:-$HOME/.gcp-bench}
IMGDIR=$STATE/images
g() { gcloud --project "$PROJECT" --quiet "$@"; }
on() { local vm=$1 zone=$2; shift 2; g compute ssh "$vm" --zone "$zone" --tunnel-through-iap --command "$*"; }
to() { local vm=$1 zone=$2 dst=$3; shift 3; g compute scp --zone "$zone" --tunnel-through-iap "$@" "$vm:$dst"; }

# All images from one commit, so the run's commit.txt names exactly what ran.
images() {
  mkdir -p "$IMGDIR"
  git -C "$ROOT" diff --quiet HEAD || { echo "uncommitted changes; commit first" >&2; exit 1; }
  git -C "$ROOT" rev-parse HEAD >"$IMGDIR/COMMIT"
  for n in "${IMAGES[@]}"; do
    docker build -q -t "docker.io/edgenetio/$n:bench" -f "$ROOT/build/images/$n/Dockerfile" "$ROOT"
    docker save "docker.io/edgenetio/$n:bench" -o "$IMGDIR/$n.tar"
  done
  ( cd "$IMGDIR" && sha256sum ./*.tar >SHA256SUMS )
}

wait_ready() {  # node.sh writes "ready" as the last line of its log
  local vm=$1 zone=$2
  until on "$vm" "$zone" "sudo tail -n1 /var/log/bench-node.log 2>/dev/null" | grep -q ready; do
    echo "waiting for $vm"; sleep 20
  done
}

cluster() {
  local i=${1:?index} zone=${2:?zone} name="bench-c$1"
  for vm in "$name-cp" "$name-w1"; do
    wait_ready "$vm" "$zone"
    on "$vm" "$zone" "mkdir -p bench-images"
    to "$vm" "$zone" bench-images/ "$IMGDIR"/*.tar
    on "$vm" "$zone" 'for f in bench-images/*.tar; do sudo ctr -n k8s.io images import "$f" >/dev/null; done; rm -rf bench-images'
  done
  # admin kubeconfig, renamed to c<i> so all clusters merge into one file on gen
  on "$name-cp" "$zone" "sudo cat /etc/kubernetes/admin.conf" |
    sed -e "s/kubernetes-admin@kubernetes/c$i/g" -e "s/kubernetes-admin/c$i-admin/g" \
        -e "s/name: kubernetes\$/name: c$i/" -e "s/cluster: kubernetes\$/cluster: c$i/" >"$STATE/c$i.conf"
  to bench-gen "$GEN_ZONE" /tmp/ "$STATE/c$i.conf"
  on bench-gen "$GEN_ZONE" "sudo install -D -m600 /tmp/c$i.conf /root/.kube/c$i.conf && rm /tmp/c$i.conf"
}

# Code (git archive of HEAD + COMMIT file), rendered manifests and add-ons.
gen() {
  local tmp; tmp=$(mktemp -d)
  git -C "$ROOT" archive --format=tar HEAD experiments | tar -x -C "$tmp"
  git -C "$ROOT" rev-parse HEAD >"$tmp/experiments/COMMIT"
  "$DIR/manifests.sh" "$tmp/experiments/manifests"
  tar -C "$tmp/experiments" -czf "$tmp/bench.tgz" .
  to bench-gen "$GEN_ZONE" /tmp/ "$tmp/bench.tgz"
  rm -rf "$tmp"
  on bench-gen "$GEN_ZONE" "sudo bash -s" <<EOF
set -euo pipefail
mkdir -p /root/bench && tar -xzf /tmp/bench.tgz -C /root/bench && rm /tmp/bench.tgz
export KUBECONFIG=\$(ls /root/.kube/c*.conf | paste -sd:)
kubectl config view --flatten >/root/.kube/config && chmod 600 /root/.kube/config
unset KUBECONFIG
cd /root/bench && python3 -m unittest discover -q -s tests
for ctx in \$(kubectl config get-contexts -o name); do
  kubectl --context \$ctx apply -f https://github.com/cert-manager/cert-manager/releases/download/$CERT_MANAGER/cert-manager.yaml
  kubectl --context \$ctx apply -f https://github.com/kubernetes-sigs/metrics-server/releases/download/$METRICS_SERVER/components.yaml
  kubectl --context \$ctx -n kube-system patch deploy metrics-server --type json \
    -p '[{"op":"add","path":"/spec/template/spec/containers/0/args/-","value":"--kubelet-insecure-tls"}]' 2>/dev/null || true
  kubectl --context \$ctx -n cert-manager rollout status deploy/cert-manager-webhook --timeout=300s
  kubectl --context \$ctx apply -f /root/bench/manifests/multi-tenancy.yaml
  kubectl --context \$ctx -n kube-system rollout status deploy/metrics-server --timeout=300s
done
EOF
}

# One detached queue per cluster; results upload to the bucket as each run ends.
queues() {
  for spec in "$@"; do
    local i=${spec%%:*} zone=${spec#*:}
    on bench-gen "$GEN_ZONE" "sudo systemctl is-active -q bench-queue-c$i || sudo systemd-run --unit bench-queue-c$i \
      --setenv BENCH=/root/bench --setenv BUCKET=$BUCKET --setenv MINUTE_SECONDS=\${MINUTE_SECONDS:-60} \
      --setenv WORKER=bench-c$i-w1 --setenv ZONE=$zone --setenv CLOUDSDK_CORE_PROJECT=$PROJECT \
      --setenv KUBECONFIG=/root/.kube/config /root/bench/gcp/queue.sh c$i /root/bench/queues/c$i.txt"
  done
}

case "${1:-}" in
  images) images ;;
  cluster) shift; cluster "$@" ;;
  gen) gen ;;
  queues) shift; queues "$@" ;;
  *) echo "usage: $0 images | cluster <i> <zone> | gen | queues <i>:<zone> ..." >&2; exit 2 ;;
esac
