#!/usr/bin/env bash
# Everything between provision.sh and the results, run from the operator machine
# (gcloud logged in to $PROJECT, podman or docker, a clone of this repo).
# Every step is idempotent; run them in this order:
#
#   PROJECT=edgenet-ta ./setup.sh images              # build the :bench images from HEAD
#   PROJECT=edgenet-ta ./setup.sh gen                 # experiments/ + manifests + images -> bench-gen:/root/bench
#   PROJECT=edgenet-ta ./setup.sh cluster c1 c2 ...   # kubeconfig context, images, add-ons, EdgeNet
#   PROJECT=edgenet-ta ./setup.sh queues c1 c2 ...    # start the run queues (systemd units on bench-gen)
#
# The nodes cannot be reached from bench-gen as root (the Debian GCE image sets
# PermitRootLogin no), so node steps go through `gcloud compute ssh` from here,
# and image tarballs travel bench-gen -> node over the VPC (short-lived HTTP server).
set -euo pipefail
: "${PROJECT:?}"
DIR=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$DIR/../.." && pwd)
STATE=${STATE:-$HOME/.gcp-bench}
GEN=${GEN:-bench-gen}
BUCKET=${BUCKET:-gs://edgenet-ta-bench}
CTR=${CTR:-podman}
CERT_MANAGER=${CERT_MANAGER:-v1.21.3}
METRICS_SERVER=${METRICS_SERVER:-v0.9.1}
IMAGES="tenantresourcequota subnamespace sliceclaim quotareallocation tenant tenantrequest rolerequest clusterrolerequest slice admissioncontrol"

zone() { gcloud --project "$PROJECT" compute instances list --filter "name=$1" --format 'value(zone.basename())'; }
on() { local vm=$1; shift; gcloud --project "$PROJECT" compute ssh "$vm" --zone "$(zone "$vm")" --tunnel-through-iap --quiet --command "$*"; }
to() { local src=$1 vm=$2 dst=$3; gcloud --project "$PROJECT" compute scp "$src" "$vm:$dst" --zone "$(zone "$vm")" --tunnel-through-iap --quiet; }
gen_ip() { gcloud --project "$PROJECT" compute instances describe "$GEN" --zone "$(zone "$GEN")" --format 'value(networkInterfaces[0].networkIP)'; }
rev() { git -C "$ROOT" rev-parse --short HEAD; }

# Build all images from a clean archive of HEAD (uncommitted changes are not in it).
images() {
  local r out src
  r=$(rev); out="$STATE/images"; src=$(mktemp -d)
  mkdir -p "$out"
  git -C "$ROOT" archive HEAD | tar -x -C "$src"
  for n in $IMAGES; do
    "$CTR" build -q -f "$src/build/images/$n/Dockerfile" -t "docker.io/edgenetio/$n:bench" "$src" >/dev/null
  done
  rm -rf "$src"
  git -C "$ROOT" rev-parse HEAD >"$out/edgenet-bench-$r.commit"
  # shellcheck disable=SC2046
  local multi=(); [ "$CTR" = podman ] && multi=(--multi-image-archive)  # podman saves only one image without it
  "$CTR" save "${multi[@]}" -o "$out/edgenet-bench-$r.tar" $(for n in $IMAGES; do echo "docker.io/edgenetio/$n:bench"; done)
  gzip -1 -f "$out/edgenet-bench-$r.tar"
  echo "$out/edgenet-bench-$r.tar.gz"
}

# Ship experiments/ at HEAD, the rendered manifests and the newest image tarball.
# Keeps /root/bench/images and /root/bench/results on bench-gen.
gen() {
  local stage tgz img
  if on "$GEN" 'systemctl is-active --quiet "bench-queue-*"'; then
    echo "a bench-queue unit is running on $GEN; not replacing its files" >&2; exit 1
  fi
  stage=$(mktemp -d)
  git -C "$ROOT" archive HEAD:experiments | tar -x -C "$stage"
  "$DIR/manifests.sh" "$stage/manifests" >/dev/null
  git -C "$ROOT" rev-parse HEAD >"$stage/COMMIT"
  tgz=$(mktemp --suffix .tgz); tar -czf "$tgz" -C "$stage" .; rm -rf "$stage"
  to "$tgz" "$GEN" /tmp/bench-src.tgz; rm -f "$tgz"
  on "$GEN" 'sudo bash -c "cd /root/bench 2>/dev/null || mkdir -p /root/bench; cd /root/bench &&
    find . -mindepth 1 -maxdepth 1 ! -name images ! -name results -exec rm -rf {} + &&
    tar -xzf /tmp/bench-src.tgz && rm /tmp/bench-src.tgz && mkdir -p images results &&
    python3 -m unittest discover -s tests -t . 2>&1 | tail -1 && cat COMMIT"'
  img=$(ls -t "$STATE"/images/edgenet-bench-*.tar.gz 2>/dev/null | head -1 || true)
  if [ -n "$img" ] && ! on "$GEN" "sudo test -f /root/bench/images/$(basename "$img")"; then
    to "$img" "$GEN" /tmp/ && on "$GEN" "sudo mv /tmp/$(basename "$img") /root/bench/images/"
  fi
}

# Kubeconfig of cluster $1 as context $1 (cluster/user renamed so files can be merged).
kubeconfig() {
  local c=$1 f
  f=$(mktemp); chmod 600 "$f"
  on "bench-$c-cp" 'sudo cat /etc/kubernetes/admin.conf' | sed \
    -e "s/^  name: kubernetes\$/  name: $c/" -e "s/^    cluster: kubernetes\$/    cluster: $c/" \
    -e "s/^    user: kubernetes-admin\$/    user: $c-admin/" -e "s/^- name: kubernetes-admin\$/- name: $c-admin/" \
    -e "s/^  name: kubernetes-admin@kubernetes\$/  name: $c/" -e "s/^current-context: .*/current-context: $c/" >"$f"
  to "$f" "$GEN" "/tmp/$c.conf"; rm -f "$f"
  on "$GEN" "sudo bash -c 'install -D -m 600 /tmp/$c.conf /root/.kube/$c.conf && rm /tmp/$c.conf && cd /root/.kube &&
    KUBECONFIG=\$(ls c*.conf | paste -sd:) kubectl config view --flatten >config.new && mv config.new config && chmod 600 config'"
}

# Import the newest edgenet-bench tarball (or $NODE_IMAGES, space-separated, in order) on bench-gen into containerd on both nodes of cluster $1.
node_images() {
  local c=$1 ip files
  ip=$(gen_ip)
  files=${NODE_IMAGES:-$(on "$GEN" 'cd /root/bench/images && ls -t edgenet-bench-*.tar.gz | head -1')}
  on "$GEN" "sudo bash -c 'cd /root/bench/images && (setsid timeout 900 python3 -m http.server 8000 --bind $ip >/dev/null 2>&1 &)'"
  for n in "bench-$c-cp" "bench-$c-w1"; do
    # shellcheck disable=SC2016
    on "$n" "for f in $files; do curl -sf http://$ip:8000/\$f | gunzip | sudo ctr -n k8s.io images import - >/dev/null; done;
      sudo ctr -n k8s.io images ls | grep -c 'edgenetio/.*:bench'"
  done
  on "$GEN" "sudo pkill -f '[h]ttp.server 8000' || true"
}

# cert-manager, metrics-server (kubeadm kubelets have self-signed serving certs),
# EdgeNet multi-tenancy from the rendered manifests. quota-reallocation.yaml is
# applied per run by run_one.sh.
addons() {
  local c=$1
  on "$GEN" "sudo bash -c '
    k() { kubectl --context $c \"\$@\"; }
    k apply -f https://github.com/cert-manager/cert-manager/releases/download/$CERT_MANAGER/cert-manager.yaml >/dev/null
    curl -sfL https://github.com/kubernetes-sigs/metrics-server/releases/download/$METRICS_SERVER/components.yaml |
      sed \"s/^\\( *\\)- --metric-resolution=15s\\$/&\\n\\1- --kubelet-insecure-tls/\" | k apply -f - >/dev/null
    k -n cert-manager rollout status deploy --timeout=300s >/dev/null
    k apply -f /root/bench/manifests/multi-tenancy.yaml >/dev/null
    k -n edgenet rollout status deploy --timeout=300s >/dev/null
    k -n kube-system rollout status deploy/metrics-server --timeout=300s >/dev/null
    k get nodes; k get certificate -A'"
}

cluster() {
  for c in "$@"; do
    echo "== $c"
    on "bench-$c-cp" 'sudo tail -1 /var/log/bench-node.log'
    kubeconfig "$c"; node_images "$c"; addons "$c"
  done
}

queues() {
  for c in "$@"; do
    on "$GEN" "sudo systemd-run --unit bench-queue-$c --setenv=BENCH=/root/bench --setenv=BUCKET=$BUCKET \
      --setenv=WORKER=bench-$c-w1 --setenv=ZONE=$(zone "bench-$c-w1") --setenv=CLOUDSDK_CORE_PROJECT=$PROJECT \
      --setenv=KUBECONFIG=/root/.kube/config ${MINUTE_SECONDS:+--setenv=MINUTE_SECONDS=$MINUTE_SECONDS} \
      /root/bench/gcp/queue.sh $c ${QUEUE:-/root/bench/queues/$c.txt}"
  done
}

case "${1:-}" in
  images) images ;;
  gen) gen ;;
  cluster) shift; cluster "$@" ;;
  queues) shift; queues "$@" ;;
  *) echo "usage: $0 images | gen | cluster <c>... | queues <c>..." >&2; exit 2 ;;
esac
