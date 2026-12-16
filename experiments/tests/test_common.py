import os
import unittest

from bench.common import cpu_m, load_hierarchy, mem_mi, round_half_up

HIER = os.path.join(os.path.dirname(__file__), "..", "hierarchy", "hierarchy.json")


class TestQuantities(unittest.TestCase):
    def test_cpu(self):
        for q, want in [("1", 1000), ("1000m", 1000), ("500m", 500), ("0.5", 500), ("2k", 2_000_000),
                        ("1e3", 1_000_000), ("100u", 1), (2, 2000)]:
            self.assertEqual(cpu_m(q), want, q)

    def test_memory_units_compare_equal(self):
        self.assertEqual(mem_mi("1Gi"), mem_mi("1024Mi"))
        self.assertEqual(mem_mi("1Gi"), 1024)
        self.assertEqual(mem_mi(str(2**20)), 1)
        self.assertAlmostEqual(mem_mi("1M"), 10**6 / 2**20)

    def test_bad_quantity(self):
        with self.assertRaises(ValueError):
            cpu_m("12 cores")

    def test_round_half_up(self):
        self.assertEqual(round_half_up(2.5), 3)  # round() would give 2
        self.assertEqual(round_half_up(1.2), 1)


class TestHierarchy(unittest.TestCase):
    def test_table1_totals(self):
        nss, _ = load_hierarchy(HIER)
        self.assertEqual(len(nss), 10)
        self.assertEqual(sum(n.q_cpu_m for n in nss), 24000)
        self.assertEqual(sum(n.q_mem_mi for n in nss), 48 * 1024)

    def test_k_is_2q_for_both_profiles(self):
        nss, profiles = load_hierarchy(HIER)
        for n in nss:
            self.assertEqual(n.k(profiles), 2 * n.q_cpu_m // 1000, n.name)

    def test_scaling_keeps_k(self):
        nss, profiles = load_hierarchy(HIER, cpu_scale=5, mem_scale=4)
        self.assertEqual(profiles["mem"].cpu_m, 50)
        self.assertEqual(profiles["cpu"].mem_mi, 128)
        for n in nss:
            self.assertEqual(n.k(profiles), 2 * n.q_cpu_m * 5 // 1000, n.name)

    def test_cpu_scale_4_is_rejected(self):
        # 250m / 4 = 62.5m is not a whole millicore
        with self.assertRaises(ValueError):
            load_hierarchy(HIER, cpu_scale=4)


if __name__ == "__main__":
    unittest.main()
