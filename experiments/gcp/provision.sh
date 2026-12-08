#!/usr/bin/env bash
# Create one benchmark cluster's VMs on GCE.
#   PROJECT=p REGION=asia-southeast2 ZONE=asia-southeast2-a ./provision.sh <cluster-name>
# Workers get nested virtualization for Kata. VMs carry no service account.
set -euo pipefail
NAME=${1:?cluster name}
: "${PROJECT:?}" "${ZONE:?}"
CP_TYPE=${CP_TYPE:-e2-standard-4}
WK_TYPE=${WK_TYPE:-n2-standard-8}
WORKERS=${WORKERS:-2}
NET=${NET:-edgenet-bench}
DIR=$(cd "$(dirname "$0")" && pwd)
g() { gcloud --project "$PROJECT" --quiet "$@"; }

if ! g compute networks describe "$NET" >/dev/null 2>&1; then
  g compute networks create "$NET" --subnet-mode=auto
  g compute firewall-rules create "$NET-internal" --network "$NET" \
    --allow tcp,udp,icmp,ipip --source-ranges 10.128.0.0/9,192.168.0.0/16
  g compute firewall-rules create "$NET-ssh" --network "$NET" --allow tcp:22 \
    --source-ranges "${SSH_RANGE:-0.0.0.0/0}"
fi

common=(--zone "$ZONE" --network "$NET" --image-family ubuntu-2404-lts-amd64
  --image-project ubuntu-os-cloud --boot-disk-size 50GB --boot-disk-type pd-balanced
  --no-service-account --no-scopes --metadata-from-file startup-script="$DIR/node.sh"
  --labels bench=edgenet,cluster="$NAME")

g compute instances create "$NAME-cp" --machine-type "$CP_TYPE" "${common[@]}"
for i in $(seq 1 "$WORKERS"); do
  g compute instances create "$NAME-w$i" --machine-type "$WK_TYPE" \
    --enable-nested-virtualization --min-cpu-platform "Intel Cascade Lake" "${common[@]}"
done
