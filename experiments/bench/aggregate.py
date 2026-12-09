"""Aggregate summary.json files across runs into tab:results of access.tex.

Expects results/<config>/<scenario>/<run_id>/summary.json (run bench.metrics first).
Writes <results>/aggregate.json and <results>/results_table.tex (rows only,
paste between \\hline lines of tab:results). Values are mean +- sample std. dev.

  python3 -m bench.aggregate results
"""

import argparse
import glob
import os
import statistics
from collections import defaultdict

from .common import read_json, write_json

METRICS = ["qur_pct", "udr_pct", "recovered_pct"]
RES_LABEL = {"cpu": "CPU", "memory": "Memory"}


def mean_sd(vals):
    vals = [v for v in vals if v is not None]
    if not vals:
        return None, None, 0
    return statistics.fmean(vals), (statistics.stdev(vals) if len(vals) > 1 else 0.0), len(vals)


def aggregate(results_dir) -> dict:
    groups = defaultdict(list)  # (scenario, config) -> summaries
    for path in glob.glob(os.path.join(results_dir, "*", "*", "*", "summary.json")):
        s = read_json(path)
        groups[(s["run"]["scenario"], s["run"]["config"])].append(s)
    out = {}
    for (scenario, config), runs in sorted(groups.items()):
        entry = {"runs": len(runs), "invalid_static_runs": sum(not r["checks"]["static_valid"] for r in runs),
                 "runs_with_pending": sum(r["checks"].get("pending_samples", 0) > 0 for r in runs)}
        for res in RES_LABEL:
            for m in METRICS:
                mu, sd, n = mean_sd([r["resources"][res][m] for r in runs])
                entry[f"{res}_{m}"] = {"mean": mu, "sd": sd, "n": n}
        out.setdefault(scenario, {})[config] = entry
    return out


def _cell(e, key):
    if not e or e[key]["mean"] is None:
        return "--"
    return f"{e[key]['mean']:.1f} $\\pm$ {e[key]['sd']:.1f}"


def latex_rows(agg) -> str:
    lines = []
    for scenario in sorted(agg):
        st = agg[scenario].get("static")
        others = [c for c in sorted(agg[scenario]) if c != "static"]
        cols = [(None, st)] + [(c, agg[scenario].get(c)) for c in others]
        for i, res in enumerate(RES_LABEL):
            first = f"\\multirow{{2}}{{*}}{{{scenario}}}" if i == 0 else ""
            cells = []
            for _, e in cols:
                cells.append(_cell(e, f"{res}_qur_pct"))
                cells.append(_cell(e, f"{res}_udr_pct"))
            lines.append(f"{first} & {RES_LABEL[res]} & " + " & ".join(cells) + " \\\\")
    return "\n".join(lines) + "\n"


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("results_dir")
    args = ap.parse_args(argv)
    agg = aggregate(args.results_dir)
    write_json(os.path.join(args.results_dir, "aggregate.json"), agg)
    with open(os.path.join(args.results_dir, "results_table.tex"), "w") as f:
        f.write(latex_rows(agg))
    for scenario, configs in agg.items():
        for config, e in configs.items():
            print(f"{scenario} {config:7} runs={e['runs']}  "
                  f"CPU QUR {_cell(e, 'cpu_qur_pct')}  UDR {_cell(e, 'cpu_udr_pct')}  |  "
                  f"Mem QUR {_cell(e, 'memory_qur_pct')}  UDR {_cell(e, 'memory_udr_pct')}".replace(" $\\pm$ ", "±"))


if __name__ == "__main__":
    main()
