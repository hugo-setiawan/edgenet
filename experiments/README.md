# Experiments

Benchmark harness for Section V of `access.tex`. Python 3.10+, standard library only. Run every command from this folder.

## Layout

| Path | What |
|---|---|
| `hierarchy/hierarchy.json` | Table I: q per namespace, pod profiles |
| `scenarios/S1–S3.csv` | Replicas per namespace per minute (`bench.scenarios`) |
| `bench/generate.py` | Workload generator: one Deployment per namespace → `demand.csv`, `run.json` |
| `bench/collect.py` | Collector: ResourceQuota samples → `quota.csv` |
| `bench/metrics.py` | QSR, QUR, UDR, R_t, checks, reclaim → `summary.json` |
| `bench/aggregate.py` | Mean ± sd over runs → `aggregate.json`, `results_table.tex` |
| `bench/synth.py` | Ideal static run, without a cluster |
| `tests/` | Unit tests with hand-computed values |

## Commands

```bash
python3 -m unittest discover -s tests -t .          # tests
python3 -m bench.scenarios                          # regenerate S1–S3 (60 min)
python3 -m bench.scenarios --out /tmp/short --minutes 10 --period 5   # short run

# one run (collector first, generator 1 min later, collector 2 min after)
RUN=results/static/S1/run01
python3 -m bench.collect --namespaces namespaces.json --out $RUN --interval 5 --duration 3780 &
sleep 60
python3 -m bench.generate --scenario scenarios/S1.csv --namespaces namespaces.json --config static --out $RUN
wait
python3 -m bench.metrics $RUN

python3 -m bench.aggregate results                  # all runs → table rows

# predicted static baseline, no cluster
python3 -m bench.synth --scenario scenarios/S1.csv --out results/predicted/static/S1/run01
python3 -m bench.metrics results/predicted/static/S1/run01
```

`namespaces.json` maps logical names to real namespaces. It will be written by the hierarchy setup (not built yet):

```json
{"a":  {"namespace": "tenant-a",    "quota": "core-quota"},
 "a1": {"namespace": "a1-197803d8", "quota": "sub-quota"}}
```

## File formats

Units: CPU in millicores, memory in MiB. Timestamps are Unix seconds. Namespaces use logical names (`a`, `a1`, …).

- `run.json`: scenario, config, start, end, minutes, minute_seconds, scales.
- `demand.csv`: `timestamp, namespace, desired_replicas, cpu_per_replica_m, mem_per_replica_mi`. One row per namespace per minute.
- `quota.csv`: `timestamp, namespace, hard_*, used_*, assigned_*, pending_pods`. `hard` = q̂, `used` = A, `assigned` = q (annotation `quota.edge-net.io/assigned`, or `hard` when it's missing). `pending_pods` = unschedulable pods.
- `summary.json`: metrics per resource, checks, reclaim times.

## Quota scaling

`--cpu-scale` and `--mem-scale` divide all quotas and pod requests. Replica counts stay the same, and so do the metrics, since they're ratios. The scaled values must be whole millicores and MiB:

| cpu-scale | CPU profile / mem profile | Total CPU |
|---|---|---|
| 1 | 500m / 250m | 24 |
| 2 | 250m / 125m | 12 |
| 5 | 100m / 50m | 4.8 |
| 10 | 50m / 25m | 2.4 |

4 is not allowed for CPU (250m / 4 = 62.5m). Memory: 2 or 4 (4 → 128Mi / 256Mi, 12 GiB total).

Pass the same scales to `generate` and `synth`. The hierarchy setup must also write scaled quotas.

## Reproducing the GCP benchmark

Everything below runs from a checkout of the tagged commit on a machine with
`gcloud` (logged in, project owner), podman or Docker (`CTR=docker`) and IAP SSH. Versions, image digests and the exact image tarballs of the 2026-12-08 runs: `gcp/README.md`. Costs about US$ 6–8.

Pinned testbed: GCE, Debian 13 (image family `debian-13`), kubeadm/kubelet
v1.37.3 from pkgs.k8s.io `v1.37`, Debian containerd 1.7.24 (runc), flannel v0.28.11,
cert-manager v1.21.3, metrics-server v0.9.1 (`--kubelet-insecure-tls`).
Per cluster: CP e2-standard-2 (on-demand, tainted) and one worker
e2-standard-4 (Spot, stop on preemption). One shared generator e2-standard-2.
Quotas scaled by cpu 10 / memory 4 with granularity 1m / 256Ki (see
*Quota scaling*); controller interval Δ = 5 s, client QPS 50 / burst 100.

```sh
export PROJECT=<project>               # bucket defaults to gs://$PROJECT-bench
cd experiments/gcp
./provision.sh gen                     # network, firewall, bucket, SA bench-gen, generator VM
./provision.sh cluster 1 us-west4-b    # repeat for every cluster (5 used: c1-c3 us-west4-b/b/c,
./provision.sh cluster 2 us-west4-b    #  c4/c5 northamerica-northeast2-a/b; 32 vCPU in all)
...
./setup.sh images                      # 10 images from a clean archive of HEAD -> ~/.gcp-bench/images
./setup.sh gen                         # code + rendered manifests + image tarball to gen, unit tests
./setup.sh cluster c1 c2 c3 c4 c5      # kubeconfig as context cN, images on both nodes, cert-manager,
                                       #  metrics-server, EdgeNet (re-running it is a no-op)
python3 plan.py                        # (already committed) queues/c1..c5.txt
./setup.sh queues c1 c2 c3 c4 c5       # one systemd unit per cluster on gen
gcloud storage rsync -r gs://$PROJECT-bench/results results/   # when queues end
python3 -m bench.aggregate results  # Table II
./teardown.sh
```

Each run directory holds `commit.txt`, the controller manifest, node lists at
start and end, the raw CSVs, `controller.log`, `summary.json` and
`validity.json`, so a run can be re-analysed without the cluster. `queue.sh`
repeats a run that fails validation (preempted worker, NotReady node, pending
pods, conservation violation) up to 3 times. Static and dynamic runs of one
(scenario, run) pair go to the same cluster, in alternating order.

## Notes

- A comes from ResourceQuota `used`. It goes up when a pod is **created** (admitted), not when it's running. So startup time doesn't show up in A, UDR or reclaim time. That matches the paper's definition of admitted.
- `pending_pods` > 0 means nodes are full, and `used` then counts pods that aren't running. A run with pending samples should be thrown out.
- UDR clips `D − A` at 0. A can briefly be above D after a scale-down, and `a_above_d` counts how often.
- Rounding in the scenarios is half-up (Python's `round()` rounds halves to even).
- Deployments use `terminationGracePeriodSeconds: 0`, so scale-down isn't delayed.

## Differences from IMPLEMENTATION_PLAN.md

- The generator and collector are in Python (stdlib + kubectl), not in a Go module. That's enough at a 5 s interval. Port them to Go if kubectl overhead turns out to matter.
- Collector not done yet: `quota_changes.csv`, `evictions.csv`, `overhead.csv` (B4.4).
- Not done yet: hierarchy setup/teardown, `run_one.sh` / `run_all.sh`, figures.

## Log

- **2026-11-26** Harness template. 24 unit tests pass. Smoke test on kind (tenant A only, S1 with 6 min × 20 s, interval 2 s): the measured static run matches `bench.synth` exactly (CPU QUR 63.0%, UDR 16.0%). Predicted static baseline for the full hierarchy:

  | | CPU QUR | CPU UDR | Mem QUR | Mem UDR | Recoverable (CPU / mem, % of demand) |
  |---|---|---|---|---|---|
  | S1 | 62.5 | 16.7 | 62.5 | 16.7 | 11.1 / 11.1 |
  | S2 | 39.6 | 17.4 | 39.6 | 19.1 | 10.1 / 8.3 |
  | S3 | 58.9 | 12.4 | 59.9 | 14.8 | 6.2 / 11.9 |

  "Recoverable" is ΣR_t / ΣD: the most that reallocation can lower UDR below static.
- **2026-12-01** (branch `quota-realloc-core`) M2–M4 code without cluster tests:
  - `pkg/quota/realloc`: algorithm A2. R1–R12 + property test (20 000 random instances) pass. Benchmark on this laptop: 7.6 µs / 57 µs / 0.66 ms / 9.6 ms per round for 10 / 100 / 1 000 / 10 000 namespaces (one resource).
  - `pkg/quota/overlay` + EdgeNet TRQ, subnamespace and sliceclaim controllers write/read `hard` only through the overlay. Old controller tests pass unchanged; new overlay tests pass.
  - `pkg/controller/core/v1alpha1/quotareallocation`, `cmd/quotareallocation`, image, `build/yamls/kubernetes/quota-reallocation.yaml`. Fake-client tests C1–C6, C8, C10, E1–E6, V1/V2/V4 pass.
  - Differs from the plan: eviction applies to namespaces that were borrowing **before** the round (a borrower whose new δ is 0 can still lose pods); no Kubernetes Events yet, only logs; the nudge is not verified (K13).
  - Not done: kind e2e (L3), hierarchy setup (B3) with the overlay annotations, image build/push.
- **2026-12-02** Trace-driven scenario S1T from the Alibaba cluster-trace-v2018 (`bench/trace.py`, `traces/tools/`). `container_usage` (29 GB) is streamed through `traces/tools/aggusage`; only `traces/alibaba-v2018/usage_by_app_300s.csv` (≈520 MB, gitignored) is kept. Run 1 and 2 of the aggregator were wrong (the file interleaves containers); run 3 checks out (containers per app per bucket ≤ count in `container_meta`). Window: trace day [172800, 259200) s, compressed to 60 min. Predicted static baseline (`bench.synth`): CPU QUR 67.1 %, UDR 10.4 %, recoverable 7.0 % of demand (S1: 62.5 / 16.7 / 11.1). Less is recoverable than in S1 because several apps peak at the same time of day.
- **2026-12-08** GCP smoke cluster c1 (us-west4-b, Debian 13, k8s v1.37.3, containerd 1.7.24, flannel). Static baseline state: `multi-tenancy.yaml` applied, `quota-reallocation.yaml` not applied.
  - node.sh fixes: kubeadm token was too short (secret part filtered from 64 random bytes, ~9 chars); Debian containerd looks for CNI plugins in `/usr/lib/cni`, moved to `/opt/cni/bin`.
  - Images: the 9 multi-tenancy images plus quotareallocation built from one commit as `docker.io/edgenetio/<name>:bench`, imported with `ctr -n k8s.io images import` on both nodes; `gcp/manifests.sh` renders the manifests with these tags and `IfNotPresent`. Image build needed `.dockerignore` (go.work wants go ≥ 1.21.5) and go.sum entries for the versions go.work already selected.
  - Add-ons: cert-manager v1.21.3, metrics-server v0.9.1 (`--kubelet-insecure-tls`). EdgeNet controllers and the webhook run on the CP (nodeSelector), workloads on the worker.
  - `bench.hierarchy setup --cpu-scale 10 --mem-scale 4` worked unchanged; `check` prints ok. Totals 2400m CPU / 12 GiB, worker allocatable 4 CPU / 15.5 GiB.
  - Differs from the brief: gen cannot SSH to the nodes as root (the Debian GCE image sets `PermitRootLogin no`, left as is); files go through the laptop or a short-lived HTTP server on gen's VPC address. Text evidence in `evidence/2026-12-08/`.
- **2026-12-08** Matrix started on c1–c5 (13:13 UTC, queues `queues/c1–c5.txt`, 60 s minutes, BUCKET set). c2–c5 set up the same way as c1. The setup steps are now scripted in `gcp/setup.sh` (images, gen, cluster, queues); see `gcp/README.md` for the steps, pinned versions and the image digests that ran (`gcp/images-2026-12-08.txt`, tarballs in `gs://edgenet-ta-bench/images/`). flannel pinned to v0.28.11 (what `releases/latest` gave c1–c5).
