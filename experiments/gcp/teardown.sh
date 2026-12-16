#!/usr/bin/env bash
# Delete every VM labelled bench=edgenet, then the network.
#   PROJECT=p ./teardown.sh
set -euo pipefail
: "${PROJECT:?}"
NET=${NET:-edgenet-bench}
g() { gcloud --project "$PROJECT" --quiet "$@"; }
g compute instances list --filter labels.bench=edgenet --format 'value(name,zone.basename())' |
while read -r n z; do g compute instances delete "$n" --zone "$z" & done; wait
for r in $(g compute firewall-rules list --filter "network~/$NET\$" --format 'value(name)'); do
  g compute firewall-rules delete "$r"
done
g compute networks delete "$NET" || true
g compute instances list --filter labels.bench=edgenet
