import unittest

from bench.controllog import parse, summarize

LOG = """\
2026-12-08T07:00:00.100000000Z I1208 07:00:00.100000       1 controller.go:137] round done in 1200us
2026-12-08T07:00:05.000000000Z I1208 07:00:05.000000       1 controller.go:395] quota write a1-197803d8 adjustment=map[cpu:-100m]
2026-12-08T07:00:05.010000000Z I1208 07:00:05.010000       1 controller.go:421] evicted a2-1/bench-workload-x (borrowed quota reclaimed)
2026-12-08T07:00:05.020000000Z I1208 07:00:05.020000       1 controller.go:137] round done in 3400us
not a klog line
"""


class ControllerLogTest(unittest.TestCase):
    def test_parse(self):
        rounds, writes, ev = parse(LOG.splitlines(), {"a1-197803d8": "a1", "a2-1": "a2"})
        self.assertEqual([r["duration_us"] for r in rounds], [1200, 3400])
        self.assertEqual(writes[0]["namespace"], "a1")
        self.assertEqual(writes[0]["adjustment"], "map[cpu:-100m]")
        self.assertEqual(ev[0], {"timestamp": f"{1796713205.01:.3f}", "namespace": "a2", "pod": "bench-workload-x"})
        s = summarize(rounds, writes, ev)
        self.assertEqual((s["rounds"], s["quota_writes"], s["evictions"]), (2, 1, 1))
        self.assertEqual(s["round_us"]["max"], 3400)


if __name__ == "__main__":
    unittest.main()
