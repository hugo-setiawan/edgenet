#!/usr/bin/env bash
# One benchmark run on one cluster, from the generator VM.
#   run_one.sh <context> <scenario> <static|dynamic> <run-dir>
# Env: BENCH (experiments dir, default /root/bench), MANIFESTS (rendered by
# manifests.sh, default $BENCH/manifests), BUCKET (gs://... for upload, optional),
# MINUTE_SECONDS (default 60, smaller only for smoke tests).
# Exit 0 = valid run, 3 = invalid (checks failed, repeat it), other = error.
set -euo pipefail
CTX=${1:?context} SCEN=${2:?scenario} CONFIG=${3:?static|dynamic} RUN=${4:?run dir}
BENCH=${BENCH:-/root/bench}
MANIFESTS=${MANIFESTS:-$BENCH/manifests}
MIN_S=${MINUTE_SECONDS:-60}
SCALE=(--cpu-scale 10 --mem-scale 4)
k() { kubectl --context "$CTX" "$@"; }
cd "$BENCH"
rm -rf "$RUN"; mkdir -p "$RUN"
exec > >(tee -a "$RUN/run.log") 2>&1
echo "== $(date -Is) $CTX $SCEN $CONFIG -> $RUN"

# 1. clean state: no controller, fresh hierarchy (adjustments go with the namespaces)
k delete -f "$MANIFESTS/quota-reallocation.yaml" --ignore-not-found --wait=true
k -n edgenet wait --for=delete pod -l component=quotareallocation --timeout=120s 2>/dev/null || true
python3 -m bench.hierarchy teardown --context "$CTX"
python3 -m bench.hierarchy setup --context "$CTX" --out "$RUN/namespaces.json" "${SCALE[@]}"
python3 -m bench.hierarchy check --context "$CTX" --namespaces "$RUN/namespaces.json" "${SCALE[@]}"

# 2. configuration
if [ "$CONFIG" = static ]; then
  : # no controller
else
  # dynamic and weighted both run the controller; weighted sets --algorithm.
  ALGO=${ALGO:-proportional}
  [ "$CONFIG" = weighted ] && ALGO=weighted
  sed -i -E "s#- --algorithm=[a-z]+#- --algorithm=$ALGO#" "$MANIFESTS/quota-reallocation.yaml"
  k apply -f "$MANIFESTS/quota-reallocation.yaml"
  k -n edgenet rollout status deploy/quotareallocation --timeout=180s
fi
k get nodes -o wide >"$RUN/nodes-start.txt"
# gen holds a git archive plus COMMIT, not a clone
git -C "$BENCH" rev-parse HEAD >"$RUN/commit.txt" 2>/dev/null || cp "$BENCH/COMMIT" "$RUN/commit.txt" 2>/dev/null || true
cp "$MANIFESTS/quota-reallocation.yaml" "$RUN/controller-manifest.yaml"

# 3. collector first, generator 1 min later, collector stops 2 min after the scenario
MINUTES=$(python3 -c "import csv;print(max(int(r['minute']) for r in csv.DictReader(open('scenarios/$SCEN.csv')))+1)")
DUR=$(python3 -c "print(int(($MINUTES*$MIN_S)+180))")
START=$(date -u +%Y-%m-%dT%H:%M:%SZ)
python3 -m bench.collect --context "$CTX" --namespaces "$RUN/namespaces.json" --out "$RUN" --interval 5 --duration "$DUR" &
COLLECT=$!
sleep "$(python3 -c "print(min(60, $MIN_S))")"
python3 -m bench.generate --context "$CTX" --scenario "scenarios/$SCEN.csv" --namespaces "$RUN/namespaces.json" \
  --config "$CONFIG" --out "$RUN" --minute-seconds "$MIN_S" "${SCALE[@]}"
wait "$COLLECT"
k get nodes -o wide >"$RUN/nodes-end.txt"

# 4. controller log, metrics, validity
if [ "$CONFIG" != static ]; then
  k -n edgenet logs deploy/quotareallocation --timestamps --since-time="$START" >"$RUN/controller.log"
  python3 -m bench.controllog "$RUN"
fi
RECLAIM=(); [ "$SCEN" = S3 ] && RECLAIM=(--reclaim a1,b1)
python3 -m bench.metrics "$RUN" "${RECLAIM[@]}"
NOTREADY=$(grep -c ' NotReady' "$RUN/nodes-end.txt" || true)
RC=0
python3 - "$RUN" "$NOTREADY" <<'PY' || RC=$?
import json, sys
run, notready = sys.argv[1], int(sys.argv[2])
c = json.load(open(f"{run}/summary.json"))["checks"]
bad = []
if notready: bad.append(f"{notready} node(s) NotReady at end")
if c.get("pending_samples"): bad.append(f"pending_samples={c['pending_samples']}")
for k, v in c.items():
    if k.startswith("conservation_violations") and v: bad.append(f"{k}={v}")
if not c.get("static_valid", True): bad.append("static_valid=false")
json.dump({"valid": not bad, "reasons": bad}, open(f"{run}/validity.json", "w"))
print("VALID" if not bad else "INVALID: " + "; ".join(bad))
sys.exit(0 if not bad else 3)
PY
if [ -n "${BUCKET:-}" ]; then
  gcloud storage rsync -r -q "$RUN" "$BUCKET/${RUN#"$BENCH"/}" || echo "upload failed" >&2
fi
exit $RC
