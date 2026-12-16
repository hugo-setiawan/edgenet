"""Shared helpers: Kubernetes quantities, the hierarchy file, CSV/JSON I/O, kubectl.

Units used everywhere in the harness:
  CPU     integer millicores (cpu_m)
  memory  MiB, float (mem_mi)
"""

import csv
import json
import math
import re
import subprocess
from dataclasses import dataclass
from decimal import Decimal, ROUND_CEILING

# ---------------------------------------------------------------- quantities

_BINARY = {"Ki": 2**10, "Mi": 2**20, "Gi": 2**30, "Ti": 2**40, "Pi": 2**50, "Ei": 2**60}
_DECIMAL = {
    "n": Decimal("1e-9"), "u": Decimal("1e-6"), "m": Decimal("1e-3"), "": Decimal(1),
    "k": Decimal(10**3), "M": Decimal(10**6), "G": Decimal(10**9),
    "T": Decimal(10**12), "P": Decimal(10**15), "E": Decimal(10**18),
}
_QTY = re.compile(r"^([+-]?(?:[0-9]+\.?[0-9]*|\.[0-9]+)(?:[eE][+-]?[0-9]+)?)([A-Za-z]*)$")


def parse_quantity(value) -> Decimal:
    """Parse a Kubernetes quantity ("500m", "1Gi", "2", "1e3") into base units."""
    s = str(value).strip()
    m = _QTY.match(s)
    if not m:
        raise ValueError(f"bad quantity: {value!r}")
    number, suffix = Decimal(m.group(1)), m.group(2)
    if suffix in _BINARY:
        return number * _BINARY[suffix]
    if suffix in _DECIMAL:
        return number * _DECIMAL[suffix]
    raise ValueError(f"bad quantity suffix: {value!r}")


def cpu_m(value) -> int:
    """Quantity -> millicores (rounded up, like Kubernetes does for CPU)."""
    return int((parse_quantity(value) * 1000).to_integral_value(rounding=ROUND_CEILING))


def mem_mi(value) -> float:
    """Quantity -> MiB."""
    return float(parse_quantity(value) / 2**20)


def round_half_up(x: float) -> int:
    """Rounding used by the scenarios. Python's round() rounds halves to even."""
    return math.floor(x + 0.5)


# ----------------------------------------------------------------- hierarchy

@dataclass(frozen=True)
class Profile:
    cpu_m: int
    mem_mi: int


@dataclass(frozen=True)
class Namespace:
    name: str
    tenant: str
    parent: str | None
    q_cpu_m: int
    q_mem_mi: int
    profile: str

    def k(self, profiles: dict[str, Profile]) -> int:
        """Replicas of this namespace's profile that exactly fill its quota."""
        p = profiles[self.profile]
        return min(self.q_cpu_m // p.cpu_m, self.q_mem_mi // p.mem_mi)


def _div(x: int, s: int, what: str) -> int:
    if x % s:
        raise ValueError(f"{what}={x} is not divisible by scale {s}; pick another scale")
    return x // s


def load_hierarchy(path, cpu_scale: int = 1, mem_scale: int = 1):
    """Load hierarchy.json, dividing quotas and pod requests by the scales.

    CPU and memory are scaled separately. Every metric is a per-resource ratio,
    so this leaves the results unchanged, and replica counts (k = 2q) stay the same.
    The scaled values must stay whole millicores / MiB, otherwise this raises.
    """
    with open(path) as f:
        raw = json.load(f)
    profiles = {
        name: Profile(_div(p["cpu_m"], cpu_scale, f"profile {name} cpu_m"),
                      _div(p["mem_mi"], mem_scale, f"profile {name} mem_mi"))
        for name, p in raw["profiles"].items()
    }
    namespaces = [
        Namespace(n["name"], n["tenant"], n["parent"],
                  _div(n["q_cpu_m"], cpu_scale, f"{n['name']} q_cpu_m"),
                  _div(n["q_mem_mi"], mem_scale, f"{n['name']} q_mem_mi"),
                  n["profile"])
        for n in raw["namespaces"]
    ]
    return namespaces, profiles


# ------------------------------------------------------------------- CSV/JSON

QUOTA_FIELDS = ["timestamp", "namespace", "hard_cpu_m", "hard_mem_mi", "used_cpu_m", "used_mem_mi",
                "assigned_cpu_m", "assigned_mem_mi", "pending_pods"]
DEMAND_FIELDS = ["timestamp", "namespace", "desired_replicas", "cpu_per_replica_m", "mem_per_replica_mi"]
SCENARIO_FIELDS = ["minute", "namespace", "replicas"]


def read_csv(path) -> list[dict]:
    with open(path, newline="") as f:
        return list(csv.DictReader(f))


def write_csv(path, fields, rows):
    with open(path, "w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=fields)
        w.writeheader()
        w.writerows(rows)


def read_json(path):
    with open(path) as f:
        return json.load(f)


def write_json(path, obj):
    with open(path, "w") as f:
        json.dump(obj, f, indent=2, sort_keys=True)
        f.write("\n")


def read_scenario(path) -> dict[int, dict[str, int]]:
    """Scenario CSV -> {minute: {namespace: replicas}}."""
    out: dict[int, dict[str, int]] = {}
    for r in read_csv(path):
        out.setdefault(int(r["minute"]), {})[r["namespace"]] = int(r["replicas"])
    return out


# --------------------------------------------------------------------- kubectl

def kubectl(args, context=None, stdin=None) -> str:
    cmd = ["kubectl"] + (["--context", context] if context else []) + list(args)
    res = subprocess.run(cmd, input=stdin, capture_output=True, text=True)
    if res.returncode != 0:
        raise RuntimeError(f"{' '.join(cmd)} failed: {res.stderr.strip()}")
    return res.stdout


def kubectl_json(args, context=None):
    return json.loads(kubectl(list(args) + ["-o", "json"], context=context))
