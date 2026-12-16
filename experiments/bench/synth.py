"""Simulate an ideal static run, with no cluster.

Writes run.json, demand.csv and quota.csv as if the generator and collector had
run against static EdgeNet: q-hat = q, and the admitted replicas are
  min(desired, q_cpu // cpu_per_replica, q_mem // mem_per_replica)
(a pod is admitted only if both CPU and memory fit). --lag delays admission to
mimic pod startup.

Uses:
  - predicted static baseline (step 1.3): if a real static run differs a lot
    from this, the harness has a bug
  - test input for bench.metrics

  python3 -m bench.synth --scenario scenarios/S1.csv --out results/predicted/static/S1/run01
"""

import argparse
import os

from .common import DEMAND_FIELDS, QUOTA_FIELDS, load_hierarchy, read_scenario, write_csv, write_json


def simulate(namespaces, profiles, scenario, interval=5.0, minute_seconds=60.0, lag=0.0, start=0.0,
             scenario_name="", cpu_scale=1, mem_scale=1):
    minutes = max(scenario) + 1
    names = [ns.name for ns in namespaces if ns.name in scenario[0]]
    hier = {ns.name: ns for ns in namespaces}

    demand = []
    for m in range(minutes):
        for name in names:
            p = profiles[hier[name].profile]
            demand.append({"timestamp": f"{start + m * minute_seconds:.3f}", "namespace": name,
                           "desired_replicas": scenario[m][name],
                           "cpu_per_replica_m": p.cpu_m, "mem_per_replica_mi": p.mem_mi})

    quota = []
    t, end = start, start + minutes * minute_seconds
    while t < end:
        for name in names:
            ns, p = hier[name], profiles[hier[name].profile]
            minute = int((t - start - lag) // minute_seconds)
            desired = scenario[minute][name] if minute >= 0 else 0
            admitted = min(desired, ns.q_cpu_m // p.cpu_m, ns.q_mem_mi // p.mem_mi)
            quota.append({"timestamp": f"{t:.3f}", "namespace": name,
                          "hard_cpu_m": ns.q_cpu_m, "hard_mem_mi": ns.q_mem_mi,
                          "used_cpu_m": admitted * p.cpu_m, "used_mem_mi": admitted * p.mem_mi,
                          "assigned_cpu_m": ns.q_cpu_m, "assigned_mem_mi": ns.q_mem_mi,
                          "pending_pods": 0})
        t += interval

    run = {"scenario": scenario_name, "config": "static", "minutes": minutes,
           "minute_seconds": minute_seconds, "start": start, "end": end, "synthetic": True,
           "lag": lag, "cpu_scale": cpu_scale, "mem_scale": mem_scale, "namespaces": names}
    return run, demand, quota


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--scenario", required=True)
    ap.add_argument("--hierarchy", default="hierarchy/hierarchy.json")
    ap.add_argument("--out", required=True)
    ap.add_argument("--interval", type=float, default=5)
    ap.add_argument("--minute-seconds", type=float, default=60)
    ap.add_argument("--lag", type=float, default=0, help="seconds from demand change to pods admitted")
    ap.add_argument("--cpu-scale", type=int, default=1)
    ap.add_argument("--mem-scale", type=int, default=1)
    args = ap.parse_args(argv)

    namespaces, profiles = load_hierarchy(args.hierarchy, args.cpu_scale, args.mem_scale)
    name = os.path.splitext(os.path.basename(args.scenario))[0]
    run, demand, quota = simulate(namespaces, profiles, read_scenario(args.scenario), args.interval,
                                  args.minute_seconds, args.lag, 0.0, name, args.cpu_scale, args.mem_scale)
    os.makedirs(args.out, exist_ok=True)
    write_json(os.path.join(args.out, "run.json"), run)
    write_csv(os.path.join(args.out, "demand.csv"), DEMAND_FIELDS, demand)
    write_csv(os.path.join(args.out, "quota.csv"), QUOTA_FIELDS, quota)
    print(f"wrote {args.out}")


if __name__ == "__main__":
    main()
