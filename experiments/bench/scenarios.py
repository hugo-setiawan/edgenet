"""Write the S1, S2, S3 scenario CSVs (Section V-C of access.tex).

Columns: minute, namespace, replicas. k(v) = 2 q_cpu(v) in cores, which is the
number of replicas that exactly fills the quota of v. Replica counts do not
depend on the quota scale.

  python3 -m bench.scenarios --hierarchy hierarchy/hierarchy.json --out scenarios
  python3 -m bench.scenarios ... --minutes 10 --period 5     # short run for kind

S1 is also written at the --sweep amplitudes (default 0.25 and 0.75) as S1_A25.csv
and S1_A75.csv. S1.csv itself uses amplitude 0.5.

Event times in S2/S3 are given for 60 minutes and scaled to --minutes.
Rounding is half-up everywhere.
"""

import argparse
import math
import os

from .common import SCENARIO_FIELDS, load_hierarchy, round_half_up, write_csv

S2_BURSTS = {"a": (10, 2.0), "b1": (25, 2.0), "a21": (40, 2.0),
             "c": (50, 4.0), "b2": (50, 4.0), "a1": (50, 4.0)}
S2_BURST_MINUTES = 5
S3_STEADY = {"a", "b", "b2", "c", "c2"}
S3_LENDERS = {"a1", "b1"}
S3_BORROWERS = {"a2", "a21", "c1"}


def _at(minute60: int, minutes: int) -> int:
    return round_half_up(minute60 * minutes / 60)


def s1(namespaces, profiles, minutes=60, period=20, amplitude=0.5):
    n = len(namespaces)
    rows = []
    for t in range(minutes):
        for i, ns in enumerate(namespaces):
            phi = 2 * math.pi * i / n
            k = ns.k(profiles)
            rows.append((t, ns.name, round_half_up(k * (1 + amplitude * math.sin(2 * math.pi * t / period + phi)))))
    return rows


def s2(namespaces, profiles, minutes=60):
    dur = max(1, _at(S2_BURST_MINUTES, minutes))
    rows = []
    for t in range(minutes):
        for ns in namespaces:
            k = ns.k(profiles)
            factor = 0.5
            if ns.name in S2_BURSTS:
                start, burst = S2_BURSTS[ns.name]
                start = _at(start, minutes)
                if start <= t < start + dur:
                    factor = burst
            rows.append((t, ns.name, round_half_up(factor * k)))
    return rows


def s3(namespaces, profiles, minutes=60):
    switch = _at(30, minutes)
    rows = []
    for t in range(minutes):
        for ns in namespaces:
            k = ns.k(profiles)
            if ns.name in S3_STEADY:
                factor = 0.8
            elif ns.name in S3_LENDERS:
                factor = 0.2 if t < switch else 1.0
            elif ns.name in S3_BORROWERS:
                factor = 1.5
            else:
                raise ValueError(f"S3 has no role for namespace {ns.name}")
            rows.append((t, ns.name, round_half_up(factor * k)))
    return rows


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--hierarchy", default="hierarchy/hierarchy.json")
    ap.add_argument("--out", default="scenarios")
    ap.add_argument("--minutes", type=int, default=60)
    ap.add_argument("--period", type=float, default=20, help="S1 period in minutes")
    ap.add_argument("--sweep", type=float, nargs="*", default=[0.25, 0.75],
                    help="extra S1 amplitudes, written as S1_A<100*amplitude>.csv")
    args = ap.parse_args(argv)

    namespaces, profiles = load_hierarchy(args.hierarchy)  # replica counts use unscaled values
    os.makedirs(args.out, exist_ok=True)
    for name, rows in (("S1", s1(namespaces, profiles, args.minutes, args.period)),
                       ("S2", s2(namespaces, profiles, args.minutes)),
                       ("S3", s3(namespaces, profiles, args.minutes)),
                       *((f"S1_A{round_half_up(100 * a):02d}", s1(namespaces, profiles, args.minutes, args.period, a))
                         for a in args.sweep)):
        path = os.path.join(args.out, f"{name}.csv")
        write_csv(path, SCENARIO_FIELDS, [dict(zip(SCENARIO_FIELDS, r)) for r in rows])
        print(f"wrote {path} ({len(rows)} rows)")


if __name__ == "__main__":
    main()
