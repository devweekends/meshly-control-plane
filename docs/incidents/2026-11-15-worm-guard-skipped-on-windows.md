# The worm guard passed on Windows without its checks

2026-11-15 · Status: Fixed

## What happened

Run from Git Bash on Windows, `bash scripts/ci-guard.sh` printed "no signs of the worm" twice. A third run on the same checkout printed "Python was not found" twice and failed.

## How we found it

The guard's checks 2 and 3 (the npm scripts, and the lock file's sources, integrity hashes and install scripts) are Python run as `python3`. On that computer `python3` is the Microsoft Store's stand-in, which runs nothing. The first two runs passed because the stand-in had exited without complaint; the third time it complained and returned an error. Run in WSL, with a real Python, the guard passed with every check.

## Cause

The guard trusted `python3` to exist. When it didn't run, the checks it carries did nothing, and how the guard ended depended on the stand-in's exit code.

## Fix

The guard first asks `python3` to print `ok`, and stops (exit 2) with "run this in WSL or Linux" if it can't. The README says where to run it. CI was never affected: its runner has Python.

## What we learned

A security check has to fail when it can't run, not pass. Two of the "no signs" results that day were from a guard that had checked less than it said.
