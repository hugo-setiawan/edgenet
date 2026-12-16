#!/usr/bin/env bash
# Work through one cluster's queue of runs on the generator VM, unattended.
#   queue.sh <context> <queue-file>
# Queue file lines: <scenario> <static|dynamic> <runNN>   (# comments allowed)
# A run is skipped if results/<config>/<scenario>/<runNN>/validity.json says
# valid, so the queue can be restarted at any time. An invalid run (preempted
# worker, pending pods, ...) is repeated up to MAX_TRIES times. Before each run
# a stopped Spot worker is started again (WORKER/ZONE env, needs instance IAM).
# Start detached:  systemd-run --unit bench-queue-c1 /root/bench/gcp/queue.sh c1 /root/bench/queues/c1.txt
set -uo pipefail
CTX=${1:?context} QUEUE=${2:?queue file}
BENCH=${BENCH:-/root/bench}
MAX_TRIES=${MAX_TRIES:-3}
LOG=$BENCH/results/queue-$CTX.log
mkdir -p "$BENCH/results"
exec >>"$LOG" 2>&1

ensure_worker() {
  [ -n "${WORKER:-}" ] || return 0
  if [ "$(gcloud compute instances describe "$WORKER" --zone "$ZONE" --format 'value(status)')" != RUNNING ]; then
    echo "$(date -Is) $WORKER not running, starting it"
    gcloud compute instances start "$WORKER" --zone "$ZONE" --quiet || return 1
  fi
  kubectl --context "$CTX" wait --for=condition=Ready "node/$WORKER" --timeout=600s
}

while read -r scen config run _; do
  [ -z "${scen:-}" ] || [ "${scen#\#}" != "$scen" ] && continue
  dir="$BENCH/results/$config/$scen/$run"
  if python3 -c "import json,sys;sys.exit(0 if json.load(open('$dir/validity.json'))['valid'] else 1)" 2>/dev/null; then
    echo "$(date -Is) skip $scen $config $run (valid)"; continue
  fi
  for try in $(seq 1 "$MAX_TRIES"); do
    ensure_worker || { echo "$(date -Is) worker unavailable"; sleep 300; continue; }
    echo "$(date -Is) start $scen $config $run try $try"
    "$BENCH/gcp/run_one.sh" "$CTX" "$scen" "$config" "$dir"; rc=$?
    echo "$(date -Is) done $scen $config $run rc=$rc"
    [ $rc -eq 0 ] && break
  done
done <"$QUEUE"
echo "$(date -Is) queue $QUEUE finished"
[ -n "${BUCKET:-}" ] && gcloud storage cp -q "$LOG" "$BUCKET/results/" || true
