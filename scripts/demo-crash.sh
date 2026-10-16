#!/bin/bash
# Meshly: a laptop dies in the middle of a job; the job is re-run on another laptop.
set -euo pipefail
DIR=$(dirname "$0")
fyp rm long >/dev/null 2>&1 || true
fyp run long -image docker.io/library/alpine:3.20 -cpu 250 -mem 64 -- \
  sh -c 'for i in $(seq 1 30); do echo "working $i"; sleep 1; done; echo "long job finished"'
sleep 6
fyp result long
VICTIM=$(fyp ls | awk '$1=="long" {print $6}' | tr -d ':')
echo
echo ">>> crashing $VICTIM while the job runs"
bash "$DIR/crash.sh" "$VICTIM"
for t in 10 25 45; do
  sleep $((t - ${prev:-0})); prev=$t
  echo; echo ">>> ${t}s after the crash"; fyp machines | awk '{print $2, $3}' | column -t; fyp ls | grep -E 'NAME|long'
done
echo; echo ">>> waiting for attempt 2 to finish"
for _ in $(seq 40); do fyp result long | head -1 | grep -q done && break; sleep 2; done
fyp result long | grep -vE '^      working'
echo; echo ">>> bringing $VICTIM back"
bash "$DIR/revive.sh" "$VICTIM"
sleep 6
fyp machines | awk '{print $2, $3}' | column -t
