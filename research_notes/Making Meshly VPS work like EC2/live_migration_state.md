# Keeping a Meshly VPS's programs running through a move: checkpoint/restore and live migration (state as of November 2026)

*Evidence labels:*
- **[verified locally]**: run on this PC on 2026-11-27 (Windows 11 Pro 26200, Intel i5-1240P, WSL2 kernel 6.18.33.2-microsoft-standard-WSL2, Ubuntu 26.04.1, Podman 5.7.0, crun 1.21, CRIU 4.2-1ubuntu2). Only containers with unique names, made by the test itself, were used, and all were removed afterwards.
- **(via search summary)**: the claim comes from a search engine's summary of the page, not from a full fetch.
- **(earlier notes)**: reused from earlier Meshly research notes, which cite the primary URL given.

## Q1. Can Podman + CRIU move Meshly's VPS container (rootful, `--userns=auto`, idmapped `--rootfs` on NBD ext4, `--init`) to another host with its programs still running?

### Takeaway
Podman has the building blocks: `checkpoint --export`, `restore --import`, and incremental `--pre-checkpoint`/`--with-previous`. Meshly's VPS as built today still cannot be moved this way. On this PC, with the agent's own flags, four separate problems blocked it:
1. CRIU's default network lock needs `iptables-restore`, which this nftables-only host lacks.
2. With a user namespace, the dump fails on the `/dev` bind mounts.
3. `restore --import` refuses containers made with `--rootfs`.
4. An in-place restore of the `--rootfs` container fails inside CRIU's mount engine.

A plain image-based container on the same host checkpointed and restored fine, so CRIU itself works there. The problem is the VPS's shape. systemd as PID 1, or Docker inside, would make success less likely still.

### Cited Findings
**What Podman offers (current docs)**
- `--export`: the archive "can be used to import the container on another system for live migration". It "also includes all changes to the container's root file-system" unless `--ignore-rootfs` is given. `--compress` takes zstd (the default), none or gzip. `--create-image` writes the checkpoint as an OCI image; its annotations record the Podman, runtime, CRIU, architecture, kernel, cgroup and distro versions. — [Podman checkpoint](https://docs.podman.io/en/latest/markdown/podman-container-checkpoint.1.html)
- Pre-copy: `--pre-checkpoint` "dumps only the container's memory and leaves it running". It relies on the kernel soft-dirty bit, which "is not available on all systems". `--with-previous` builds on that pre-dump (needs runc ≥ 1.0-rc3). Restore uses `--import-previous`. — [Podman checkpoint](https://docs.podman.io/en/latest/markdown/podman-container-checkpoint.1.html); [Podman restore](https://docs.podman.io/en/latest/markdown/podman-container-restore.1.html)
- `--leave-running`: Podman freezes the cgroup before dumping memory and thaws it after capturing the root filesystem and named volumes, "so the memory image and filesystem reflect the same point in time". — [Podman checkpoint](https://docs.podman.io/en/latest/markdown/podman-container-checkpoint.1.html)
- `--tcp-established` is required at restore if the checkpoint holds established TCP connections, and "cannot be combined with --name". `--tcp-close` closes them instead. — [Podman restore](https://docs.podman.io/en/latest/markdown/podman-container-restore.1.html)
- `--file-locks` is needed if apps hold file locks; without it, checkpointing them "is expected to fail". — [Podman checkpoint](https://docs.podman.io/en/latest/markdown/podman-container-checkpoint.1.html). By default, "CRIU doesn't dump tasks with held locks". — [CRIU: What cannot be checkpointed](https://criu.org/What_cannot_be_checkpointed)
- "If the container is using systemd as entrypoint checkpointing the container might not be possible." — [Podman checkpoint](https://docs.podman.io/en/latest/markdown/podman-container-checkpoint.1.html)
- Restoring "is a security sensitive operation and should only be done on checkpoints that are fully trusted". Podman aborts the restore if the OCI runtime differs from the one used for the checkpoint. `--pod` needs CRIU ≥ 3.16. `--ignore-static-ip`/`--ignore-static-mac` avoid address clashes. — [Podman restore](https://docs.podman.io/en/latest/markdown/podman-container-restore.1.html)
- Post-copy: neither Podman command lists a lazy-pages option. CRIU itself has `dump --lazy-pages`, a `lazy-pages` daemon ("user-level demand paging for the restored processes") and a `page-server` mode that sends pages over the network. — [Podman checkpoint](https://docs.podman.io/en/latest/markdown/podman-container-checkpoint.1.html)/[restore](https://docs.podman.io/en/latest/markdown/podman-container-restore.1.html) option lists; [criu(8), version 4.3.1](https://man.archlinux.org/man/extra/criu/criu.8.en)

**What CRIU needs and refuses**
- CRIU options that matter for cross-host moves — [criu(8)](https://man.archlinux.org/man/extra/criu/criu.8.en):
  - `--network-lock`: `iptables` is the default ("Use iptables rules to drop the packets"); the alternatives are `nftables` and `skip`.
  - `--cpu-cap`: the dump default is "fpu and ins"; the restore default is `fpu`.
  - `--file-validation`: `buildid` (the ELF build-ID) is the default; `filesize` also exists.
  - `--external mnt[...]` handles external bind mounts, and `--external unix[id]` handles socketpairs.
  - `--ghost-limit`: deleted-but-open files up to 1 MB are carried by default.
- Things CRIU cannot dump — [CRIU: What cannot be checkpointed](https://criu.org/What_cannot_be_checkpointed) (page last edited 25 Feb 2022, so it may be out of date):
  - real character or block devices (only virtual ones such as null, zero and tun)
  - files open on unmounted filesystems
  - tasks under gdb or strace
  - sockets other than TCP, UDP, UNIX, packet and netlink
  - O_DIRECT pipes and files passed over unix sockets
  - X11 clients
- Kernel options needed: CHECKPOINT_RESTORE, the namespace options, FHANDLE, EVENTFD, EPOLL, the `*_DIAG` sock-diag options, NETFILTER_XT_MARK and TUN. MEM_SOFT_DIRTY is needed for incremental dumps and USERFAULTFD for lazy migration. — [CRIU: Linux kernel](https://criu.org/Linux_kernel)
- Podman maintainers say external mounts must be listed in config.json for CRIU to checkpoint them. A mount that is not listed there breaks checkpoint and restore. — [containers/podman#21008](https://github.com/containers/podman/issues/21008) (via search summary)
- Incus users hit the same iptables failure. IncusOS is nftables-only, so "iptables-restore isn't shipped, CRIU's network-locking helper can't run, the live dump errors out". — [Linux Containers forum](https://discuss.linuxcontainers.org/t/is-it-possible-to-live-migrate-in-lvmcluster/26345/4) (via search summary)
- systemd:
  - A 2015 Canonical post says systemd re-mounts the rootfs as MS_SHARED, which confuses CRIU (old). — [Live Migration in LXD](https://ubuntu.com/blog/live-migration-in-lxd) (via search summary)
  - An Ubuntu 20.04 container running systemd failed with "Can't dump nested uts namespace". A participant noted that production CRIU users run "very simple containers (as in, notably, no systemd)". — [Linux Containers forum](https://discuss.linuxcontainers.org/t/stateful-snapshot-not-working-cant-dump-nested-uts-namespace-cant-make-utsns-id/8564) (via search summary)

#### Local test on this PC, 2026-11-27 [verified locally]
**Setup**
- Software: rootful Podman 5.7.0, crun 1.21, CRIU 4.2-1ubuntu2 (Ubuntu 26.04 universe), WSL2 kernel 6.18.33.2.
- Disk: a 512 MiB ext4 image on a loop device stood in for the NBD disk, with the alpine 3.20 files copied in.
- Container flags were copied from `internal/agent/vps.go` lines 577–604: `--memory 512m --memory-swap 512m --pids-limit 4096 --security-opt no-new-privileges --init --rootfs <mnt>[:idmap]`, plus the user namespace.
- Workload: a shell holding about 60 MB of hex text (it compresses about 2:1) and writing a counter to the disk every second.

| Case | Dump | Restore |
|---|---|---|
| Any container, default CRIU settings | **Fails**: `execvp("iptables-restore") failed` → `net: Locking network failed: iptables-restore returned -1`. This Ubuntu 26.04 has nftables only. This CRIU build fails `criu check --feature network-lock-nftables`. Neither the `org.criu.config` annotation nor `CRIU_CONFIG_FILE` (pointing to a `network-lock skip` file) changed what crun's CRIU did. | – |
| The cases below ran with a test-only no-op `iptables-restore` on PATH, which has the same effect as `network-lock skip` | | |
| A: user namespace (`--uidmap/--gidmap 0:200000:65536`, the kernel path `--userns=auto` uses) + `--rootfs ext4:idmap`, with or without `--init` | **Fails**: `mnt: ./dev/urandom doesn't have a proper root mount` | – |
| A2: user namespace on a plain alpine image container (no `--rootfs`) | **Fails**: same `/dev/urandom` error | – |
| B: no user namespace, `--rootfs ext4`, `--init` (Meshly's fallback shape) | **OK**: 14,698–14,699 pages (57.4 MiB) written. CRIU frozen time 0.29–0.42 s, memdump 0.11–0.16 s, memwrite 0.10–0.15 s. Image dir 58,956 KiB. zstd export 30,800,106 bytes. Podman total 0.48 s in place, 3.2 s with export to a Windows-mounted folder. | `restore --import` **fails**: `parsing reference "": repository name must have at least one component`. A `--rootfs` container has no image name, and import rebuilds the container from one. In-place `restore` **fails**: `mnt-v2: Can't remount /tmp/.criu.mntns.*/mnt-… with MS_PRIVATE: Invalid argument`. |
| Control: plain alpine image container, no user namespace | **OK**: 38,050-byte archive | **OK**: `podman rm`, then `--import`. The counter kept going (8 → 14), so the process kept its memory. |
| Memory-only pre-dump (`-P -e`) on A and on B | **OK**: 30.7–30.9 MB zstd, 2.8–4.8 s wall clock, container kept running | The final `--with-previous` dump then hit the same blockers |

- `--userns=auto` itself would not start a container here (`no subuid ranges found for user "containers"`). Meshly's agent already falls back to no user namespace in that case (`vps.go` lines 612–615), so the hosts where the dump works are the ones running without user-namespace isolation.

### Inferences
- To make Meshly's container movable with CRIU, Meshly would have to:
  1. Install iptables (iptables-nft) on every host, or ship `/etc/criu/*.conf` with `network-lock skip` (or nftables, with a CRIU build that supports it).
  2. Get the runtime's `/dev` device bind mounts into config.json or CRIU's external mounts, for user-namespace containers.
  3. Write its own restore path for `--rootfs` containers, because `podman restore --import` needs an image. For example, rebuild the bundle on the target and call `crun restore`.
  4. Fix or avoid the mount-v2 restore error. CRIU's `--mntns-compat-mode` might help, but it is untested.
  5. Pin identical CRIU, crun and catatonit (`podman-init`) versions on every host. The init binary is bind-mounted from the host and checked by build-ID, and restore requires the same runtime.
  6. Enforce a CPU feature floor.
  7. End SSH/exec sessions before the dump.

  This is weeks of fragile work on rarely used Podman paths.
- NBD-backed ext4 is not the blocker. CRIU never sees `/dev/nbdX`, because the host mounts it. The target must still have the same disk, at the same instant, mounted at the same path before restore. The dump worked in case B. The restore failure was in the mount engine, and its cause was not isolated: WSL's root mount is `private`, the root is an ext4/loop bind, and crun builds its own mount list.
- systemd as PID 1 is the planned fix for "log in and start everything again", and it makes CRIU less likely to work. Units with `PrivateTmp=`, `ProtectHostname=`, `PrivateNetwork=` and similar create nested mount, UTS and network namespaces, which is the "nested uts namespace" failure above. journald, logind and dbus also add many sockets, inotify watches and timerfds.
- Docker inside the VPS adds nested namespaces, overlayfs mounts, veths and bridges, and netfilter rules. No source was found showing that CRIU can dump this, so treat it as unsupported.
- TCP connections cannot survive a Meshly move in any case. Users reach the VPS through the agent on the old host (SSH proxy, tunnels), and `--tcp-established` needs the same address and route on the target. So a CRIU move keeps processes and RAM, but every client must reconnect. DigitalOcean resets connections during VM live migration for a similar reason.
- Mixed CPUs: hosts mix laptop chips (this i5-1240P has no AVX-512) and servers. A process that picked AVX-512 code paths at start-up would crash with an illegal instruction after a restore on a CPU without AVX-512. CRIU's default restore check is only `fpu`, so Meshly would need `--cpu-cap=all` or its own per-pool CPU baseline.

### Gaps
- `--userns=auto` was not tested directly, because this host has no subuid range. The explicit `--uidmap` case uses the same kernel path, but auto mode could differ.
- runc instead of crun was not tested.
- From memory of the Podman source (unverified): checkpoint refuses containers with active exec sessions. This was not tested.
- No real two-host restore was done; every restore was on the same machine.
- io_uring, GPUs (CRIU's CUDA and AMD plugins) and unix sockets to the host were neither tested nor sourced in this session.
- The root cause of the mount-v2 restore failure is unknown. `--mntns-compat-mode` was not tried, because passing CRIU options needed a system-wide config change.

## Q2. Experience from LXC/LXD/Incus (and Proxmox) system-container live migration

### Takeaway
Many years of CRIU-based migration for system containers have not produced anything reliable:
- Incus documents it as limited, makes it opt-in, and its maintainers call it close to non-functional.
- In August 2026 Incus shipped a non-CRIU "near-live" move instead: sync storage while the container runs, then stop, do a final sync and start.
- Proxmox never offered live migration for LXC, only restart mode.

### Cited Findings
- Incus docs: support for live migration using CRIU is limited, and "in most real-world scenarios, you should stop the container, move it over and then start it again". Setting `migration.incremental.memory=true` uses CRIU pre-copy. — [Incus 6.0.5 move_instances.md](https://sources.debian.org/src/incus/6.0.5-6/doc/howto/move_instances.md) (via search summary)
- Since Incus 6.1 (2024), containers must set `migration.stateful=true` for live migration, stateful stop and stateful snapshots. The stated aim: people are "less likely to... run into weird CRIU errors when all they wanted was copy a container". — [lxc/incus#682](https://github.com/lxc/incus/issues/682) (opened 27 Mar 2024, closed 25 Apr 2024)
- Incus news: CRIU's ability to live-migrate or do stateful dumps of Incus containers is "extremely limited and so generally seen as not functional". — [linuxcontainers.org news](https://www.linuxcontainers.org/id/incus/news/) (via search summary)
- Incus 7.4 (30 Aug 2026) adds near-live container migration, built because CRIU "can be fragile because success depends heavily on the workloads inside the container" — [linuxiac](https://linuxiac.com/incus-7-4-adds-near-live-container-migration-for-zfs-and-btrfs/):
  - It "repeatedly sends incremental filesystem snapshots to the destination while the container remains running".
  - "Only during the final synchronization does the container need to be stopped."
  - It needs ZFS or Btrfs and is used through `incus move --refresh` and `cluster.evacuate=refresh-migrate`.
- LXD forum: CRIU "while supported, very rarely works". CRIU is disabled by default in the LXD snap and is mainly useful for workloads built for it. — [Linux Containers forum](https://discuss.linuxcontainers.org/t/does-lxd-support-live-migration/9070/3) (via search summary)
- Proxmox VE:
  - LXC has no live migration. "Restart mode" shuts the container down (default timeout 180 s), migrates it like an offline container, and starts it on the target (`pct migrate <id> <target> --restart`). — [pve-devel patch, Dec 2016](https://pve.proxmox.com/pipermail/pve-devel/2016-December/024338.html)
  - Proxmox staff say CRIU is "still far from usable", "We (still) do not plan to implement that", and "if you need live migration, use VMs". — [Proxmox forum](https://forum.proxmox.com/threads/lxc-and-live-migration.35908/post-176153) (via search summary)

### Inferences
- The best-funded system-container projects (Canonical's LXD, Incus, Proxmox) all settled on "stop → final sync → start" for containers. They use VMs when a true live move is needed.
- Incus 7.4's near-live move is the same design as Meshly's planned move today (continuous disk copy, then a short final stop). That design is the industry norm for containers, not a stopgap.

### Gaps
- No 2025–2026 success-rate numbers were found for CRIU container migration in Incus or LXD.

## Q3. Checkpoint size, transfer time over 5–30 Mbps, compression, pre-dumps and freeze time

### Takeaway
A CRIU checkpoint holds the processes' resident anonymous memory: not the memory limit, and not the page cache. For a 512 MB–2 GB VPS that is roughly 50 MB to 2 GB, depending on what runs.
- **Transfer:** over a 5–30 Mbps uplink this takes from tens of seconds to tens of minutes.
- **Without pre-copy:** the programs are frozen for that whole time.
- **With pre-copy:** the freeze is shorter, but only when the VPS changes its memory much more slowly than the uplink can send. At 5 Mbps that means under about 0.6 MB/s.

### Cited Findings
- CRIU dumps present anonymous pages. "Non-present pages are not dumped", and "Not-anonymous pages are not dumped as they are still in sync with the file", so clean page cache is not in the image. — [CRIU: Memory dumping and restoring](https://criu.org/Memory_dumping_and_restoring)
- [verified locally] Measured sizes and times (Q1 table):
  - 57.4 MiB of process memory became a 58,956 KiB image directory and a 30.8 MB zstd archive (about 1.96:1 on hex-of-random data).
  - CRIU kept the processes frozen for 0.26–0.42 s during local dumps (0.26 s for an 11,907-page run).
  - A memory-only pre-dump of the same container took 2.8–4.8 s wall clock and produced 30.7–30.9 MB.
- Podman says `--compress=none` can make archive creation faster. — [Podman checkpoint](https://docs.podman.io/en/latest/markdown/podman-container-checkpoint.1.html)
- Fog-migration study, Puliafito et al., Sensors 2019 — [PMC6480341](https://pmc.ncbi.nlm.nih.gov/articles/PMC6480341/). The exact per-technique numbers are only in the paper's figures and were not extracted.
  - Setup: CRIU 3.10, runC, Raspberry Pi 3 nodes, a 75 MB container.
  - Links: 11.34 Mbps at 123 ms RTT (LTE-like) and 72.41 Mbps at 6.94 ms. Memory-change rates: 10 KB/s and 500 KB/s.
  - Data sent: "more than 110 MB are transferred on average" for 75 MB of state.
  - Cold migration always had the highest downtime, equal to its total time.
  - On the slow link, pre-copy downtime was significantly higher than post-copy and hybrid. Pre-copy suits links whose throughput is much higher than the memory-change rate; otherwise it "should be avoided".
  - "no migration technique is the very best under all network and service conditions."
- Earlier Meshly notes (VM case):
  - Pre-copy cannot finish when memory changes faster than the link can send. That ceiling is about 0.625, 1.25 and 3.75 MB/s at 5, 10 and 30 Mbps.
  - Sending 1 GiB takes about 29, 14 and 4.8 min at those rates.
  - Post-copy loses the workload if the link drops.
  - — [slow_node_detection_and_moving.md, Q5](../VPS%20disk%20replication%20slow%20internet/slow_node_detection_and_moving.md) (earlier notes)

### Inferences
- Transfer time = MB × 8 ÷ Mbps, at line rate with no protocol overhead:

| Compressed checkpoint | 5 Mbps | 10 Mbps | 30 Mbps |
|---|---|---|---|
| 30 MB (the local test) | 48 s | 24 s | 8 s |
| 100 MB | 2.7 min | 1.3 min | 27 s |
| 250 MB | 6.7 min | 3.3 min | 67 s |
| 500 MB | 13.3 min | 6.7 min | 2.2 min |
| 1,000 MB | 26.7 min | 13.3 min | 4.4 min |

- Rough VPS sizes (assumptions, not measured):
  - A 512 MB VPS running sshd and a small app might hold 100–250 MB of anonymous memory. At about 2:1 compression that is 50–125 MB, or 1.3–3.3 min at 5 Mbps.
  - A busy 2 GB VPS (database buffers, a JVM or Node) might hold 1–1.8 GB. That is 0.5–0.9 GB compressed: 13–24 min at 5 Mbps, 2.2–4 min at 30 Mbps.
  - Containers skip the page cache, so they ship less than a VM with the same RAM. The VM must also ship its guest page cache unless it is ballooned or dropped first.
- Today hosts can reach each other only through the control plane, so the bytes go source uplink → relay/S3 (Sydney) → target downlink. The slow home uplink is the bottleneck, and it is the same link that carries the VPS's own disk write log.
- **Freeze without pre-copy:** dump (about 0.3–5 s locally, growing with memory) + upload + download + restore, which is minutes. For any VPS with more than a few tens of MB of RAM, that is longer than today's stop, drain and boot.
- **Freeze with pre-copy:** only the final changes are sent while frozen.
  - An idle VPS changing about 50 KB/s, with a 60 s last round, leaves about 3 MB: roughly 5 s at 5 Mbps, plus dump and restore. That is a real gain, but only for near-idle VPSs.
  - A VPS changing 0.5 MB/s or more never catches up on 5 Mbps.

### Gaps
- No measured anonymous-memory sizes were found for typical small VPS workloads, and no measured compression ratio for real VPS memory images.
- No published CRIU migration test over home uplinks (5–30 Mbps, 100–300 ms RTT) was found. The LTE case above is the closest.

## Q4. Does CRIU run on the WSL2 kernel (6.18.33.2) and on stock Ubuntu 24.04 / Debian 12 / Amazon Linux 2023 kernels?

### Takeaway
Yes on WSL2, verified on this PC. The 6.18.33.2 kernel has every option CRIU needs, CRIU 4.2 passes `criu check --all`, and a plain container checkpointed and restored.

The difficulties are outside the kernel:
- CRIU itself must be installed, and Ubuntu 24.04 dropped the package.
- CRIU's default network lock needs iptables, which nftables-only systems lack.

### Cited Findings
- [verified locally] `/proc/config.gz` on 6.18.33.2-microsoft-standard-WSL2:
  - Built in (`=y`): CHECKPOINT_RESTORE, MEM_SOFT_DIRTY, USERFAULTFD, the NAMESPACES/USER_NS/PID_NS/NET_NS/IPC_NS/UTS_NS/TIME_NS options, FHANDLE, EVENTFD, EPOLL, SIGNALFD, TIMERFD, INOTIFY_USER, FANOTIFY, INET_DIAG, INET_TCP_DIAG, INET_UDP_DIAG, NETLINK_DIAG, NF_TABLES, IO_URING.
  - Modules (`=m`): UNIX_DIAG, PACKET_DIAG, NETFILTER_XT_MARK, TUN, BLK_DEV_NBD, KVM, KVM_INTEL, KVM_AMD.
- [verified locally] On the same host:
  - `/dev/kvm` exists, and `vm.unprivileged_userfaultfd=0` (fine for root).
  - `criu check` and `criu check --all` both print "Looks good." CRIU 4.2-1ubuntu2 comes from Ubuntu 26.04's universe archive.
  - `criu check --feature network-lock-nftables` fails, and `iptables-restore` is not installed.
- Ubuntu 24.04 lost the package:
  - criu 3.17.1-3 was deleted from noble on 2024-03-26 (Debian #1054814: fails to build, removed from testing, no reverse dependencies).
  - Launchpad bug 2066148 is titled "Ubuntu Noble lacks of CRIU package".
  - The CRIU PPA `ppa:criu/ppa` lists 24.04 builds such as 3.19-1ppa2.24.04.
  - — [Launchpad publishing history](https://launchpad.net/ubuntu/+source/criu/+publishinghistory); [LP #2066148](https://bugs.launchpad.net/bugs/2066148); [CRIU PPA](https://edge.launchpad.net/~criu/+archive/ubuntu/ppa) (via search summary; status as of 2024)
- The package is back in later Ubuntu releases: criu 4.0-4 is in 25.04 "plucky" — [packages.ubuntu.com](https://packages.ubuntu.com/source/plucky/criu) — and 4.2 is in 26.04 (verified locally above).
- Debian 12 ships a criu package; its manpage is published for bookworm. — [Debian manpages, bookworm](https://dyn.manpages.debian.org/bookworm/criu/criu.8.en.html)
- The newest CRIU seen is 4.3.1 (Arch package 4.3.1-2). — [criu(8) on Arch](https://man.archlinux.org/man/extra/criu/criu.8.en)
- CRIU's network lock defaults to iptables. — [criu(8)](https://man.archlinux.org/man/extra/criu/criu.8.en). IncusOS, which is nftables-only, fails the same way. — [Linux Containers forum](https://discuss.linuxcontainers.org/t/is-it-possible-to-live-migrate-in-lvmcluster/26345/4) (via search summary)

### Inferences
- The kernel is not the obstacle, on WSL2 or on any modern distro kernel. Meshly's installer would have to provide these on every host:
  - a CRIU binary (from the PPA or a newer distro)
  - iptables, or a network-lock config
  - the same CRIU and crun versions everywhere
- A mixed fleet (WSL2 6.18, Ubuntu 24.04 6.8, Debian 12 6.1, AL2023 6.1/6.12) would also need matching CRIU features. A checkpoint made on a newer kernel may fail to restore on an older one that lacks a feature; this was not tested.

### Gaps
- The stock kernel configs of Ubuntu 24.04, Debian 12 and Amazon Linux 2023 were not checked in this session. They very likely have CHECKPOINT_RESTORE=y, but that is unverified.
- No source was found on whether AL2023 packages criu.

## Q5. Crash case: can periodic memory checkpoints resume programs after a machine dies?

### Takeaway
Not in a useful way. A memory checkpoint only works with a disk state from the same instant, so resuming from an N-minute-old checkpoint means rolling the disk back N minutes. That gives up Meshly's roughly 2-second disk RPO. It also repeats side effects, such as emails, API calls and replies clients already received.

Restoring old memory on top of a newer disk risks corrupting databases and files. Clouds restart VMs after real hardware death; none of them preserves memory in that case.

### Cited Findings
- Podman's own consistency rule: memory and filesystem are captured while the cgroup is frozen, "so the memory image and filesystem reflect the same point in time". — [Podman checkpoint](https://docs.podman.io/en/latest/markdown/podman-container-checkpoint.1.html)
- CRIU's restore-time file checks are about identity, not content: `--file-validation` checks the ELF build-ID or the file size. — [criu(8)](https://man.archlinux.org/man/extra/criu/criu.8.en)
- Periodic checkpointing for fault tolerance is a known CRIU use: "checkpointing a process in regular intervals can help to restart a process if it might crash". — [Fedora feature page](https://lists.fedoraproject.org/archives/list/devel-announce@lists.fedoraproject.org/thread/KMGJ5243RK6ASDMTQGB6SB3VOSR66S3N/?sort=date); [Red Hat kbase](https://access.redhat.com/articles/2455211) (both via search summary)
- A 2023 SRDS paper says Kubernetes "lacks support for transparent fault tolerance" and evaluates a CRIU-based operator. — [SRDS 2023](https://ktfoerster.github.io/paper/2023-srds.pdf) (via search summary)
- Kubernetes (all via search summary):
  - KEP-2008 "Forensic Container Checkpointing" is a kubelet checkpoint API: alpha in v1.25, beta in v1.30. It is for forensics, and restore is out of scope: it "should happen outside of Kubernetes". — [KEP-2008](https://www.kubernetes.dev/resources/keps/2008/)
  - KEP-5823 "Pod-level Checkpoint/Restore" adds CRI `CheckpointPod`/`RestorePod`; it is alpha work started in 2026. — [KEP-5823](https://www.kubernetes.dev/resources/keps/5823/)
  - A Checkpoint/Restore Working Group was announced on 21 Jan 2026. — [Kubernetes blog](https://kubernetes.io/blog/2026/01/21/introducing-checkpoint-restore-wg/)
  - containerd plans to remove its implicit restore path (12 Aug 2026 post). — [sig-node list](https://groups.google.com/a/kubernetes.io/g/sig-node/c/tsdff1ptP-0)
- Clouds on host death:
  - GCE: if hardware fails completely, "the instance terminates and restarts automatically". A preventative live migration happens only when the failure is detected early. — [GCE live migration](https://docs.cloud.google.com/compute/docs/instances/live-migration-process)
  - Azure live-migrates when machine learning predicts a hardware failure. — [Azure maintenance](https://learn.microsoft.com/en-us/azure/virtual-machines/maintenance-and-updates)

### Inferences
- Why old memory on a newer disk corrupts data:
  - A running database keeps dirty buffers, WAL positions (LSNs), file offsets and free-space maps in RAM.
  - Restored from T−N minutes onto a disk at time T, it keeps writing as if the disk were still at T−N. It overwrites or contradicts newer WAL and data pages.
  - CRIU's build-ID and size checks cannot spot content changes that keep the same size.
  - The only safe pairing is memory and disk from the same frozen instant, and that forces the disk rollback.
- Cost per checkpoint interval:
  - a freeze: about 0.3 s per 60 MB locally, plus the final changes
  - uploading every page changed since the last checkpoint, over the same 5–30 Mbps link that already carries the disk write log
  - a busy VPS could change hundreds of MB in a 15-minute interval, more than the link can spare
- Better uses of effort for crashes:
  1. systemd or a real init, so services restart by themselves on the newest disk copy.
  2. Turn predictable laptop "deaths" into planned moves: sleep or Modern Standby (already seen freezing WSL on this PC), owner shutdown, low battery, a pending Windows Update reboot. This is the "predicted failure → move first" pattern that Azure and GCE use.

### Gaps
- No production system was found that resumes containers from periodic memory checkpoints after an unplanned host loss, outside research and HPC job checkpointing.

## Q6. MicroVM path: Firecracker, Cloud Hypervisor and QEMU snapshot/migration, and nested KVM in WSL2

### Takeaway
Among microVMs, only Cloud Hypervisor (Meshly's planned tier) and QEMU have real live migration. Firecracker only has snapshot/restore, and only onto identical hardware and software.

VM migration is far more dependable than CRIU, because the whole guest kernel moves, including systemd and Docker inside. The trade-offs:
- It ships the full guest RAM.
- It needs matching CPU features.
- The disk must be handled separately.

Over home uplinks it is a "small, idle VMs on good links" feature. Nested KVM is available on this PC.

### Cited Findings
- **Cloud Hypervisor** (earlier notes):
  - Migration: `ch-remote send-migration destination_url=tcp:...`. `downtime_ms` defaults to 300 and `timeout_s` to 3600. `timeout_strategy` is `cancel` (abort and keep the VM on the source) or `ignore`.
  - The TCP mode is described as "setup without storage", so disks must be shared or moved separately. — [CH live_migration.md](https://github.com/cloud-hypervisor/cloud-hypervisor/blob/main/docs/live_migration.md)
  - v53.0 (12 Jul 2026) adds userfaultfd post-copy and mTLS-encrypted migration. v54.0 (14 Oct 2026) adds n-2 live-migration compatibility and `vm.cancel-migration`; v54.1 is from 11 Nov 2026. — [CH releases](https://github.com/cloud-hypervisor/cloud-hypervisor/releases)
  - The minimum host kernel is 6.8, so WSL2 6.18 qualifies. — [CH README](https://github.com/cloud-hypervisor/cloud-hypervisor/blob/main/README.md)
- **Firecracker** (earlier notes) — [snapshot-support.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md); [releases](https://github.com/firecracker-microvm/firecracker/releases):
  - Snapshot/restore only. "Snapshots must be resumed on an software and hardware configuration which is identical to what they were generated on."
  - Diff snapshots are a developer preview, and disks are not included in snapshots.
  - Network packet loss after resume is expected.
  - v1.16.2 changed the snapshot format.
- **QEMU** has `auto-converge`, `dirty-limit` (8.1+), `downtime-limit`, `max-bandwidth`, and `postcopy-ram` with post-copy recovery. — [QEMU QMP reference](https://www.qemu.org/docs/master/interop/qemu-qmp-ref.html); [QEMU postcopy](https://www.qemu.org/docs/master/devel/migration/postcopy.html) (earlier notes)
- **Nested KVM on WSL2:**
  - [verified locally] `/dev/kvm` exists here (Windows 11 Pro 26200, i5-1240P, KVM_INTEL=m).
  - Reports say it can be missing on some Windows 10 builds ("/dev/kvm is absent and vmx is not present") and on Snapdragon machines. — [microsoft/WSL#13796](https://github.com/microsoft/WSL/issues/13796); [microsoft/WSL#11216](https://github.com/microsoft/WSL/issues/11216) (via search summary)
  - Firecracker maintainers call nested virtualization "outside the scope" of the project. — [firecracker#1721](https://github.com/firecracker-microvm/firecracker/issues/1721) (via search summary)
- DigitalOcean says nested VMs must be restarted after one of its live migrations. — [DO live migration](https://docs.digitalocean.com/products/droplets/details/live-migration/)

### Inferences
- A VM move ships all the guest RAM in use, including the guest page cache, unless free-page reporting, ballooning or a cache drop before the move shrinks it. The first pass of a 1 GiB guest takes about 29 min at 5 Mbps and 4.8 min at 30 Mbps (earlier notes). So "keep running" on the microVM tier is realistic only with:
  - small RAM, or
  - high-end uplinks, or
  - two machines on the same LAN, which needs a direct host-to-host path that Meshly does not have today.
- On WSL2 hosts the microVM is a second-level guest under Hyper-V. Moving it between two laptops needs the same CPU model shown to the guest, i.e. a pool-wide baseline CPU model. No CH documentation for this was found.
- The disk side fits Meshly's design. CH migrates without storage, and Meshly already replicates the disk. A move would go:
  1. Pre-copy RAM while the disk log drains.
  2. Pause.
  3. Flush the final disk log and the final RAM changes.
  4. Resume on the target.

  Use `timeout_strategy=cancel`, fall back to the normal stop/start move, and never use post-copy over WAN.

### Gaps
- No measured CH or Firecracker restore or migration times under nested KVM in WSL2 were found.
- How CH checks CPU compatibility between migration source and target was not found.

## Q7. What real providers do

### Takeaway
- **VM clouds with datacenter networks** (GCE, Azure, DigitalOcean, Hetzner, Linode/Akamai) live-migrate for planned maintenance, with pauses from under a second to a few seconds. GPUs, bare metal and some special VM types are excluded.
- **AWS** mostly reboots instances onto new hardware.
- **Container and Machine platforms** (Fly.io, Proxmox LXC, Incus) stop and restart.
- **On real hardware death**, everyone restarts, and memory is lost.

### Cited Findings
- **Google Compute Engine** — [GCE live migration process](https://docs.cloud.google.com/compute/docs/instances/live-migration-process):
  - Stages: source brownout → blackout → target brownout.
  - Disruption is "typically much less than 1 second"; the guest clock can jump by up to 5 s.
  - GPU VMs must stop instead (60 min notice; 10 min for A4X, A4 and A3 Ultra).
  - Not migrated: bare metal, most Confidential VMs (only N2D and C3D with AMD SEV migrate), TPUs, some storage-optimized VMs, and H4D.
  - On complete hardware failure, "the instance terminates and restarts automatically".
- **Azure** (page dated 2026-09-25) — [Azure maintenance and updates](https://learn.microsoft.com/en-us/azure/virtual-machines/maintenance-and-updates):
  - Maintenance that affects VMs is "almost always" "a VM pause for less than 10 seconds". Rarely, at most once every 18 months for general-purpose sizes, it pauses for about 30 s.
  - Memory-preserving maintenance covers over 90% of VMs, but not the G, L, N and H series.
  - Live migration pauses typically last "no more than 5 seconds". It is best effort and "not a guaranteed operation".
  - It is used for planned maintenance, hardware failure (including failures predicted by machine learning) and allocation optimization.
  - TCP warning: with Linux's `tcp_retries2=15`, a dead connection can go unnoticed for about 15 min. Azure recommends `TCP_USER_TIMEOUT` of 30 s.
  - Scheduled Events give a `Freeze` notice, typically 15 min ahead but sometimes only 30 s.
  - Maintenance that needs a reboot comes with a self-service window, typically 35 days for host maintenance and 14 days for hardware decommissioning.
- **AWS EC2**:
  - Scheduled events are stops, reboots and retirements. Reboot migration moves the instance to new hardware at reboot. An in-place reboot takes about 30 s; a reboot with migration takes longer.
  - Customer-initiated reboot migration launched in May 2025. Nitro instances without instance store are opted in by default; Xen and metal instances are not supported.
  - — [AWS What's New, May 2025](https://aws.amazon.com/about-aws/whats-new/2025/05/customer-initiated-reboot-migrations-ec2-scheduled-events); [EC2 reboot events](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/schedevents_actions_reboot.html) (via search summary)
  - Dedicated Hosts gained live-migration-based host maintenance in Oct 2024. — [AWS What's New, Oct 2024](https://aws.amazon.com/about-aws/whats-new/2024/10/amazon-ec2-dedicated-hosts-live-migration-based-host-maintenance) (via search summary)
- **DigitalOcean** — [DO live migration](https://docs.digitalocean.com/products/droplets/details/live-migration/):
  - Moves Droplets "without requiring a reboot" for maintenance, upgrades and hardware failures.
  - `http://169.254.169.254/v1/maintenance_event` returns `live_migrate` "at least 10 minutes before" a migration.
  - The cloud firewall's connection-tracking state does not transfer, so existing connections reset.
  - Nested VMs must be restarted.
  - If a migration fails, DigitalOcean retries or does a brief shutdown.
- **Hetzner Cloud** — [Hetzner architecture](https://docs.hetzner.com/cloud/servers/technical-concepts/architecture):
  - Three-stage live migration within a location.
  - Stage 1 copies local NVMe, memory and Volume data for "several minutes". Stage 2, the blackout, is "usually less than 1 second". In stage 3 the target runs while the source forwards traffic.
  - The fetched summary phrases the trigger as a physical server "becoming unavailable". That must mean planned or predicted, because a dead host's RAM cannot be copied.
- **Linode/Akamai** — [Akamai host maintenance policy](https://techdocs.akamai.com/cloud-computing/docs/host-maintenance-policy) (via search summary):
  - Each instance has a maintenance policy: "migrate" (live, recommended) or power off and on.
  - GPU and VPU plans use warm migrations. Live migration needs a compatible host.
- **Fly.io** — [Fly: Making Machines Move](https://fly.io/blog/machine-migrations/); [Fly docs: machine migration](https://fly.io/docs/reference/machine-migration/) (via search summary):
  - Machine migration is not live: "We explicitly stop your machine first and create another one on a different host".
  - A Machine "is never alive in two places at once".
  - Volumes move with it (as of 2024).
- **Proxmox** live-migrates VMs; LXC containers use restart mode only. **Incus 7.4** moves containers near-live by syncing storage, not with CRIU. Both are covered in Q2.

### Inferences
- Every provider that keeps memory through a move does it with full VMs, datacenter links (10–100 Gbps), uniform hardware pools, and shared or pre-copied storage. Even then it is best effort, excludes GPUs and bare metal, and resets or stalls TCP connections.
- Container platforms restart, including Fly.io, the closest in product shape to Meshly. Meshly's current "stop, sync, start elsewhere" matches Fly, Proxmox LXC and Incus near-live.

### Gaps
- Whether AWS uses live migration internally for regular instances is not publicly documented; no source was found.

## Q8. Verdict for Meshly: build it now, later, or not?

### Takeaway
Don't build "programs keep running through a move" now:
- On this PC it fails with Meshly's exact container flags.
- It gets worse once systemd is PID 1.
- Over home uplinks it would freeze a VPS for minutes.
- It can never help when a machine crashes.

Instead, make a move feel like a quick, clean reboot:
- systemd or a real init, so services come back on their own
- the existing continuous disk sync
- planned moves for predictable shutdowns

Revisit "keep running" later, and only for the Cloud Hypervisor microVM tier: opt-in, for planned moves of small VMs on fast links or a shared LAN, with automatic fallback to a restart.

### Cited Findings
- Container CRIU fails on Meshly's exact shape in four places. — [verified locally] (Q1 table)
- Across the industry, containers restart instead of live-migrating:
  - Incus calls CRIU "generally seen as not functional" and moved to near-live storage sync in Aug 2026.
  - Proxmox staff say "use VMs".
  - Fly stops and restarts Machines.
  - — sources in Q2 and Q7
- systemd as the entrypoint "might not be possible" to checkpoint. — [Podman checkpoint](https://docs.podman.io/en/latest/markdown/podman-container-checkpoint.1.html)
- VM clouds keep memory with pauses from under a second to about 5 s on datacenter links. It is best effort, special hardware is excluded, and they restart on real failure. — [GCE](https://docs.cloud.google.com/compute/docs/instances/live-migration-process); [Azure](https://learn.microsoft.com/en-us/azure/virtual-machines/maintenance-and-updates)
- Cloud Hypervisor migration has `timeout_strategy=cancel`, which keeps the VM running on the source, and it expects storage to be handled separately. — [CH live_migration.md](https://github.com/cloud-hypervisor/cloud-hypervisor/blob/main/docs/live_migration.md)

### Inferences
**Recommended now (container tier):**
1. Make PID 1 a real init (systemd, or the image's own init) so sshd, cron and user services start by themselves after every move or crash restart. This removes "log in and start everything again", the real user pain behind this question, for both planned moves and crashes.
2. Keep the planned move as it is: continuous disk sync → stop → final flush → start on the target. This matches Incus 7.4 near-live, Proxmox restart mode and Fly.
   - State plainly, as AWS and Fly do: "a move is a reboot; memory and open connections are not kept".
   - Give advance notice inside the VPS, such as a file or a metadata endpoint like DigitalOcean's `maintenance_event` or Azure's Scheduled Events, so apps can save their work and close connections.
3. Turn predictable laptop "deaths" into planned moves: owner shutdown, sleep or Modern Standby, low battery, a pending Windows Update reboot.
4. Don't build periodic memory checkpoints for crashes (see Q5).

**Later, if users ask for it:**
- **MicroVM tier (Cloud Hypervisor):** an opt-in "live move" for planned moves only.
  - Conditions: guest RAM of at most 1–2 GiB; a measured uplink of at least 20–30 Mbps, or both machines on the same LAN; a direct or relayed stream between the hosts; a pool-wide CPU baseline.
  - Method: pre-copy with a deadline and `timeout_strategy=cancel`, falling back to the restart move. Never post-copy over WAN.
  - Expect several minutes of transfer and a pause of a few seconds. TCP connections through the agent still reset.
  - Effort is moderate: CH already migrates, and Meshly adds disk coordination, the transport and the CPU-model policy.
- **Container tier CRIU:** at most an experiment for "hibernate an idle VPS to S3 and wake it later".
  - It first needs the four blockers fixed: network-lock config, `/dev` mounts with user namespaces, a `--rootfs` restore path, and the mount-v2 restore error.
  - Not a priority, and unlikely to work reliably with systemd or Docker inside.

**Rough comparison of the three kinds of move:**

| Kind of move | Downtime | Keeps RAM? |
|---|---|---|
| Restart move (today, plus a real init) | Final disk flush + boot + service start: seconds to tens of seconds | No |
| CRIU move without pre-copy | The whole checkpoint transfer: about 1–27 min for 100–1,000 MB at 5–10 Mbps | Yes, but connections still drop |
| CRIU or Cloud Hypervisor move with pre-copy | Minutes of background transfer, then a few seconds of pause, only if the VPS is near idle; still needs the engineering above | Yes, but connections still drop |

### Gaps
- None of the time estimates were measured over real home uplinks in Pakistan.
- No user research was found on how much Meshly users value keeping RAM, compared with fast, automatic restarts.
