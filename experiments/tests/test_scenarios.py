import os
import unittest

from bench.common import load_hierarchy
from bench.scenarios import s1, s2, s3

HIER = os.path.join(os.path.dirname(__file__), "..", "hierarchy", "hierarchy.json")


def as_dict(rows):
    return {(t, ns): n for t, ns, n in rows}


class TestScenarios(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.nss, cls.profiles = load_hierarchy(HIER)
        cls.hier = {n.name: n for n in cls.nss}

    def test_s1_hand_values(self):
        d = as_dict(s1(self.nss, self.profiles))
        # a: index 0, phase 0, k = 4
        self.assertEqual(d[(0, "a")], 4)
        self.assertEqual(d[(5, "a")], 6)    # sin(pi/2) = 1
        self.assertEqual(d[(15, "a")], 2)   # sin(3pi/2) = -1
        # b: index 4, phase 4pi/5, k = 4: 4 * (1 + 0.5 sin(0.8 pi)) = 5.18
        self.assertEqual(d[(0, "b")], 5)
        self.assertEqual(len(d), 600)

    def test_s2_hand_values(self):
        d = as_dict(s2(self.nss, self.profiles))
        self.assertEqual(d[(9, "a")], 2)    # 0.5 * 4
        self.assertEqual(d[(10, "a")], 8)   # 2 * 4
        self.assertEqual(d[(14, "a")], 8)
        self.assertEqual(d[(15, "a")], 2)
        self.assertEqual(d[(50, "a1")], 24)  # 4 * 6
        self.assertEqual(d[(55, "a1")], 3)
        self.assertEqual(d[(50, "a2")], 2)

    def test_s3_hand_values(self):
        d = as_dict(s3(self.nss, self.profiles))
        self.assertEqual(d[(29, "a1")], 1)   # 0.2 * 6 = 1.2
        self.assertEqual(d[(30, "a1")], 6)   # k
        self.assertEqual(d[(0, "a2")], 6)    # 1.5 * 4
        self.assertEqual(d[(0, "c")], 5)     # 0.8 * 6 = 4.8

    def test_s2_minute_50_deficit_exceeds_surplus(self):
        """Paper claim: at minute 50 not all extra demand can be admitted (CPU and memory)."""
        d = as_dict(s2(self.nss, self.profiles))
        for res in ("cpu", "mem"):
            surplus = deficit = 0
            for ns in self.nss:
                p = self.profiles[ns.profile]
                req = p.cpu_m if res == "cpu" else p.mem_mi
                q = ns.q_cpu_m if res == "cpu" else ns.q_mem_mi
                demand = d[(50, ns.name)] * req
                surplus += max(0, q - demand)
                deficit += max(0, demand - q)
            self.assertGreater(deficit, surplus, res)

    def test_short_run_scales_event_times(self):
        d = as_dict(s3(self.nss, self.profiles, minutes=10))
        self.assertEqual(d[(4, "a1")], 1)
        self.assertEqual(d[(5, "a1")], 6)


if __name__ == "__main__":
    unittest.main()
