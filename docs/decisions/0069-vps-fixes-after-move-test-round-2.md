# 0069. VPS fixes after round 2 of the move test: no blank disk without the copy key, a dead disk let go, syncs that finish

Status: Accepted · 2026-12-31 · Builds on [0021](0021-vps-copies.md) (copies), [0022](0022-vps-write-log.md) (disks served through NBD), [0023](0023-vps-stays-put-newest-disk-wins.md) (older disks set aside), [0051](0051-vps-fence-keeper.md) (the fence and its keeper) and [0054](0054-vps-moves-after-the-move-test.md) · Code: `internal/agent/vps.go`, `internal/agent/vpsrecover.go`, `internal/agent/logship.go`, `internal/agent/syncclient.go`, `internal/agent/vpsfence.go`, `internal/vpsdisk/fs_linux.go`, `internal/cp/vpscopies.go`, `scripts/dev-up.sh`

## Problem

Round 2 of the VPS move test (2026-12-28) checked [0054](0054-vps-moves-after-the-move-test.md) on three lab machines. Planned moves were down 12 to 22 s (round 1: about 7 minutes), and 14 of round 1's 17 findings were fixed. It found three new problems that matter, and three small ones:

1. **A VPS whose copy key didn't open was made again blank (O-15).** The lab's control plane lost `SECRETS_KEY` when the PC restarted (it was kept in `/tmp`). It couldn't open a VPS's copy key, so it sent the VPS to its new machine with none. That machine took "no key" as "no copies", deleted the restore it had half done, and made a new disk from the image. The VPS ran, with its name and none of its files, and nothing said so. On a real server, a wrong `SECRETS_KEY` after a deploy would do this to every VPS that has to be made again from its copies.
2. **An old machine couldn't let go of a moved VPS's disk (O-16, 3 of 3).** When a machine's agent died while its VPS moved away, the agent that came back took the old disk over, then couldn't close it, and tried again every 10 s until someone freed it by hand. A running VPS's folder has two mounts: the agent's own, and the runtime's idmapped one on top. The runtime takes its own away when its container stops, but not when the container died stuck on a dead device. One `umount` took only the top mount; the agent's own kept the device held. The agent's sweep of other mount namespaces never looks at its own.
3. **While that lasted, the machine's healthy VPSs were paused, a minute at a time (O-19).** Each failed try changed the agent's report, and a changed report ends the held sync early. A sync ended early isn't an answer, so none finished, and after 60 s with no answer the agent and its keeper paused every VPS on the machine. The control plane, which did get the syncs, showed the machine online.
4. **Small ones.** A VPS that came back to a machine showed the error it had there 20 minutes before, until its first try (O-17). After a cut, a paused VPS waited one more held sync (10 s) before it resumed (O-18). When the agent and its keeper paused a VPS in the same second, the page showed the VPS failed with "already paused" (O-20).

## Options

For a VPS whose copies don't open:

1. **The machine refuses to make it, says why, and keeps what it has** (chosen). The control plane also says once, at start, how many VPSs have copies it can't open.
2. The control plane doesn't place such a VPS at all. But a machine that keeps its newest disk can run it without the key, and the rule that moves a failing VPS (0054) finds that machine. So it is still placed.
3. Keep making it blank, with a warning. That is still losing the VPS's files, just more politely.

For the stuck disk:

1. **Unmount every mount stacked at a disk's folder, and when a device can't be taken over, unmount the agent's own mount of it before letting it go** (chosen). Also try an unlisted disk at most 3 times, a minute apart.
2. Only stop trying after a few tries. The device would stay held until the computer restarts.

For syncs that never finish:

1. **Once the last answer is 20 s old, a held sync isn't ended early** (chosen). And once it is 30 s old, the agent asks the control plane to answer at once.
2. Count a sync that was ended early as an answer. The agent can't know the control plane got it, and this answer is what the fence trusts.

## Decision

### A VPS with copies is only made again from them (O-15)

- When the agent has to make a VPS's disk (a move, a restore that goes on, a new machine) and the VPS has copies (`copy_seq` > 0), but its spec brings no copy key, the agent doesn't make it. The VPS fails with "its copies are sealed with a key the platform can't open now (was its SECRETS_KEY changed?): it isn't made new over copy N of it…".
- That check comes before an older disk of the VPS on that machine is set aside, because set-aside disks are deleted after a day, or sooner when room is short, and in this case that disk may be all that is left. What a restore had fetched stays too. Once the key opens again, the VPS restores from its copies, from where the restore stopped.
- A machine that keeps the VPS's newest disk still continues from it, with no key (0023). The rule that moves a VPS failing for 10 minutes (0054) prefers that machine.
- At start the control plane logs, once: "VPS copies: N of the M VPSs with copies can't be made again from them (…): was it changed?", with up to five VPS ids. It says nothing when every key opens.
- A sandbox volume already refused to restore without its key. Its error now names the reason too.
- In the lab, `scripts/dev-up.sh` keeps the key in `/var/lib/cc-dev/secrets.key` (the real disk), not in `/tmp`, and moves an older one there.

### A dead disk is let go (O-16)

- `vpsdisk.Unmount` unmounts until nothing is mounted at the folder (at most 8 mounts).
- When the agent can't take a device over (the kernel gave up on it), it unmounts its own mount of that device at the VPS's folder, lazily, before it lets the device go: nothing can be written through a dead device any more.
- The disk of a VPS not listed for the machine is taken over at most 3 times, a minute apart. After that the agent logs once that it leaves it until the computer restarts. Listed again, it is tried as any listed VPS's.

### Syncs finish (O-19, O-18)

- A held sync is ended early for a new report only while the last answer is under 20 s old. After that the agent waits for the answer (at most the control plane's 10 s hold), and the next sync carries what changed.
- When the last answer is 30 s old or more, or there is none yet, the sync says it has version -1, which no state has. The control plane then answers at once rather than hold it because nothing changed. Control planes of every version do so: they hold a sync only when its version is the newest.
- Together: with the defaults, an agent that reaches the control plane gets an answer at least every 30 s or so, well inside the 60 s after which VPSs pause.

### Smaller ones

- **O-17:** a VPS listed for the machine again forgets the error it had there before it left.
- **O-20:** "already paused" (or "not paused", when resuming) from the runtime counts as done, for the agent and for its keeper.

## Why

- Losing the key loses the copies, but it mustn't lose the VPS's other disks as well. A VPS that waits with a clear reason can still be saved: by putting the right key back, or from a machine that keeps its newest disk. A blank one can't.
- The leftover mount was the only thing holding the device (freeing it by hand let the agent finish at once). Taking every mount off, and the agent's own mount off a dead device, frees it without a restart.
- The fence trusts only answers. Answers have to keep coming even while the report changes all the time.

## What it costs

- A VPS whose copies can't be opened stays down until the key is back, or until it is moved to a machine that keeps its newest disk. Before, it came up at once, empty.
- Lazily unmounting a dead device's mount hides it from the agent's view. A process still in that folder keeps its files open until it ends; nothing it writes can reach the disk anyway.
- A report that changes while the agent has had no answer for 20 s waits for the held sync: at most 10 s more on the page.
- Agents ask for an answer at once after any gap of 30 s, and at start: one more immediate answer each time.
- Not done here:
  - the write stalls of O-1 and O-2;
  - O-13 (small writes wait under the throttle), O-21 (the owner's machine gives only 10 minutes of warning) and O-22 (no progress while a restore applies the write log);
  - an alert, outside the log, when copy keys don't open;
  - the "stopped" shown for 2 to 3 s before "running" after a move (O-17's side note).
