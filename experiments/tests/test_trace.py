import os
import unittest

from bench.common import load_hierarchy
from bench.trace import BUCKET, DAY, compress, s1_trace, select_apps


def flat(cores, containers=5, start=DAY):
    return {b: (containers, cores) for b in range(start, start + DAY, BUCKET)}


class TraceTest(unittest.TestCase):
    def test_select_needs_full_coverage_and_ranks_by_containers(self):
        usage = {"big": flat(1.0, containers=9), "small": flat(1.0, containers=2), "gappy": flat(1.0, containers=50)}
        del usage["gappy"][DAY + BUCKET]
        self.assertEqual(select_apps(usage, DAY, 2), ["big", "small"])

    def test_compress_means_buckets(self):
        series = flat(1.0)
        series[DAY] = (5, 3.0)  # first bucket of minute 0 (288 buckets / 60 min = 4.8 per minute)
        u = compress(series, DAY, 60)
        self.assertEqual(len(u), 60)
        self.assertAlmostEqual(u[0], (3.0 + 4 * 1.0) / 5)
        self.assertAlmostEqual(u[1], 1.0)

    def test_replicas_have_mean_k(self):
        namespaces, profiles = load_hierarchy(os.path.join(os.path.dirname(__file__), "..", "hierarchy", "hierarchy.json"))
        usage = {}
        for i in range(len(namespaces)):
            s = flat(1.0, containers=10 + i)
            for j, b in enumerate(sorted(s)):
                s[b] = (10 + i, 1.0 + (0.5 if j < 144 else -0.5))  # high first half, low second half
            usage[f"app_{i}"] = s
        rows, mapping = s1_trace(namespaces, profiles, usage, DAY, 60)
        for ns in namespaces:
            n = [r[2] for r in rows if r[1] == ns.name]
            self.assertEqual(len(n), 60)
            self.assertAlmostEqual(sum(n) / 60, ns.k(profiles), delta=0.5)
            self.assertGreater(n[0], n[-1])
        self.assertEqual(mapping["a"]["app_du"], "app_9")  # most containers goes first


if __name__ == "__main__":
    unittest.main()
