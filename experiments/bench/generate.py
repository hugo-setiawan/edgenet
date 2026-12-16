"""Workload generator: one Deployment per namespace, replicas set from a scenario CSV.

At the start of every scenario minute it sets spec.replicas of each Deployment
and appends one row per namespace to demand.csv. D_t(v) in the analysis comes
from this log. It also writes run.json with the run's timing.

  python3 -m bench.generate --scenario scenarios/S1.csv --namespaces namespaces.json \
      --config static --out results/static/S1/run01 [--minute-seconds 60] \
      [--cpu-scale 1 --mem-scale 1]

namespaces.json maps logical names to real namespaces:
  {"a": {"namespace": "tenant-a", "quota": "core-quota"},
   "a1": {"namespace": "a1-197803d8", "quota": "sub-quota"}, ...}
Scenario namespaces missing from namespaces.json are skipped.
"""

import argparse
import json
import os
import sys
import time

from .common import DEMAND_FIELDS, kubectl, load_hierarchy, read_json, read_scenario, write_json

DEPLOYMENT = "bench-workload"
IMAGE = "registry.k8s.io/pause:3.9"


def deployment_manifest(namespace: str, cpu_m: int, mem_mi: int) -> dict:
    res = {"cpu": f"{cpu_m}m", "memory": f"{mem_mi}Mi"}
    return {
        "apiVersion": "apps/v1",
        "kind": "Deployment",
        "metadata": {"name": DEPLOYMENT, "namespace": namespace, "labels": {"app": DEPLOYMENT}},
        "spec": {
            "replicas": 0,
            "selector": {"matchLabels": {"app": DEPLOYMENT}},
            "template": {
                "metadata": {"labels": {"app": DEPLOYMENT}},
                "spec": {
                    # pause exits at once; 0 keeps scale-down from lagging the demand log
                    "terminationGracePeriodSeconds": 0,
                    "containers": [{"name": "pause", "image": IMAGE,
                                    "resources": {"requests": res, "limits": res}}],
                },
            },
        },
    }


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--scenario", required=True)
    ap.add_argument("--namespaces", required=True, help="namespaces.json")
    ap.add_argument("--hierarchy", default="hierarchy/hierarchy.json")
    ap.add_argument("--config", required=True, choices=["static", "dynamic", "weighted"])
    ap.add_argument("--out", required=True, help="run directory")
    ap.add_argument("--minute-seconds", type=float, default=60, help="length of one scenario minute")
    ap.add_argument("--cpu-scale", type=int, default=1)
    ap.add_argument("--mem-scale", type=int, default=1)
    ap.add_argument("--context", help="kubectl context")
    args = ap.parse_args(argv)

    namespaces, profiles = load_hierarchy(args.hierarchy, args.cpu_scale, args.mem_scale)
    hier = {ns.name: ns for ns in namespaces}
    mapping = read_json(args.namespaces)
    scenario = read_scenario(args.scenario)
    minutes = max(scenario) + 1
    active = [n for n in hier if n in mapping]
    skipped = sorted(set(scenario[0]) - set(active))
    if skipped:
        print(f"skipping namespaces not in {args.namespaces}: {', '.join(skipped)}", file=sys.stderr)

    os.makedirs(args.out, exist_ok=True)
    for name in active:
        p = profiles[hier[name].profile]
        kubectl(["apply", "-f", "-"], args.context,
                stdin=json.dumps(deployment_manifest(mapping[name]["namespace"], p.cpu_m, p.mem_mi)))

    run = {"scenario": os.path.splitext(os.path.basename(args.scenario))[0], "config": args.config,
           "minutes": minutes, "minute_seconds": args.minute_seconds,
           "cpu_scale": args.cpu_scale, "mem_scale": args.mem_scale, "namespaces": active}
    start = time.time()
    run["start"] = start
    write_json(os.path.join(args.out, "run.json"), run)

    last: dict[str, int] = {}
    with open(os.path.join(args.out, "demand.csv"), "w") as f:
        f.write(",".join(DEMAND_FIELDS) + "\n")
        for minute in range(minutes):
            time.sleep(max(0.0, start + minute * args.minute_seconds - time.time()))
            for name in active:
                n = scenario[minute][name]
                p = profiles[hier[name].profile]
                ts = time.time()
                if last.get(name) != n:
                    kubectl(["-n", mapping[name]["namespace"], "scale", f"deployment/{DEPLOYMENT}",
                             f"--replicas={n}"], args.context)
                    last[name] = n
                f.write(f"{ts:.3f},{name},{n},{p.cpu_m},{p.mem_mi}\n")
            f.flush()
            print(f"minute {minute}/{minutes - 1}", file=sys.stderr)
        time.sleep(max(0.0, start + minutes * args.minute_seconds - time.time()))

    run["end"] = time.time()
    write_json(os.path.join(args.out, "run.json"), run)


if __name__ == "__main__":
    main()
