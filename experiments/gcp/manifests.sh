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
# Lending granularity scaled with the quotas (cpu-scale 10, mem-scale 4), so the
# controller's decisions are exactly 1/s of the unscaled ones.
sed -i -E "s#^(\\s*)- --interval=5s\$#&\\n\\1- --granularity-cpu=${GRAN_CPU:-1m}\\n\\1- --granularity-memory=${GRAN_MEM:-256Ki}#" "$OUT/quota-reallocation.yaml"
grep -q -- '--granularity-cpu=' "$OUT/quota-reallocation.yaml" || { echo "granularity flags not added" >&2; exit 1; }
! grep -q 'CONTAINER_RUNTIME' "$OUT/multi-tenancy.yaml" || { echo "CONTAINER_RUNTIME is set in multi-tenancy.yaml" >&2; exit 1; }
grep -h 'image:' "$OUT"/*.yaml | sort -u
