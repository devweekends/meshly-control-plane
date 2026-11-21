# A VPS moved to nowhere and couldn't go back; a machine that joined again clashed with its own containers

2026-11-20 · Status: Fixed ([0023](../decisions/0023-vps-stays-put-newest-disk-wins.md))

## What happened

After the VPS copies and write log went live (2026-11-19), we tested them as a customer, with one provider machine: a Windows laptop running the agent in WSL.

1. **Joining again.** `ccloud join` with a new key reused the machine identity already on the laptop, so the laptop didn't appear in the new organization. With the old identity moved aside, the laptop joined again, several times, each time as a new machine. VPSs placed on it then failed: `the container name "fyp-vps-v-…" is already in use`. The containers of the earlier identities were still there, and the agent didn't see them, because it lists only containers labelled with its own machine id.
2. **The store deleted under the agent.** A clean-up run while the agent was running unmounted and deleted its VPS store (`vps-store.xfs`). The agent had opened the store once and never looked again, so it went on making disks in what was now a plain folder on ext4, which can't clone files: `clone disk.img: operation not supported`. A fresh join (new store) fixed it, and all three VPSs were restored from S3 (43 s, 43 s, and 1 min 42 s for 140 MB). That part worked as designed.
3. **Moved to nowhere.** With a VPS running and a file saved in it, the laptop was switched off (`wsl --shutdown`). Five minutes later the control plane "moved" the VPS: it took it off the laptop and made it wait for another machine with room. There was none. When the laptop came back, its agent stopped the VPS ("no longer listed for this machine: stopping it, keeping its disk") and the VPS stayed in **Waiting for a machine with room**, with the laptop online and idle. A machine keeping a leftover of a VPS was never chosen for it (the two containers would share a name), and the leftover was kept for 7 days.

No data was lost: the laptop kept the disk, and S3 had its copies. But for a customer the VPS was down for a week.

## Why

0021 treated "move" as "take it off its machine", and placement as a separate step. That is fine with spare machines and wrong without them: the move threw away the best disk (the VPS's own, which even holds what it hadn't sent) to wait for a machine that didn't exist. The rule that kept a VPS away from its leftover's machine was there for a name clash, not for safety, and nothing replaced it with the real question: which disk is the newest?

## Fix

[0023](../decisions/0023-vps-stays-put-newest-disk-wins.md):

- A VPS moves only when another machine has room, in one step; otherwise it stays on its machine and continues there when it is back.
- The hub records which placement saved last (`written_gen`). A machine that keeps that placement's disk may take the VPS back and continues from it; one that keeps an older disk sets it aside and restores. Copies and batches go only from the placement's own disk.
- The agent frees the name first (an older container, or one from an earlier identity on the same computer) and checks every 30 s that its store is still mounted.

Tests: `TestVPSStaysWhenNoOtherMachineHasRoom`, `TestVPSComesBackToTheNewestDisk`, `TestVPSNotBackToAnOlderAgent`, `TestVPSLeftoverKeptWhileNewest`, `TestVPSDiskVerdict`, `TestVPSManagerOlderDisks`, `TestVPSRemoveIsCareful`, and on real disks `TestOlderDiskContinuedOrSetAside`.

The VPS stuck on the live server comes back by itself once the laptop runs the new agent: its disk is the newest (`written_gen` is filled in from the VPS's generation), so the laptop is chosen and continues from it.

## Lesson

A move must be decided together with its destination. And a test with a single machine finds what tests with two never will.
