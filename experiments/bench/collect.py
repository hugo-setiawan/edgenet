"""Metric collector: samples every namespace's ResourceQuota every --interval seconds.

Writes quota.csv (see common.QUOTA_FIELDS):
  hard      -> effective quota q-hat
  used      -> admitted A (requests of non-terminated pods; includes Pending pods)
  assigned  -> q (annotation quota.edge-net.io/assigned, falls back to hard)
  pending   -> unschedulable pods (PodScheduled=False) in the namespace. Should
               stay 0, otherwise nodes are full and `used` counts pods that are
               not running. Pods that are only starting up are not counted.

  python3 -m bench.collect --namespaces namespaces.json --out results/static/S1/run01 \
      [--interval 5] [--duration 3720]

Stops after --duration seconds or on Ctrl-C.
Also writes overhead.csv every --overhead-interval seconds (default 15, the
metrics-server resolution): CPU and memory of every pod in the edgenet namespace,
from metrics.k8s.io. quota_changes.csv, rounds.csv and evictions.csv come from
the controller log after the run (bench.controllog).
"""

import argparse
import json
import os
import signal
import sys
import time
from collections import Counter

from .common import QUOTA_FIELDS, cpu_m, kubectl, kubectl_json, mem_mi, read_json

OVERHEAD_FIELDS = ["timestamp", "pod", "cpu_m", "mem_mi"]

ASSIGNED_ANNOTATION = "quota.edge-net.io/assigned"


def _get(rlist: dict, resource: str):
    for key in (resource, f"requests.{resource}"):
        if key in rlist:
            return rlist[key]
    return None


def quota_row(ts: float, logical: str, rq: dict, pending: int) -> dict:
    hard = rq.get("spec", {}).get("hard", {})
    used = rq.get("status", {}).get("used", {})
    ann = rq.get("metadata", {}).get("annotations", {}) or {}
    assigned = json.loads(ann[ASSIGNED_ANNOTATION]) if ASSIGNED_ANNOTATION in ann else hard
    row = {"timestamp": f"{ts:.3f}", "namespace": logical, "pending_pods": pending}
    for prefix, rl in (("hard", hard), ("used", used), ("assigned", assigned)):
        c, m = _get(rl, "cpu"), _get(rl, "memory")
        row[f"{prefix}_cpu_m"] = cpu_m(c) if c is not None else 0
        row[f"{prefix}_mem_mi"] = round(mem_mi(m), 3) if m is not None else 0
    return row


def _unschedulable(pod: dict) -> bool:
    return any(c.get("type") == "PodScheduled" and c.get("status") == "False"
               for c in pod.get("status", {}).get("conditions", []))


def snapshot(mapping: dict, context=None) -> list[dict]:
    ts = time.time()
    quotas = kubectl_json(["get", "resourcequota", "-A"], context)["items"]
    pods = kubectl_json(["get", "pods", "-A", "--field-selector=status.phase=Pending"], context)["items"]
    by_key = {(q["metadata"]["namespace"], q["metadata"]["name"]): q for q in quotas}
    pending = Counter(p["metadata"]["namespace"] for p in pods if _unschedulable(p))
    rows = []
    for logical, info in mapping.items():
        rq = by_key.get((info["namespace"], info["quota"]))
        if rq is None:
            print(f"warning: no ResourceQuota {info['quota']} in {info['namespace']}", file=sys.stderr)
            continue
        rows.append(quota_row(ts, logical, rq, pending[info["namespace"]]))
    return rows


def overhead_rows(context=None, namespace="edgenet") -> list[dict]:
    ts = time.time()
    raw = json.loads(kubectl(["get", "--raw", f"/apis/metrics.k8s.io/v1beta1/namespaces/{namespace}/pods"], context))
    rows = []
    for item in raw.get("items", []):
        c = sum(cpu_m(x["usage"]["cpu"]) for x in item.get("containers", []))
        m = sum(mem_mi(x["usage"]["memory"]) for x in item.get("containers", []))
        rows.append({"timestamp": f"{ts:.3f}", "pod": item["metadata"]["name"], "cpu_m": c, "mem_mi": round(m, 3)})
    return rows


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--namespaces", required=True)
    ap.add_argument("--out", required=True, help="run directory")
    ap.add_argument("--interval", type=float, default=5)
    ap.add_argument("--duration", type=float, default=0, help="seconds, 0 = until Ctrl-C")
    ap.add_argument("--overhead-interval", type=float, default=15, help="seconds, 0 = off")
    ap.add_argument("--context")
    args = ap.parse_args(argv)

    mapping = read_json(args.namespaces)
    os.makedirs(args.out, exist_ok=True)
    stop = {"now": False}
    signal.signal(signal.SIGINT, lambda *_: stop.update(now=True))
    signal.signal(signal.SIGTERM, lambda *_: stop.update(now=True))

    start = time.time()
    n = 0
    next_overhead = start
    with open(os.path.join(args.out, "quota.csv"), "w") as f, \
            open(os.path.join(args.out, "overhead.csv"), "w") as fo:
        f.write(",".join(QUOTA_FIELDS) + "\n")
        fo.write(",".join(OVERHEAD_FIELDS) + "\n")
        while not stop["now"] and (args.duration <= 0 or time.time() - start < args.duration):
            try:
                for r in snapshot(mapping, args.context):
                    f.write(",".join(str(r[k]) for k in QUOTA_FIELDS) + "\n")
                f.flush()
            except RuntimeError as e:  # one failed poll should not end the run
                print(f"poll failed: {e}", file=sys.stderr)
            if args.overhead_interval > 0 and time.time() >= next_overhead:
                next_overhead += args.overhead_interval
                try:
                    for r in overhead_rows(args.context):
                        fo.write(",".join(str(r[k]) for k in OVERHEAD_FIELDS) + "\n")
                    fo.flush()
                except (RuntimeError, ValueError) as e:
                    print(f"overhead poll failed: {e}", file=sys.stderr)
            n += 1
            time.sleep(max(0.0, start + n * args.interval - time.time()))
    print(f"collected {n} samples", file=sys.stderr)


if __name__ == "__main__":
    main()
