"""Compute the paper's metrics for one run directory and write summary.json.

Inputs in the run directory: run.json, demand.csv, quota.csv.
Only samples inside the scenario window [start, start + minutes * minute_seconds) count.

Per resource (cpu, memory), with D from demand.csv and q, q-hat, A from quota.csv:
  QSR_t(v) = q-hat / D * 100 for D > 0          distribution (mean, median, p10..p90)
  QUR      = sum A / sum q-hat * 100
  UDR      = sum max(0, D - A) / sum D * 100   (A > D happens briefly on scale-down;
                                               clipped, and counted in a_above_d)
  R_t      = min(sum (q - D)+, sum (D - q)+)   recoverable quota, uses assigned q
  recovered_pct = sum_t sum_v (min(A, D) - min(q, D))+ / sum_t R_t * 100
             share of R_t that was actually admitted on top of what static allows
  recoverable_pct_of_demand = sum_t R_t / sum D * 100
             per-resource bound; NOT a ceiling when pods need both resources
             (a pod blocked by memory quota also leaves its CPU demand unmet)
Joint (per-pod) bound, under "joint" per resource:
  static replicas  s_v = min(n_v, floor(q_cpu/c_v), floor(q_mem/m_v))
  free pool        F_r = sum_v q_r - sum_v s_v * size_r
  J_t(r) = max over extra replicas x_v <= n_v - s_v with
           sum x_v c_v <= F_cpu and sum x_v m_v <= F_mem  of  sum x_v size_r(v)
  joint.recoverable_pct_of_demand = sum_t J_t / sum D * 100
  joint.static_udr_pct = sum (D - s*size) / sum D * 100   (predicted static UDR)
  joint.recovered_pct  = sum_t sum_v (min(A, D) - s_v*size)+ / sum_t J_t * 100
Checks:
  conservation_violations  instants with sum q-hat > sum q
  quota_below_total        instants with sum q-hat < sum q (round in progress)
  guarantee_violations     (v, t) with q-hat < min(q, D)
                           episodes: maximal runs of consecutive violating samples
                           per (v, resource); duration = first clean sample - first
                           violating sample (seconds), reported under "guarantee"
  quota_moved_samples      (v, t) with q-hat != q; must be 0 for a static run
  pending_samples          (v, t) with unschedulable pods; must be 0 (nodes not full)
Reclaim (S3 lenders a1, b1 by default): for each rise in desired replicas, the
time until A >= min(q, D). Resolution is the collector interval.

  python3 -m bench.metrics results/static/S1/run01 [--reclaim a1,b1]
"""

import argparse
import bisect
import os
from collections import defaultdict

from .common import read_csv, read_json, write_json

RESOURCES = {"cpu": ("cpu_m", "cpu_per_replica_m"), "memory": ("mem_mi", "mem_per_replica_mi")}
EPS = 1e-6


def percentile(sorted_vals, p):
    if not sorted_vals:
        return None
    i = (len(sorted_vals) - 1) * p / 100
    lo, hi = int(i), min(int(i) + 1, len(sorted_vals) - 1)
    return sorted_vals[lo] + (sorted_vals[hi] - sorted_vals[lo]) * (i - lo)


def _joint_extra(groups, free, res):
    """Max extra admitted `res` over replica groups [(count, c, m)] within free cpu/mem."""
    best = 0.0
    def rec(i, fc, fm, acc):
        nonlocal best
        if i == len(groups):
            best = max(best, acc)
            return
        n, c, m = groups[i]
        top = min(n, int(fc // c) if c > 0 else n, int(fm // m) if m > 0 else n)
        if i == len(groups) - 1:
            best = max(best, acc + top * (c if res == "cpu" else m))
            return
        for x in range(top, -1, -1):
            rec(i + 1, fc - x * c, fm - x * m, acc + x * (c if res == "cpu" else m))
    rec(0, free["cpu"], free["memory"], 0.0)
    return best


class Demand:
    """D_t(v): last logged desired replicas at or before t, times requests per replica."""

    def __init__(self, rows):
        series = defaultdict(list)
        for r in rows:
            series[r["namespace"]].append((float(r["timestamp"]), int(r["desired_replicas"]),
                                           float(r["cpu_per_replica_m"]), float(r["mem_per_replica_mi"])))
        self.series = {ns: sorted(s) for ns, s in series.items()}
        self.times = {ns: [x[0] for x in s] for ns, s in self.series.items()}

    def at(self, ns, t) -> dict:
        i = bisect.bisect_right(self.times.get(ns, []), t) - 1
        if i < 0:
            return {"cpu": 0.0, "memory": 0.0}
        _, n, c, m = self.series[ns][i]
        return {"cpu": n * c, "memory": n * m}

    def replicas(self, ns, t):
        i = bisect.bisect_right(self.times.get(ns, []), t) - 1
        if i < 0:
            return 0, 0.0, 0.0
        _, n, c, m = self.series[ns][i]
        return n, c, m

    def rises(self, ns):
        s = self.series.get(ns, [])
        return [s[i][0] for i in range(1, len(s)) if s[i][1] > s[i - 1][1]]


def _sample(row, res):
    unit = RESOURCES[res][0]
    return float(row[f"assigned_{unit}"]), float(row[f"hard_{unit}"]), float(row[f"used_{unit}"])


def compute(run: dict, demand_rows: list[dict], quota_rows: list[dict], reclaim=()) -> dict:
    t0 = float(run["start"])
    t1 = t0 + run["minutes"] * run["minute_seconds"]
    demand = Demand(demand_rows)

    instants = defaultdict(dict)  # ts -> {ns: row}
    for r in quota_rows:
        instants[float(r["timestamp"])][r["namespace"]] = r
    in_window = sorted(t for t in instants if t0 <= t < t1)

    out = {"run": run, "samples": len(in_window), "resources": {}}
    checks = defaultdict(int)
    for res in RESOURCES:
        sum_a = sum_qh = sum_d = sum_unmet = sum_r = sum_extra = 0.0
        qsr = []
        a_above_d = 0
        open_since = {}  # ns -> first violating timestamp of the current episode
        durations = []
        for t in in_window:
            tot_q = tot_qh = surplus = deficit = 0.0
            for ns, row in instants[t].items():
                q, qh, a = _sample(row, res)
                d = demand.at(ns, t)[res]
                sum_a += a
                sum_qh += qh
                sum_d += d
                sum_unmet += max(0.0, d - a)
                a_above_d += a > d + EPS
                if d > 0:
                    qsr.append(qh / d * 100)
                surplus += max(0.0, q - d)
                deficit += max(0.0, d - q)
                sum_extra += max(0.0, min(a, d) - min(q, d))
                tot_q += q
                tot_qh += qh
                violated = qh < min(q, d) - EPS
                checks[f"guarantee_violations_{res}"] += violated
                if violated:
                    open_since.setdefault(ns, t)
                elif ns in open_since:
                    durations.append(t - open_since.pop(ns))
                checks[f"quota_moved_samples_{res}"] += abs(qh - q) > EPS
                if res == "cpu":
                    checks["pending_samples"] += int(row["pending_pods"]) > 0
            sum_r += min(surplus, deficit)
            checks[f"conservation_violations_{res}"] += tot_qh > tot_q + EPS
            checks[f"quota_below_total_{res}"] += tot_qh < tot_q - EPS
        durations.extend(t1 - ts for ts in open_since.values())  # still open at window end
        durations.sort()
        qsr.sort()
        out["resources"][res] = {
            "guarantee": {
                "episodes": len(durations),
                "censored": len(open_since),
                "mean_s": sum(durations) / len(durations) if durations else None,
                "median_s": percentile(durations, 50),
                "p95_s": percentile(durations, 95),
                "max_s": durations[-1] if durations else None,
            },
            "qur_pct": sum_a / sum_qh * 100 if sum_qh else None,
            "udr_pct": sum_unmet / sum_d * 100 if sum_d else None,
            "recovered_pct": sum_extra / sum_r * 100 if sum_r else None,
            "recoverable_total": sum_r,
            "recoverable_pct_of_demand": sum_r / sum_d * 100 if sum_d else None,
            "a_above_d": a_above_d,
            "qsr": {
                "n": len(qsr),
                "mean": sum(qsr) / len(qsr) if qsr else None,
                "p10": percentile(qsr, 10), "p25": percentile(qsr, 25), "median": percentile(qsr, 50),
                "p75": percentile(qsr, 75), "p90": percentile(qsr, 90),
                "below_100_pct": sum(v < 100 - EPS for v in qsr) / len(qsr) * 100 if qsr else None,
            },
        }
    joint = {r: {"bound": 0.0, "extra": 0.0, "d": 0.0, "static_unmet": 0.0} for r in RESOURCES}
    for t in in_window:
        free = {"cpu": 0.0, "memory": 0.0}
        groups = defaultdict(int)
        static_rep = {}
        for ns, row in instants[t].items():
            n, c, m = demand.replicas(ns, t)
            qc, qm = float(row["assigned_cpu_m"]), float(row["assigned_mem_mi"])
            sv = min(n, int(qc // c + EPS) if c else n, int(qm // m + EPS) if m else n)
            static_rep[ns] = (sv, c, m)
            free["cpu"] += qc - sv * c
            free["memory"] += qm - sv * m
            if n > sv:
                groups[(c, m)] += n - sv
            for res, size in (("cpu", c), ("memory", m)):
                d = n * size
                joint[res]["d"] += d
                joint[res]["static_unmet"] += d - sv * size
                _, _, a = _sample(row, res)
                joint[res]["extra"] += max(0.0, min(a, d) - sv * size)
        glist = [(k, c, m) for (c, m), k in sorted(groups.items())]
        for res in RESOURCES:
            joint[res]["bound"] += _joint_extra(glist, free, res)
    for res, j in joint.items():
        out["resources"][res]["joint"] = {
            "recoverable_total": j["bound"],
            "recoverable_pct_of_demand": j["bound"] / j["d"] * 100 if j["d"] else None,
            "static_udr_pct": j["static_unmet"] / j["d"] * 100 if j["d"] else None,
            "recovered_pct": j["extra"] / j["bound"] * 100 if j["bound"] else None,
        }

    checks = dict(checks)
    checks["static_valid"] = (run.get("config") != "static" or
                              checks.get("quota_moved_samples_cpu", 0) + checks.get("quota_moved_samples_memory", 0) == 0)
    out["checks"] = checks

    all_times = sorted(instants)
    out["reclaim"] = {}
    for ns in reclaim:
        events = []
        for te in demand.rises(ns):
            ev = {"at_s": te - t0}
            for res in RESOURCES:
                ev[f"{res}_s"] = None
                for t in all_times[bisect.bisect_left(all_times, te):]:
                    row = instants[t].get(ns)
                    if row is None:
                        continue
                    q, _, a = _sample(row, res)
                    if a >= min(q, demand.at(ns, t)[res]) - EPS:
                        ev[f"{res}_s"] = t - te
                        break
            events.append(ev)
        out["reclaim"][ns] = events
    return out


def analyze(run_dir, reclaim=None) -> dict:
    run = read_json(os.path.join(run_dir, "run.json"))
    if reclaim is None:
        reclaim = ["a1", "b1"] if run.get("scenario") == "S3" else []
    summary = compute(run, read_csv(os.path.join(run_dir, "demand.csv")),
                      read_csv(os.path.join(run_dir, "quota.csv")), reclaim)
    write_json(os.path.join(run_dir, "summary.json"), summary)
    return summary


def _fmt(x):
    return "-" if x is None else f"{x:.1f}"


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("run_dir")
    ap.add_argument("--reclaim", help="comma-separated namespaces (default: a1,b1 for S3)")
    args = ap.parse_args(argv)
    s = analyze(args.run_dir, args.reclaim.split(",") if args.reclaim else None)
    print(f"{s['run']['config']} {s['run']['scenario']}: {s['samples']} samples")
    for res, m in s["resources"].items():
        print(f"  {res:6}  QUR {_fmt(m['qur_pct'])}%  UDR {_fmt(m['udr_pct'])}%  "
              f"recovered {_fmt(m['recovered_pct'])}%  QSR median {_fmt(m['qsr']['median'])}%")
    bad = {k: v for k, v in s["checks"].items() if v and k != "static_valid"}
    print(f"  checks: static_valid={s['checks']['static_valid']} " + (str(bad) if bad else "no violations"))
    for ns, evs in s["reclaim"].items():
        for ev in evs:
            print(f"  reclaim {ns} at {ev['at_s']:.0f}s: cpu {ev['cpu_s']}s, memory {ev['memory_s']}s")


if __name__ == "__main__":
    main()
