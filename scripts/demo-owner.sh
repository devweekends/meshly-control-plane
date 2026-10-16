#!/bin/bash
# Meshly: the laptop's owner suddenly uses a lot of memory. The owner guard evicts
# our newest instance, the control plane stops placing work there and moves the
# work; when the owner is done, work comes back.
set -euo pipefail
fyp rm worker >/dev/null 2>&1 || true
fyp run worker -image docker.io/library/alpine:3.20 -cpu 250 -mem 64 -- sh -c 'sleep 600'
sleep 8
echo ">>> before"; fyp machines; fyp ls | grep -E 'NAME|worker|hello'
AVAIL=$(awk '/MemAvailable/ {print int($2/1024)}' /proc/meminfo)
EAT=$((AVAIL - 300))   # leave about 300 MB: below the 512 MB reserve
echo; echo ">>> the owner opens something big: using $EAT MB of the $AVAIL MB available"
python3 -c "import time; b = bytearray($EAT * 1024 * 1024); [b.__setitem__(i, 1) for i in range(0, len(b), 4096)]; time.sleep(25)" &
HOG=$!
sleep 12
echo; echo ">>> while the owner is busy"; fyp machines; fyp ls | grep -E 'NAME|worker|hello'
fyp result worker | grep -E 'attempt|note' || true
wait $HOG || true
echo; echo ">>> owner done; waiting for work to come back"
sleep 15
fyp machines; fyp ls | grep -E 'NAME|worker|hello'
fyp rm worker >/dev/null
