"""Parse the reallocation controller's log of one run (kubectl logs --timestamps).

  python3 -m bench.controllog results/dynamic/S2/run01

Reads controller.log and namespaces.json in the run directory and writes:
  rounds.csv          timestamp, duration_us        one row per round
  quota_changes.csv   timestamp, namespace, adjustment   one row per ResourceQuota write
  evictions.csv       timestamp, namespace, pod
  controller.json     counts and round-duration statistics, read by bench.metrics
Namespaces are mapped back to logical names (a, a1, ...) through namespaces.json.
"""

import argparse
import json
import os
import re
import statistics
import sys
from datetime import datetime

from .common import read_json, write_csv, write_json

LINE = re.compile(r"^(\S+)\s+[IWEF]\d{4} [\d:.]+\s+\d+ \S+\] (.*)$")
ROUND = re.compile(r"^round done in (\d+)us$")
WRITE = re.compile(r"^quota write (\S+) adjustment=(.*)$")
EVICT = re.compile(r"^evicted (\S+)/(\S+) ")


def _ts(s: str) -> float:
    return datetime.fromisoformat(s.replace("Z", "+00:00")).timestamp()


def parse(lines, logical: dict) -> tuple[list, list, list]:
    rounds, writes, evictions = [], [], []
    for line in lines:
        m = LINE.match(line.rstrip("\n"))
        if not m:
            continue
        ts, msg = _ts(m.group(1)), m.group(2)
        if r := ROUND.match(msg):
            rounds.append({"timestamp": f"{ts:.3f}", "duration_us": int(r.group(1))})
        elif w := WRITE.match(msg):
            writes.append({"timestamp": f"{ts:.3f}", "namespace": logical.get(w.group(1), w.group(1)),
                           "adjustment": w.group(2)})
        elif e := EVICT.match(msg):
            evictions.append({"timestamp": f"{ts:.3f}", "namespace": logical.get(e.group(1), e.group(1)),
                              "pod": e.group(2)})
    return rounds, writes, evictions


def summarize(rounds, writes, evictions) -> dict:
    d = sorted(r["duration_us"] for r in rounds)
    out = {"rounds": len(d), "quota_writes": len(writes), "evictions": len(evictions)}
    if d:
        out["round_us"] = {"mean": statistics.fmean(d), "median": statistics.median(d),
                           "p95": d[min(len(d) - 1, int(0.95 * len(d)))], "max": d[-1]}
    return out


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("run")
    args = ap.parse_args(argv)
    path = os.path.join(args.run, "controller.log")
    if not os.path.exists(path):
        print(f"no {path}; static run?", file=sys.stderr)
        return
    mapping = read_json(os.path.join(args.run, "namespaces.json"))
    logical = {v["namespace"]: k for k, v in mapping.items()}
    with open(path) as f:
        rounds, writes, evictions = parse(f, logical)
    write_csv(os.path.join(args.run, "rounds.csv"), ["timestamp", "duration_us"], rounds)
    write_csv(os.path.join(args.run, "quota_changes.csv"), ["timestamp", "namespace", "adjustment"], writes)
    write_csv(os.path.join(args.run, "evictions.csv"), ["timestamp", "namespace", "pod"], evictions)
    summary = summarize(rounds, writes, evictions)
    write_json(os.path.join(args.run, "controller.json"), summary)
    print(json.dumps(summary))


if __name__ == "__main__":
    main()
