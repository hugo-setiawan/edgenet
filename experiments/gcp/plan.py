"""Write one run queue per cluster for the full matrix.

  python3 gcp/plan.py --clusters 5 --runs 3 --out queues

Static and dynamic runs of the same scenario and run number form a pair that
goes to the same cluster, so each comparison shares hardware. Pairs are dealt
round-robin, and the order inside a pair alternates, so neither config always
runs first.
"""
import argparse
import os

SCENARIOS = ["S1", "S1_A25", "S1_A75", "S1T", "S2", "S3"]


def plan(clusters: int, runs: int):
    queues = [[] for _ in range(clusters)]
    pairs = [(s, r) for r in range(1, runs + 1) for s in SCENARIOS]
    for i, (s, r) in enumerate(pairs):
        order = ("static", "dynamic") if i % 2 == 0 else ("dynamic", "static")
        queues[i % clusters] += [(s, c, f"run{r:02d}") for c in order]
    return queues


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--clusters", type=int, default=5)
    ap.add_argument("--runs", type=int, default=3)
    ap.add_argument("--out", default="queues")
    a = ap.parse_args()
    os.makedirs(a.out, exist_ok=True)
    for i, q in enumerate(plan(a.clusters, a.runs), 1):
        with open(os.path.join(a.out, f"c{i}.txt"), "w") as f:
            f.writelines(" ".join(x) + "\n" for x in q)
        print(f"c{i}: {len(q)} runs")


if __name__ == "__main__":
    main()
