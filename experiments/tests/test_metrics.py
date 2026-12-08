"""Metric functions on a tiny hand-made trace with known values.

Two namespaces x, y. q = 1000m / 1024Mi each. One replica = 500m / 512Mi.
Demand from t=0: x wants 1 replica, y wants 4.
Samples at t=0 and t=10, window [0, 20).
"""

import os
import unittest

from bench.common import load_hierarchy, read_scenario
from bench.metrics import compute
from bench.synth import simulate

HIER = os.path.join(os.path.dirname(__file__), "..", "hierarchy", "hierarchy.json")
RUN = {"start": 0, "minutes": 2, "minute_seconds": 10, "config": "static", "scenario": "T"}


def demand(ts, ns, n):
    return {"timestamp": ts, "namespace": ns, "desired_replicas": n,
            "cpu_per_replica_m": 500, "mem_per_replica_mi": 512}


def sample(ts, ns, hard_cpu, used_cpu, assigned_cpu=1000):
    # memory mirrors CPU: 1000m <-> 1024Mi, so both resources give the same percentages
    return {"timestamp": ts, "namespace": ns,
            "hard_cpu_m": hard_cpu, "hard_mem_mi": hard_cpu * 1.024,
            "used_cpu_m": used_cpu, "used_mem_mi": used_cpu * 1.024,
            "assigned_cpu_m": assigned_cpu, "assigned_mem_mi": assigned_cpu * 1.024,
            "pending_pods": 0}


DEMAND = [demand(0, "x", 1), demand(0, "y", 4)]
STATIC = [sample(0, "x", 1000, 500), sample(0, "y", 1000, 1000),
          sample(10, "x", 1000, 500), sample(10, "y", 1000, 1000)]
# at t=10, x lends 500m to y, and y runs a third replica
DYNAMIC = [sample(0, "x", 1000, 500), sample(0, "y", 1000, 1000),
           sample(10, "x", 500, 500), sample(10, "y", 1500, 1500)]


class TestStaticTrace(unittest.TestCase):
    def setUp(self):
        self.s = compute(RUN, DEMAND, STATIC)

    def test_counts(self):
        self.assertEqual(self.s["samples"], 2)

    def test_qur_udr(self):
        for res in ("cpu", "memory"):
            m = self.s["resources"][res]
            self.assertAlmostEqual(m["qur_pct"], 75.0)   # 3000 / 4000
            self.assertAlmostEqual(m["udr_pct"], 40.0)   # 2000 / 5000

    def test_qsr(self):
        q = self.s["resources"]["cpu"]["qsr"]
        self.assertEqual(q["n"], 4)                      # x 200%, y 50%, twice each
        self.assertAlmostEqual(q["median"], 125.0)
        self.assertAlmostEqual(q["below_100_pct"], 50.0)

    def test_recoverable_and_recovered(self):
        m = self.s["resources"]["cpu"]
        self.assertAlmostEqual(m["recoverable_total"], 1000.0)  # min(500, 1000) per instant
        self.assertAlmostEqual(m["recovered_pct"], 0.0)

    def test_checks(self):
        c = self.s["checks"]
        self.assertTrue(c["static_valid"])
        self.assertEqual(c.get("guarantee_violations_cpu", 0), 0)
        self.assertEqual(c.get("conservation_violations_cpu", 0), 0)


class TestDynamicTrace(unittest.TestCase):
    def setUp(self):
        self.s = compute(dict(RUN, config="dynamic"), DEMAND, DYNAMIC)

    def test_recovered(self):
        # t=10: y admits 1500 vs 1000 static -> 500 extra of R = 500 + 500
        self.assertAlmostEqual(self.s["resources"]["cpu"]["recovered_pct"], 50.0)
        self.assertAlmostEqual(self.s["resources"]["cpu"]["udr_pct"], 30.0)  # (1000 + 500) / 5000

    def test_checks(self):
        c = self.s["checks"]
        self.assertEqual(c["quota_moved_samples_cpu"], 2)
        self.assertEqual(c.get("conservation_violations_cpu", 0), 0)
        self.assertEqual(c.get("guarantee_violations_cpu", 0), 0)

    def test_static_with_moved_quota_is_invalid(self):
        s = compute(RUN, DEMAND, DYNAMIC)
        self.assertFalse(s["checks"]["static_valid"])

    def test_conservation_and_guarantee_violations(self):
        bad = [sample(0, "x", 400, 400), sample(0, "y", 1700, 1500)]   # sum 2100 > 2000, x < min(q, D)
        c = compute(dict(RUN, config="dynamic"), DEMAND, bad)["checks"]
        self.assertEqual(c["conservation_violations_cpu"], 1)
        self.assertEqual(c["guarantee_violations_cpu"], 1)

    def test_guarantee_episode_durations(self):
        # x is below min(q, D) = 500m at t=0 and t=10, restored at t=20; y never is
        run = dict(RUN, config="dynamic", minutes=4)
        rows = []
        for t, hx in [(0, 400), (10, 400), (20, 1000), (30, 400)]:
            rows += [sample(t, "x", hx, min(hx, 500)), sample(t, "y", 2000 - hx, 1000)]
        g = compute(run, DEMAND, rows)["resources"]["cpu"]["guarantee"]
        self.assertEqual(g["episodes"], 2)      # [0, 20) closed, [30, 40) open at window end
        self.assertEqual(g["censored"], 1)
        self.assertEqual(g["max_s"], 20)
        self.assertEqual(g["median_s"], 15)


class TestReclaim(unittest.TestCase):
    def test_reclaim_time(self):
        run = dict(RUN, minutes=3)
        dem = [demand(0, "x", 1), demand(10, "x", 2)]
        q = [sample(0, "x", 1000, 500), sample(10, "x", 1000, 500), sample(20, "x", 1000, 1000)]
        ev = compute(run, dem, q, reclaim=["x"])["reclaim"]["x"]
        self.assertEqual(len(ev), 1)
        self.assertAlmostEqual(ev[0]["at_s"], 10)
        self.assertAlmostEqual(ev[0]["cpu_s"], 10)


class TestSynth(unittest.TestCase):
    def test_static_sim_is_valid_and_caps_at_quota(self):
        nss, profiles = load_hierarchy(HIER)
        scenario = {0: {"a": 10}, 1: {"a": 1}}   # a: k = 4
        run, dem, quota = simulate(nss, profiles, scenario, interval=30, minute_seconds=60)
        self.assertEqual([r["used_cpu_m"] for r in quota], [2000, 2000, 500, 500])
        s = compute(run, dem, quota)
        self.assertTrue(s["checks"]["static_valid"])
        self.assertEqual(s["checks"].get("guarantee_violations_cpu", 0), 0)


if __name__ == "__main__":
    unittest.main()


class TestJointBound(unittest.TestCase):
    def test_memory_limits_cpu(self):
        from bench.metrics import _joint_extra
        # 4 unmet replicas of 100m/256Mi, but only 512Mi free: 2 fit, CPU extra 200m
        self.assertEqual(_joint_extra([(4, 100, 256)], {"cpu": 1000, "memory": 512}, "cpu"), 200)

    def test_two_profiles_pick_best_mix(self):
        from bench.metrics import _joint_extra
        groups = [(3, 50, 25), (3, 25, 100)]   # cpu-heavy and memory-heavy replicas
        free = {"cpu": 100, "memory": 200}
        self.assertEqual(_joint_extra(groups, free, "cpu"), 100)    # 2 cpu-heavy
        self.assertEqual(_joint_extra(groups, free, "memory"), 200)  # 2 memory-heavy
