"""Create or delete the Table I hierarchy through EdgeNet, and write namespaces.json.

  python3 -m bench.hierarchy setup --out namespaces.json [--cpu-scale 10 --mem-scale 4]
  python3 -m bench.hierarchy teardown
  python3 -m bench.hierarchy check --namespaces namespaces.json [--cpu-scale ...]

Each root namespace of hierarchy.json becomes a Tenant (name tenant-<x>) with a
TenantResourceQuota whose initial claim is the quota of its whole subtree. Every
other namespace becomes a workspace SubNamespace in its parent, with a resource
allocation equal to its own subtree. EdgeNet deducts a child's allocation from
its parent, so each ResourceQuota ends at q(v) of hierarchy.json.
"""

import argparse
import json
import sys
import time

from .common import kubectl, kubectl_json, load_hierarchy, write_json

API = "core.edgenet.io/v1alpha1"
LABEL = "bench.edge-net.io/hierarchy"


def subtree_totals(namespaces) -> dict[str, tuple[int, int]]:
    """(cpu_m, mem_mi) of every namespace plus all of its descendants."""
    children = {}
    for ns in namespaces:
        children.setdefault(ns.parent, []).append(ns)

    def total(ns):
        c, m = ns.q_cpu_m, ns.q_mem_mi
        for ch in children.get(ns.name, []):
            cc, mm = total(ch)
            c, m = c + cc, m + mm
        return c, m

    return {ns.name: total(ns) for ns in namespaces}


def tenant_name(ns) -> str:
    return f"tenant-{ns.name}"


def resources(cpu_m: int, mem_mi: int) -> dict:
    return {"cpu": f"{cpu_m}m", "memory": f"{mem_mi}Mi"}


def tenant_manifests(ns, totals) -> list[dict]:
    name = tenant_name(ns)
    contact = {"firstname": "Bench", "lastname": ns.tenant, "email": f"{name}@bench.invalid", "phone": "+00000000000"}
    tenant = {
        "apiVersion": API, "kind": "Tenant",
        "metadata": {"name": name, "labels": {LABEL: "true"}},
        "spec": {"fullname": f"Benchmark tenant {ns.tenant}", "shortname": name, "url": "https://bench.invalid",
                 "address": {"street": "-", "zip": "0", "city": "-", "region": "-", "country": "-"},
                 "contact": contact, "clusternetworkpolicy": False, "enabled": True,
                 "description": "dynamic quota benchmark"},
    }
    trq = {
        "apiVersion": API, "kind": "TenantResourceQuota",
        "metadata": {"name": name, "labels": {LABEL: "true"}},
        "spec": {"claim": {"initial": {"resourcelist": resources(*totals[ns.name])}}},
    }
    return [tenant, trq]


def subnamespace_manifest(ns, parent_namespace: str, totals) -> dict:
    return {
        "apiVersion": API, "kind": "SubNamespace",
        "metadata": {"name": ns.name, "namespace": parent_namespace, "labels": {LABEL: "true"}},
        "spec": {"workspace": {"resourceallocation": resources(*totals[ns.name]),
                               "inheritance": {"rbac": True, "networkpolicy": False, "limitrange": False,
                                               "configmap": False, "secret": False, "serviceaccount": False},
                               "scope": "local", "sync": False}},
    }


def order(namespaces):
    """Parents before children."""
    done, out, pending = set(), [], list(namespaces)
    while pending:
        ready = [ns for ns in pending if ns.parent is None or ns.parent in done]
        if not ready:
            raise ValueError("hierarchy has a cycle or a missing parent")
        for ns in ready:
            out.append(ns)
            done.add(ns.name)
            pending.remove(ns)
    return out


def _wait(what, fn, timeout):
    deadline = time.time() + timeout
    while True:
        try:
            v = fn()
            if v:
                return v
        except RuntimeError:
            pass
        if time.time() > deadline:
            raise TimeoutError(f"timed out waiting for {what}")
        time.sleep(2)


def _quota(namespace, name, context):
    return kubectl_json(["get", "resourcequota", name, "-n", namespace], context)


def setup(args):
    namespaces, _ = load_hierarchy(args.hierarchy, args.cpu_scale, args.mem_scale)
    totals = subtree_totals(namespaces)
    mapping = {}
    for ns in order(namespaces):
        if ns.parent is None:
            for m in tenant_manifests(ns, totals):
                kubectl(["apply", "-f", "-"], args.context, stdin=json.dumps(m))
            real = tenant_name(ns)
            _wait(f"core-quota in {real}", lambda: _quota(real, "core-quota", args.context), args.timeout)
            mapping[ns.name] = {"namespace": real, "quota": "core-quota"}
        else:
            parent = mapping[ns.parent]["namespace"]
            kubectl(["apply", "-f", "-"], args.context, stdin=json.dumps(subnamespace_manifest(ns, parent, totals)))
            child = _wait(f"subnamespace {ns.name}", lambda: kubectl_json(
                ["get", "subnamespace", ns.name, "-n", parent], args.context).get("status", {}).get("child"), args.timeout)
            _wait(f"sub-quota in {child}", lambda: _quota(child, "sub-quota", args.context), args.timeout)
            mapping[ns.name] = {"namespace": child, "quota": "sub-quota"}
        print(f"{ns.name} -> {mapping[ns.name]['namespace']}", file=sys.stderr)
    write_json(args.out, mapping)
    # parent quotas shrink as children are carved out; give the controllers time to settle
    _wait("quotas to match hierarchy.json", lambda: not check_quotas(namespaces, mapping, args.context), args.timeout)


def check_quotas(namespaces, mapping, context) -> list[str]:
    """Mismatches between each ResourceQuota's hard limit and q(v)."""
    from .common import cpu_m, mem_mi
    bad = []
    for ns in namespaces:
        m = mapping.get(ns.name)
        if not m:
            bad.append(f"{ns.name}: not in namespaces.json")
            continue
        hard = _quota(m["namespace"], m["quota"], context).get("spec", {}).get("hard", {})
        c, mem = cpu_m(hard.get("cpu", "0")), mem_mi(hard.get("memory", "0"))
        if c != ns.q_cpu_m or mem != ns.q_mem_mi:
            bad.append(f"{ns.name}: hard {c}m/{mem}Mi, want {ns.q_cpu_m}m/{ns.q_mem_mi}Mi")
    return bad


def teardown(args):
    for kind in ("subnamespaces", "tenantresourcequotas", "tenants"):
        kubectl(["delete", kind, "-A", "-l", f"{LABEL}=true", "--wait=false", "--ignore-not-found"], args.context)
    _wait("tenant namespaces to go", lambda: not [
        n for n in kubectl_json(["get", "namespaces"], args.context)["items"]
        if n["metadata"].get("labels", {}).get("edge-net.io/tenant", "").startswith("tenant-")], args.timeout)


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("action", choices=["setup", "teardown", "check"])
    ap.add_argument("--hierarchy", default="hierarchy/hierarchy.json")
    ap.add_argument("--out", default="namespaces.json")
    ap.add_argument("--namespaces", default="namespaces.json")
    ap.add_argument("--cpu-scale", type=int, default=1)
    ap.add_argument("--mem-scale", type=int, default=1)
    ap.add_argument("--timeout", type=float, default=300)
    ap.add_argument("--context")
    args = ap.parse_args(argv)
    if args.action == "setup":
        setup(args)
    elif args.action == "teardown":
        teardown(args)
    else:
        namespaces, _ = load_hierarchy(args.hierarchy, args.cpu_scale, args.mem_scale)
        with open(args.namespaces) as f:
            bad = check_quotas(namespaces, json.load(f), args.context)
        print("\n".join(bad) or "ok")
        sys.exit(1 if bad else 0)


if __name__ == "__main__":
    main()
