#!/usr/bin/env bash
# Create the benchmark VMs on GCE.
#   PROJECT=edgenet-ta ./provision.sh gen              # shared generator VM
#   PROJECT=edgenet-ta ./provision.sh cluster 1 us-west4-b
# A cluster is <name>-cp (on-demand, tainted) and <name>-w1 (Spot). Nodes
# bootstrap themselves from node.sh; the CP prints its join token to nothing,
# the token is fixed per cluster in metadata. Only bench-gen carries a service
# account (bench-gen@: objectAdmin on the bucket, instanceAdmin on each worker).
# SSH and the API server are reachable from outside only through IAP.
set -euo pipefail
: "${PROJECT:?}"
NET=${NET:-edgenet-bench}
GEN_ZONE=${GEN_ZONE:-us-west4-b}
K8S_MINOR=${K8S_MINOR:-v1.37}
DIR=$(cd "$(dirname "$0")" && pwd)
STATE=${STATE:-$HOME/.gcp-bench}
g() { gcloud --project "$PROJECT" --quiet "$@"; }

network() {
  g compute networks describe "$NET" >/dev/null 2>&1 && return
  g compute networks create "$NET" --subnet-mode=auto
  g compute firewall-rules create "$NET-internal" --network "$NET" \
    --allow tcp,udp,icmp --source-ranges 10.128.0.0/9,10.244.0.0/16
  g compute firewall-rules create "$NET-iap" --network "$NET" \
    --allow tcp:22,tcp:6443 --source-ranges 35.235.240.0/20
}

# One key pair lets the generator reach every node as root over the VPC.
sshkey() {
  mkdir -p "$STATE" && chmod 700 "$STATE"
  [ -f "$STATE/bench_ed25519" ] || ssh-keygen -q -t ed25519 -N "" -C bench-gen -f "$STATE/bench_ed25519"
}

common() {
  echo --network "$NET" --image-family debian-13 --image-project debian-cloud \
    --boot-disk-size 30GB --boot-disk-type pd-balanced \
    --labels bench=edgenet
}

# Results bucket and the generator's service account, scoped to that bucket.
bucket() {
  local b=${BUCKET:-gs://$PROJECT-bench} sa="bench-gen@$PROJECT.iam.gserviceaccount.com"
  g storage buckets describe "$b" >/dev/null 2>&1 || g storage buckets create "$b" --location "${GEN_ZONE%-*}" --uniform-bucket-level-access
  g iam service-accounts describe "$sa" >/dev/null 2>&1 || g iam service-accounts create bench-gen --display-name "benchmark generator"
  g storage buckets add-iam-policy-binding "$b" --member "serviceAccount:$sa" --role roles/storage.objectAdmin >/dev/null
}

gen() {
  network; sshkey; bucket
  # shellcheck disable=SC2046
  g compute instances create bench-gen --zone "$GEN_ZONE" --machine-type e2-standard-2 $(common) \
    --service-account "bench-gen@$PROJECT.iam.gserviceaccount.com" --scopes cloud-platform \
    --metadata-from-file startup-script="$DIR/node.sh",bench-ssh-key="$STATE/bench_ed25519" \
    --metadata bench-role=gen,k8s-minor="$K8S_MINOR"
}

cluster() {
  local i=${1:?index} zone=${2:?zone} name="bench-c$1"
  network; sshkey
  # kubeadm token format [a-z0-9]{6}.[a-z0-9]{16}, fixed per cluster
  local token
  token=$(printf '%06d' "$i").$(head -c 8 /dev/urandom | od -An -tx1 | tr -d ' \n')
  echo "$token" >"$STATE/$name.token"
  local meta=(--metadata-from-file startup-script="$DIR/node.sh",bench-ssh-pub="$STATE/bench_ed25519.pub")
  # shellcheck disable=SC2046
  g compute instances create "$name-cp" --zone "$zone" --machine-type e2-standard-2 $(common) --no-service-account --no-scopes \
    "${meta[@]}" --metadata bench-role=cp,bench-token="$token",k8s-minor="$K8S_MINOR"
  local cpip
  cpip=$(g compute instances describe "$name-cp" --zone "$zone" --format 'value(networkInterfaces[0].networkIP)')
  # shellcheck disable=SC2046
  g compute instances create "$name-w1" --zone "$zone" --machine-type e2-standard-4 $(common) \
    --provisioning-model SPOT --instance-termination-action STOP --no-service-account --no-scopes \
    "${meta[@]}" --metadata bench-role=worker,bench-token="$token",bench-cp="$cpip",k8s-minor="$K8S_MINOR"
  # queue.sh on the generator restarts a preempted Spot worker; allow that on this VM only
  g compute instances add-iam-policy-binding "$name-w1" --zone "$zone" \
    --member "serviceAccount:bench-gen@$PROJECT.iam.gserviceaccount.com" --role roles/compute.instanceAdmin.v1 >/dev/null
}

case "${1:-}" in
  gen) gen ;;
  cluster) shift; cluster "$@" ;;
  network) network ;;
  bucket) bucket ;;
  *) echo "usage: $0 gen | cluster <i> <zone> | network | bucket" >&2; exit 2 ;;
esac
