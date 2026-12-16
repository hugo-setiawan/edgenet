# GCP benchmark runs: how to reproduce

All commands run from this folder on the operator machine (gcloud logged in, podman or docker).

Steps: see "Reproducing the GCP benchmark" in `../README.md`. Notes on `setup.sh`:

- Every step is idempotent. Re-running `cluster` on a running cluster changes nothing (checked with `kubectl diff`).
- `gen` refuses to run while a queue is active (it replaces the scripts the queue is executing).
- Nodes are not reachable from gen as root (Debian GCE image: `PermitRootLogin no`), so node steps go through `gcloud compute ssh` from the operator machine; image tarballs travel gen → node over the VPC.
- Smoke test: `MINUTE_SECONDS=10 QUEUE=/root/bench/queues/smoke.txt ./setup.sh queues c1`.

## Pinned versions

| Component | Version | Where |
|---|---|---|
| OS image | `debian-13-trixie` (GCE family; c1: `debian-13-trixie-v20261202`) | `provision.sh` |
| Kubernetes (kubeadm, kubelet) | v1.37.3 (`pkgs.k8s.io` stable v1.37) | `node.sh` |
| containerd | 1.7.24 (Debian package) | `node.sh` |
| flannel | v0.28.11 | `node.sh` |
| cert-manager | v1.21.3 | `setup.sh` |
| metrics-server | v0.9.1, `--kubelet-insecure-tls` | `setup.sh` |
| Go build image | `golang:1.21.3-alpine`, runtime `alpine:3.18.4` | `build/images/*/Dockerfile` |
| kubectl on gen | Google Cloud SDK package (v1.36.6) | Debian GCE image |
| Controller flags | interval 5s, granularity 1m / 256Ki, API QPS 50 / burst 100 | `manifests.sh` |
| Scale | cpu-scale 10, mem-scale 4 | `run_one.sh` |

Not pinned by tag: the GCE image within the Debian 13 family and Debian package updates. Each run's `nodes-start.txt` records kernel, OS and container runtime.

## What ran on 2026-12-08 (matrix on c1–c5)

- Experiments code: commit in each run's `commit.txt` (4469f5a7 for the matrix).
- Images: the 9 multi-tenancy images were built from 860120ea, quotareallocation from cb3dc58f. Later commits do not touch Go code, so `setup.sh images` at HEAD builds the same source. Builds are not bit-identical (timestamps), so the digests that actually ran are listed in `images-2026-12-08.txt` (identical on all 10 nodes). The exact tarballs are kept in `gs://edgenet-ta-bench/images/`; to rerun with them, put them in `bench-gen:/root/bench/images/` and use `NODE_IMAGES="edgenet-bench-860120ea.tar.gz quotareallocation-cb3dc58f.tar.gz" ./setup.sh cluster …`.
- Before `setup.sh` existed, steps 3–6 were done by hand with the same commands (see `../README.md`, 2026-12-08 notes).
