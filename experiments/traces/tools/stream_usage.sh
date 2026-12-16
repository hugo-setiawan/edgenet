#!/usr/bin/env bash
# Streams container_usage.tar.gz (about 29 GB) through aggusage without
# storing it. If the connection drops, curl resumes from the last byte
# received (the server supports HTTP ranges), feeding the same pipe.
set -uo pipefail
URL=http://aliopentrace.oss-cn-beijing.aliyuncs.com/v2018Traces/container_usage.tar.gz
LEN=29208338602
HERE=$(cd "$(dirname "$0")" && pwd)
OUT=$HERE/../alibaba-v2018
LOG=$OUT/stream.log
fetch() {
  local off=0 tries=0 got
  while [ "$off" -lt "$LEN" ]; do
    curl -sS -r "$off-$((LEN - 1))" --connect-timeout 30 --speed-limit 1000 --speed-time 120 \
         -w '%{stderr}\nGOT=%{size_download}\n' "$URL" 2>"$OUT/.curl.err"
    got=$(grep -oE '^GOT=[0-9]+' "$OUT/.curl.err" | tail -1 | cut -d= -f2)
    grep -v '^GOT=' "$OUT/.curl.err" | grep . >> "$LOG"
    off=$((off + ${got:-0}))
    echo "$(date -Is) offset=$off/$LEN" >> "$LOG"
    if [ "$off" -lt "$LEN" ]; then
      tries=$((tries + 1)); [ "$tries" -gt 200 ] && { echo "giving up" >> "$LOG"; exit 1; }
      sleep 10
    fi
  done
}
fetch | tar -xzO | "$HERE/aggusage/aggusage" "$OUT/container_meta.csv" 300 > "$OUT/usage_by_app_300s.csv" 2>>"$LOG"
echo "$(date -Is) done, exit ${PIPESTATUS[*]}" >> "$LOG"
