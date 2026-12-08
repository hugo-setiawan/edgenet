#!/usr/bin/env bash
# Render the EdgeNet manifests for the benchmark cluster: every edgenetio image
# becomes edgenetio/<name>:bench (built from this checkout and imported into
# containerd on each node), pulled only if missing. CONTAINER_RUNTIME is left
# unset, so the admission webhook does not request Kata (runc only).
#   experiments/gcp/manifests.sh <out-dir>
set -euo pipefail
OUT=${1:?out dir}
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
mkdir -p "$OUT"
for f in multi-tenancy quota-reallocation; do
  sed -E -e 's#image: edgenetio/([a-z]+):[^[:space:]]+#image: docker.io/edgenetio/\1:bench#' \
         -e 's#imagePullPolicy: Always#imagePullPolicy: IfNotPresent#' \
    "$ROOT/build/yamls/kubernetes/$f.yaml" >"$OUT/$f.yaml"
done
! grep -q 'CONTAINER_RUNTIME' "$OUT/multi-tenancy.yaml" || { echo "CONTAINER_RUNTIME is set in multi-tenancy.yaml" >&2; exit 1; }
grep -h 'image:' "$OUT"/*.yaml | sort -u
