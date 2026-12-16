"""Trace-driven scenario S1T from the Alibaba cluster-trace-v2018.

Input is traces/alibaba-v2018/usage_by_app_300s.csv, written by
traces/tools/stream_usage.sh (columns app_du, bucket_start_s, containers,
cpu_cores). Steps:

1. Window: one day of the trace, [--start, --start + 86400) seconds.
   The default is [172800, 259200), the first full day of usage data.
2. Apps: the apps that report in every 5-minute bucket of the window,
   ranked by median number of reporting containers (ties by name). The top
   ones are assigned to the namespaces in Table I order. Apps are not picked
   by how much their usage varies.
3. Time: the day is compressed into --minutes minutes. Minute m is the mean
   CPU usage of the buckets that start in its share of the day.
4. Replicas: n_t(v) = round(k(v) * u_t / mean(u)), so that each namespace's
   mean demand is its quota, as in S1. This is the HPA rule
   n = ceil(usage / (target * request)) with the target chosen so that the
   mean comes out at k(v), up to rounding.

  python3 -m bench.trace --usage traces/alibaba-v2018/usage_by_app_300s.csv --out scenarios
"""

import argparse
import csv
import json
import os
import statistics
from collections import defaultdict

from .common import SCENARIO_FIELDS, load_hierarchy, round_half_up, write_csv

DAY = 86400
BUCKET = 300


def load_usage(path):
    """app -> {bucket_start_s: (containers, cpu_cores)}"""
    usage = defaultdict(dict)
    with open(path, newline="") as f:
        for r in csv.DictReader(f):
            usage[r["app_du"]][int(r["bucket_start_s"])] = (int(r["containers"]), float(r["cpu_cores"]))
    return usage


def select_apps(usage, start, count):
    buckets = list(range(start, start + DAY, BUCKET))
    ranked = []
    for app, series in usage.items():
        if all(b in series for b in buckets):
            med = statistics.median(series[b][0] for b in buckets)
            ranked.append((-med, app))
    ranked.sort()
    if len(ranked) < count:
        raise SystemExit(f"only {len(ranked)} apps cover the whole window, need {count}")
    return [app for _, app in ranked[:count]]


def compress(series, start, minutes):
    """Mean CPU usage per compressed minute."""
    per_minute = DAY / minutes
    out = []
    for m in range(minutes):
        lo, hi = start + m * per_minute, start + (m + 1) * per_minute
        vals = [series[b][1] for b in range(start, start + DAY, BUCKET) if lo <= b < hi]
        if not vals:
            raise SystemExit(f"minute {m} has no bucket; use fewer minutes")
        out.append(sum(vals) / len(vals))
    return out


def s1_trace(namespaces, profiles, usage, start, minutes):
    apps = select_apps(usage, start, len(namespaces))
    rows, mapping = [], {}
    for ns, app in zip(namespaces, apps):
        u = compress(usage[app], start, minutes)
        mean = sum(u) / len(u)
        k = ns.k(profiles)
        mapping[ns.name] = {"app_du": app, "mean_cores": round(mean, 3),
                            "peak_to_mean": round(max(u) / mean, 3), "trough_to_mean": round(min(u) / mean, 3)}
        for t, x in enumerate(u):
            rows.append((t, ns.name, round_half_up(k * x / mean)))
    rows.sort()
    return rows, mapping


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--hierarchy", default="hierarchy/hierarchy.json")
    ap.add_argument("--usage", default="traces/alibaba-v2018/usage_by_app_300s.csv")
    ap.add_argument("--out", default="scenarios")
    ap.add_argument("--start", type=int, default=2 * DAY,
                    help="window start in trace seconds (default 172800: usage starts at 86400 and has a 90-minute gap on that first day)")
    ap.add_argument("--minutes", type=int, default=60)
    args = ap.parse_args(argv)

    namespaces, profiles = load_hierarchy(args.hierarchy)
    rows, mapping = s1_trace(namespaces, profiles, load_usage(args.usage), args.start, args.minutes)
    os.makedirs(args.out, exist_ok=True)
    path = os.path.join(args.out, "S1T.csv")
    write_csv(path, SCENARIO_FIELDS, [dict(zip(SCENARIO_FIELDS, r)) for r in rows])
    with open(os.path.join(args.out, "S1T_apps.json"), "w") as f:
        json.dump({"source": "Alibaba cluster-trace-v2018 container_usage", "window_start_s": args.start,
                   "window_s": DAY, "minutes": args.minutes, "namespaces": mapping}, f, indent=2)
    print(f"wrote {path} ({len(rows)} rows)")


if __name__ == "__main__":
    main()
