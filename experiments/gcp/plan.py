"""Write one run queue per cluster for the full matrix.

  python3 gcp/plan.py --clusters 5 --runs 3 --out queues
  python3 gcp/plan.py --clusters 5 --runs 3 --configs weighted --out queues-weighted

Runs of the same scenario and run number that use different configurations
form a group that goes to the same cluster, so each comparison shares
hardware. Groups are dealt round-robin, and the order inside a group
alternates, so neither config always runs first.
"""
import argparse
import os

SCENARIOS = ["S1", "S1_A25", "S1_A75", "S1T", "S2", "S3"]
CONFIGS = {"static", "dynamic", "weighted"}


def plan(clusters: int, runs: int, configs):
    queues = [[] for _ in range(clusters)]
    groups = [(s, r) for r in range(1, runs + 1) for s in SCENARIOS]
    for i, (s, r) in enumerate(groups):
        order = tuple(configs) if i % 2 == 0 else tuple(reversed(configs))
        queues[i % clusters] += [(s, c, f"run{r:02d}") for c in order]
    return queues


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--clusters", type=int, default=5)
    ap.add_argument("--runs", type=int, default=3)
    ap.add_argument("--configs", default="static,dynamic,weighted",
                    help="comma-separated configs per group")
    ap.add_argument("--out", default="queues")
    a = ap.parse_args()
    configs = [c.strip() for c in a.configs.split(",") if c.strip()]
    bad = [c for c in configs if c not in CONFIGS]
    if bad:
        ap.error(f"unknown configs: {', '.join(bad)} (known: {', '.join(sorted(CONFIGS))})")
    os.makedirs(a.out, exist_ok=True)
    for i, q in enumerate(plan(a.clusters, a.runs, configs), 1):
        with open(os.path.join(a.out, f"c{i}.txt"), "w") as f:
            f.writelines(" ".join(x) + "\n" for x in q)
        print(f"c{i}: {len(q)} runs")


if __name__ == "__main__":
    main()
