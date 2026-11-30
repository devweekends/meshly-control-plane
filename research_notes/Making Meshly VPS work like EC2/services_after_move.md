# Making programs inside a Meshly VPS start again by themselves after a reboot or a move (init systems and boot-time state in Podman system containers)

Research date: 2026-11-27. Web sources are cited inline. Claims marked **[T1]–[T5]** were **verified by local tests** run that day on this PC's WSL2. The setup was kernel `6.18.33.2-microsoft-standard-WSL2`, cgroup v2 only (`cgroup2fs`; controllers `cpuset cpu io memory hugetlb pids rdma`), host systemd 259.5-0ubuntu3.4, and rootful **Podman 5.7.0 with crun 1.21** (cgroup manager `cgroupfs`).

Each guest was `docker.io/library/ubuntu:24.04` plus packages. It was exported with `podman export | tar -x -p --numeric-owner`, exactly like the agent's `seed()` (`internal/agent/vps.go:676`), and run as `--rootfs <dir>`. The rootfs was a folder on ext4, not the agent's NBD-served ext4 image. The tests used only containers named `meshly-sdtest-*` and the folder `/var/tmp/meshly-sdtest`. T1–T4's were removed. T5's container `meshly-sdtest-e5` and the folder may still exist, because the WSL VM stopped answering during T5 (see section 5). "Inferred" means not tested.

Today's Meshly VPS start (from `internal/agent/vps.go:577-604`):
`podman create --name fyp-vps-<id> --hostname <name> --label ... --cpus <c> --memory <m>m --memory-swap <m>m --pids-limit 4096 --security-opt no-new-privileges --cpu-shares 2 --oom-score-adj 1000 -e PATH=... -e HOME=/root --network fyp-vpsnet-<id> [--userns=auto:size=65536] [--init] --rootfs <mnt>[:idmap] /bin/sh -c "trap 'exit 0' TERM INT; while :; do sleep 86400 & wait $!; done"`.
Stop and restart use `-t 10` (`vps.go:741-759`). The reconciler starts any VPS whose desired power is On but whose container is not running (`vps.go:424-446`).

## 1. Full systemd as PID 1 in Podman: what `--systemd` sets up, its requirements, and whether it works with `--rootfs` and `--userns=auto` plus idmapped mounts (rootful)

### Takeaway
It works today on Meshly's own stack. Rootful Podman 5.7 booted stock Ubuntu 24.04 plus `systemd systemd-sysv dbus cron` as PID 1 from a plain `--rootfs` folder, both with and without a user namespace and idmapped root.

- **Speed:** boot took about 0.6 s with zero failed units.
- **Coming back:** services the user enabled and `@reboot` cron jobs came back by themselves after a stop/start and after re-creating the container on the same disk (a "move").
- **Catches, all verified:**
  - Podman puts `/tmp`, `/run` and `/var/log/journal` on RAM tmpfs. That RAM counts against the VPS's memory limit, and logs vanish at every reboot.
  - Every container boot reuses the host's boot ID.
  - `--init` must go, because systemd must be PID 1.
  - `reboot` or `poweroff` inside just exits the container with code 0, unless `CAP_SYS_BOOT` is added; then the exit codes are 129 and 130.
  - All three mount problems can be fixed with flags (section 8).

### Cited Findings
- `--systemd=true` turns systemd mode on only when the command is `systemd`, `/usr/sbin/init`, `/sbin/init` or `/usr/local/sbin/init`. `false` disables it and `always` forces it — [podman-run](https://docs.podman.io/en/latest/markdown/podman-run.1.html)
- **Mounts and settings in systemd mode:**
  - The docs say Podman mounts tmpfs on `/run`, `/run/lock`, `/tmp`, `/sys/fs/cgroup/systemd` (cgroup v1 only) and `/var/lib/journal`.
  - On cgroup v2, `/sys/fs/cgroup` is mounted writable.
  - The stop signal becomes SIGRTMIN+3.
  - `container_uuid` is set to the first 32 characters of the container ID.
  - SELinux hosts need the `container_manage_cgroup` boolean.
  - Source: [podman-run](https://docs.podman.io/en/latest/markdown/podman-run.1.html)
- **Verified [T1]:** Podman 5.7 actually mounts tmpfs on **`/var/log/journal`** (mode 2755), not `/var/lib/journal` as the docs say. Inside the container:
  - `/run` tmpfs (mode 755), `/run/lock` tmpfs, `/tmp` tmpfs
  - `/sys/fs/cgroup` cgroup2 rw, `/sys` sysfs ro
  - `/etc/resolv.conf` and `/etc/hostname` bind-mounted by Podman
- `--rootfs` takes "an exploded container on the file system". `:O` overlays it and throws changes away. "If `idmap` is specified, create an idmapped mount to the target user namespace in the container" — [podman-run](https://docs.podman.io/en/latest/markdown/podman-run.1.html)
- `--init` mounts catatonit at `/run/podman-init` ("Mounting over /run breaks container execution"); its default is false — [podman-run](https://docs.podman.io/en/latest/markdown/podman-run.1.html)
- `--cgroupns` defaults to `private` on cgroup v2 and `host` on v1 — [podman-run](https://docs.podman.io/en/latest/markdown/podman-run.1.html)
- **`--userns=auto` (rootful):**
  - It needs a user named `containers` in `/etc/subuid` and `/etc/subgid`.
  - Without `size`, Podman estimates the size from the image.
  - It is incompatible with `--uidmap` and `--gidmap`.
  - Source: [podman-run](https://docs.podman.io/en/latest/markdown/podman-run.1.html)
  - Podman's auto default size is 1024 IDs, versus CRI-O's 65536. `chown` on bind mounts fails with small sizes — [podman#17120](https://github.com/containers/podman/issues/17120). Meshly already passes `size=65536`.
- **systemd's container interface:**
  - The manager sets `$container` and `$container_uuid` on PID 1.
  - `container_uuid` initializes `/etc/machine-id` "only when that file is empty at boot", and systemd persists it if the file is writable.
  - `/sys` must be read-only. Mount the whole cgroupfs, not a sub-hierarchy.
  - Stop the container with SIGRTMIN+3. udev is not available in containers.
  - Dropping `CAP_SYS_ADMIN` makes systemd disable `PrivateTmp=`, `ProtectSystem=` and similar options, so those services run less sandboxed.
  - "With user namespaces, containers can keep `CAP_SYS_ADMIN` safely".
  - Do not pass `CAP_AUDIT_*` ("audit subsystem is not virtualized").
  - "Linux containers are not a security technology right now."
  - Source: [systemd CONTAINER_INTERFACE](https://systemd.io/CONTAINER_INTERFACE/)
- **Boot test [T1].** Build: `apt-get install --no-install-recommends systemd systemd-sysv dbus cron nginx` in ubuntu:24.04 took 23 s and gave:
  - systemd 255.4-1ubuntu8.19, dbus 1.14.10-4ubuntu4.1, cron 3.0pl1-184ubuntu2, nginx 1.24.0-2ubuntu7.21
  - a 164 MB rootfs, with `/sbin/init -> ../lib/systemd/systemd`
  - Run command: `podman run -d --systemd=always --cpus 1 --memory 512m --memory-swap 512m --pids-limit 4096 --security-opt no-new-privileges --cpu-shares 2 --oom-score-adj 1000 --rootfs <dir> /sbin/init`
  - Results:
    - `podman inspect` shows `StopSignal=SIGRTMIN+3 SystemdMode=true` even with no image metadata.
    - `systemctl is-system-running` gives `running`, with no failed units.
    - `systemd-analyze` gives "Startup finished in 614ms (userspace)". Across 4 timed boots (first boot, restart, "move", user-namespace run) it ranged 528–614 ms.
- **What PID 1 sees [T1]:**
  - Its environment had `container_uuid` but no `container=` variable.
  - Its capabilities were `CapEff 00000000800405fb`. That is Podman's 11 defaults: CHOWN, DAC_OVERRIDE, FOWNER, FSETID, KILL, SETGID, SETUID, SETPCAP, NET_BIND_SERVICE, SYS_CHROOT, SETFCAP. `NoNewPrivs: 1`.
  - Only three warnings at boot:
    - `systemd-update-utmp: Failed to connect to audit log`
    - cron's unset `EXTRA_OPTS`
    - `systemd-logind.service: ProtectHostname=yes is configured, but UTS namespace setup is prohibited (container manager?), ignoring namespace setup.`
  - No unit failed, even with `--oom-score-adj 1000`.
- **Services come back [T1].**
  - **Setup:** the user ran `systemctl enable --now myapp` on a shell-loop unit with `WantedBy=multi-user.target`. They also added `/etc/cron.d/t` with `* * * * *` and `@reboot` lines.
  - **Stop:** `podman stop -t 30` took **1448 ms**, exit code 0, so the shutdown was clean.
  - **Start:** after `podman start`, nginx, cron, dbus, journald, logind and myapp were all `active`, and the `@reboot` job ran.
  - **"Move":** `podman rm` then a new `podman run` on the same folder gave a new `container_uuid=84ef47d8…`. The **machine-id stayed the same (8306b10d…)**, all services were active, `@reboot` ran again, and the per-minute job ran.
- **Reboot and poweroff from inside [T1, T2]:**
  - With default capabilities, `systemctl reboot` and `systemctl poweroff` both leave the container `exited`, exit code **0**.
  - With `--cap-add SYS_BOOT`, **reboot gives exit 129 and poweroff gives exit 130**.
  - Podman's seccomp profile on this host (`/usr/share/containers/seccomp.json`):
    - `defaultAction SCMP_ACT_ERRNO`
    - `kexec_load` and `kexec_file_load`: **always ERRNO**
    - `reboot`, `mount`, `unshare` and `clone`: ALLOW with no capability condition [T3]
- **RAM use [T2]:**
  - `/tmp` and `/run` tmpfs had **no size limit**: 3.8 G each, half the WSL VM's 7.7 GB.
  - Writing 100 MB to `/tmp` raised the VPS cgroup's `memory.current` by **100 MB**.
  - journald reported `Runtime Journal (/run/log/journal/…) is 8.0M, max 387.8M`.
- **Logs and boot ID [T1, T3]:** `journalctl --list-boots` after a restart showed only one boot. The boot ID inside every container equals the host's `/proc/sys/kernel/random/boot_id` (e31618db…), so container reboots are not separate "boots".
- **Mount overrides [T3, T4]:**
  - `--tmpfs /tmp:rw,nosuid,nodev,size=64m,mode=1777` replaces Podman's `/tmp` (findmnt shows 64M).
  - `-v <rootfs>/var/log/journal:/var/log/journal` replaces Podman's journal tmpfs with the disk (ext4). Journal files land on the disk.
  - `-v <file>:/proc/sys/kernel/random/boot_id:ro`, with a new UUID written before each start, gives separate boots. `--list-boots` showed `-1` and `0`, and `journalctl -b -1` returned 156 lines.
- **User namespace [T1–T4]:**
  - `--userns=auto:size=65536` was refused on this host: `Error: creating container storage: not enough unused IDs in user namespace`. `/etc/subuid` and `/etc/subgid` have no `containers` line, and the repo has no installer step that adds one (grep for `subuid` finds only the agent's error matching).
  - Explicit `--uidmap 0:600000:65536 --gidmap 0:600000:65536 --rootfs <dir>:idmap` booted the same way: `running`, 528 ms, no failed units. The root mount shows the `idmapped` VFS option, and Podman's tmpfs mounts get `uid=600000,gid=600000`.
- **Disk ownership with idmap [T2, T3]:**
  - While the container runs, Podman leaves an **idmapped mount over the rootfs folder in the host's mount namespace**, so host tools see owners shifted to 600000+.
  - After `podman rm`, the folder shows the true owners: `/etc/passwd` 0:0, a root-written file 0:0, a user file 1001:1001, and 0 files at ≥600000.
  - The same disk run with a different range (`0:700000:65536`) and with no user namespace showed correct owners inside. **The disk stays portable between machines.**
- **Journal bind under a user namespace [T3, T4]:**
  - `-v <rootfs>/var/log/journal:/var/log/journal:idmap` fails: `crun: mount_setattr /var/log/journal: Operation not permitted`.
  - The same bind **without** `:idmap` works. It inherits the idmapping and shows `idmapped`; the folder is owned `0:999` (systemd-journal) inside. Files on disk were `root:systemd-journal` after removal.
- Known idmap and userns issues to watch: high inode use with idmapped mounts and repeated runs ([RHEL-94967](https://issues.redhat.com/browse/RHEL-94967)), and overlay-on-idmapped-layers support work ([containers/storage#1310](https://github.com/containers/storage/issues/1310)).
- **Console and getty:** in a container, systemd "spawns a single shell on `/dev/console`" and does not manage VTs. Extra gettys come only from `$container_ttys` — [systemd CONTAINER_INTERFACE](https://systemd.io/CONTAINER_INTERFACE/). With `podman run -d` (no tty), no getty or console unit failed [T1]. Meshly's terminal (`podman exec`) and SSH don't need a getty.
- **Networking units [T1]:** the Docker Hub-based guest has no netplan and no enabled systemd-networkd or systemd-resolved. Networking came from Podman (`/etc/resolv.conf` and `/etc/hostname` are Podman bind mounts), and no network unit failed.

### Inferences
- Systemd as PID 1 is the most reliable way to get "behaves like a real server at boot". It honours what users already do: `systemctl enable`, `pm2 startup` (which writes a systemd unit), `crontab @reboot`, packages that enable their own services. Nothing Meshly-specific is needed inside.
- `--init` (catatonit) must not be combined with systemd mode, because systemd must be PID 1. The agent's `noInit` retry logic is then irrelevant in systemd mode.
- `container=podman` was missing from PID 1's environment with `--rootfs`, yet systemd still behaved as containerized (logind's "(container manager?)" message). It probably also detects Podman through `/run/.containerenv`, which Podman creates; this is not verified in systemd source. To be safe, pass `-e container=podman` explicitly so `ConditionVirtualization=container` works (inferred; not tested).
- The idmapped overmount on the host means the agent must **not** write files into `<mnt>` while the VPS runs (host root is unmapped there). Inject SSH keys, seed files and flags **before** `podman start`, or use `podman exec` or `podman cp`.
- Boot time (about 0.6 s) is negligible next to the NBD attach or S3 restore.

### Gaps
- Not tested: `--userns=auto` itself (this host lacks the subuid range; the explicit `--uidmap` used the same kernel path), the NBD-backed ext4 image (a folder on ext4 was used), SELinux hosts (Fedora, RHEL, Amazon Linux with `container_manage_cgroup`), AppArmor-enforcing Ubuntu 24.04 servers, and Podman with the systemd cgroup manager (most native Linux servers; this WSL uses `cgroupfs`).
- Not measured: idle RAM of a systemd guest (`memory.current` at rest).
- Not verified:
  - whether `systemd-timesyncd` skips itself in containers (it isn't installed in the minimal guest; the container uses the host's clock);
  - what happens if a user installs `systemd-resolved` or `systemd-networkd` inside. They would meet Podman's bind-mounted `resolv.conf` and its static eth0 address. Advice: don't.
- `systemctl --user` services with `loginctl enable-linger` were not tested (logind was active).

## 2. Which base image: what to install on ubuntu:24.04 or debian:12, whether to start from LXC/Incus or cloud images instead, and how to convert existing VPS disks safely

### Takeaway
Keep seeding from the Docker Hub images Meshly already uses, but build them into `meshly/vps-ubuntu:24.04` and `vps-debian:12` with at least `systemd systemd-sysv dbus cron`. Ship them with an **empty** `/etc/machine-id`.

LXC/Incus images are built for LXC networking: netplan plus networkd doing DHCP on eth0, and a `resolv.conf` symlink to systemd-resolved. Under Podman those would fight its static IP and bind-mounted `resolv.conf`. Ubuntu cloud images are whole-VM disks and belong to the microVM tier.

Existing disks can be converted with a one-time `apt-get install` run by the agent, protected by an instant XFS reflink copy of the disk.

### Cited Findings
- **machine-id [T1, T3]:**
  - The stock `ubuntu:24.04` image ships an **empty** `/etc/machine-id` (0 bytes).
  - Running `apt-get install systemd` in a build container **writes a 33-byte machine-id**, so every disk seeded from that image would share one ID. In T1, two containers made from the same build both reported `8306b10d…`.
  - With the file emptied (`truncate -s0 /etc/machine-id`), the first boot wrote a new ID to the disk (`871403d3…`, still there after removal). It stayed the same when booted with another uid range.
- systemd initializes `/etc/machine-id` from `container_uuid` only when the file is empty, and persists it if writable — [systemd CONTAINER_INTERFACE](https://systemd.io/CONTAINER_INTERFACE/)
- **Dormant services start [T1]:** packages installed while systemd is **not** running still get enabled. nginx was installed in a non-systemd build container and was `active` at the first systemd boot.
- **What LXC/Incus Ubuntu images contain** (distrobuilder recipe):
  - All variants: `curl openssh-client sudo vim language-pack-en`, `fuse3` (noble), and `systemd-resolved` (noble and later).
  - Cloud variant: adds `cloud-init python3-debian` and writes `meta-data`, `network-config`, `user-data` and `vendor-data` seed files.
  - **`openssh-server` is not installed** ("To enable SSH, run: apt install openssh-server").
  - Networking: `/etc/netplan/10-lxc.yaml` sets `eth0` to `dhcp4: true`, and `systemctl enable systemd-networkd` is run. On noble, `/etc/resolv.conf` becomes a symlink to `../run/systemd/resolve/stub-resolv.conf`.
  - `/etc/machine-id` is written as `uninitialized`. `ua-auto-attach` is masked. snapd is not mentioned.
  - Source: [lxc-ci images/ubuntu.yaml](https://github.com/lxc/lxc-ci/blob/main/images/ubuntu.yaml)
- **snapd in containers:**
  - Snap maintainers have "no plans to officially support running snaps inside docker", citing the systemd dependency and confinement — [snapcraft forum](https://forum.snapcraft.io/t/snapd-in-docker/177)
  - Snaps work in LXD because of AppArmor namespacing plus squashfuse — [Ubuntu blog](https://ubuntu.com/blog/running-snaps-in-lxd-containers)
  - Certbot-via-snap trouble in Proxmox LXC containers is a common report — [Proxmox forum](https://forum.proxmox.com/threads/snapd-certbot-inside-a-proxmox-container.112358/)

### Inferences
- **Recommended image build** (from tests plus judgment). Package names are Debian/Ubuntu; Debian 12 is untested.
  ```
  FROM docker.io/library/ubuntu:24.04          # or debian:12
  RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
        systemd systemd-sysv dbus libpam-systemd cron \
        sudo ca-certificates iproute2 iputils-ping less nano logrotate tzdata \
      && apt-get clean && rm -rf /var/lib/apt/lists/* \
      && truncate -s0 /etc/machine-id && rm -f /var/lib/dbus/machine-id \
      && mkdir -p /etc/systemd/journald.conf.d /etc/systemd/system.conf.d \
      && printf '[Journal]\nSystemMaxUse=200M\nRuntimeMaxUse=32M\n' > /etc/systemd/journald.conf.d/meshly.conf \
      && printf '[Manager]\nDefaultTimeoutStopSec=20s\n' > /etc/systemd/system.conf.d/meshly.conf
  ```
  - Add `openssh-server` only if Meshly wants in-VPS sshd. The agent already gives SSH and terminal access via `podman exec`. If sshd is included, delete `/etc/ssh/ssh_host_*` in the image and let the first boot regenerate them.
  - Do **not** install netplan, networkd, resolved, snapd or cloud-init in the base image.
- **Prefer Docker Hub images plus systemd over LXC images under Podman.** They are verified working, small (164 MB with nginx), and match today's seeding. LXC images would need `systemd-networkd` disabled, the netplan file removed, and the `resolv.conf` symlink replaced. Otherwise networkd's DHCP on eth0 could fight Podman's static address (not tested).
- **Converting an existing disk** (seeded from plain ubuntu:24.04 or debian:12, so no systemd). Make it **opt-in** ("Turn on boot services"):
  1. Stop the VPS cleanly.
  2. Snapshot the disk with `cp --reflink=always disk.img disk.pre-systemd.img` on the XFS reflink store. This is instant and uses no extra space at first.
  3. Run a one-shot legacy-mode container on the disk with network and the same user-namespace flags:
     `podman run --rm --name fyp-vpsconv-<id> --network fyp-vpsnet-<id> [--userns=auto:size=65536] --rootfs <mnt>[:idmap] /bin/sh -c 'export DEBIAN_FRONTEND=noninteractive; apt-get update && apt-get install -y --no-install-recommends systemd systemd-sysv dbus cron libpam-systemd && /lib/systemd/systemd --version'`
     The postinst creates a per-disk machine-id because the base file was empty (seen in T1).
  4. Check that `<mnt>/usr/lib/systemd/systemd` exists. Resolve `/sbin/init` **inside** `<mnt>`, not on the host: use a chroot-safe join such as `filepath-securejoin`, because symlinks are relative to the guest.
  5. Before the first boot, show the user every unit already enabled (`<mnt>/etc/systemd/system/*.wants/*`). Packages they apt-installed earlier (nginx, mysql, postgresql…) **will start automatically** and may clash with things they start by hand.
  6. Record the boot mode (a control-plane field or label), re-create the container in systemd mode, and wait for `is-system-running`.
  7. On any failure (apt error, held packages, broken dpkg, full disk, mirror unreachable), restore the reflink snapshot and stay in legacy mode.
- Ubuntu cloud images carry a kernel and grub and expect a VM, so use them only for the Cloud Hypervisor tier.

### Gaps
- Not tested: debian:12 (expected identical package names; systemd 252), LXC rootfs tarballs under Podman, cloud-init inside a Podman VPS, or how long the conversion takes over slow home links.
- No source fetched for the Ubuntu cloud image package list.

## 3. Does systemd-in-a-container work on WSL2 hosts and on Linux servers that still use cgroup v1 or hybrid?

### Takeaway
**WSL2: yes, verified.** Kernel 6.18 with systemd on is pure cgroup v2, and systemd guests boot in about 0.6 s.

**cgroup v1 or hybrid servers: do not offer systemd VPSs there.**
- Podman 6.0 (June 2026) refuses to run on cgroup v1 at all.
- systemd 256 and later refuse v1 by default, and systemd 258 deleted v1 support. Newer guest images can't boot on such hosts even with old Podman.
- Gate on `stat -fc %T /sys/fs/cgroup` = `cgroup2fs` and fall back to the "Meshly init" mode elsewhere.

### Cited Findings
- **This PC [T1]:** WSL2 kernel 6.18.33.2 shows `cgroup2fs` only, the Podman cgroups version is `v2`, and the guest systemd 255 booted to `running` with a writable `/sys/fs/cgroup`.
- Earlier WSL kernels needed `kernelCommandLine = cgroup_no_v1=all` in `.wslconfig` to be v2-only, and Docker sometimes needed the cgroup2 mount moved — [spurin/wsl-cgroupsv2](https://github.com/spurin/wsl-cgroupsv2). Docker Desktop reports cgroup v2 on WSL kernel 6.6.75.1 — [docker/for-win#14656](https://github.com/docker/for-win/issues/14656)
- WSL's `isolateDistroCgroup` defaults to true and requires cgroup v2 (from earlier research) — [MS Learn wsl-config](https://learn.microsoft.com/en-us/windows/wsl/wsl-config)
- On cgroup v1, Podman's systemd mode mounts tmpfs on `/sys/fs/cgroup/systemd`, and `--cgroupns` defaults to `host` — [podman-run](https://docs.podman.io/en/latest/markdown/podman-run.1.html)
- **systemd and cgroup v1:**
  - systemd 258 "completely removes support for control groups v1" — [LWN](https://lwn.net/Articles/1038458/); [Linuxiac](https://linuxiac.com/systemd-258-drops-cgroup-v1-raises-kernel-baseline-to-5-4/)
  - Linuxiac says v257 disabled v1 by default with a `SYSTEMD_CGROUP_ENABLE_LEGACY_FORCE=1` override. But Fedora 41's systemd 256 already showed "Refusing to run under cgroup v1" — [RH bug 2323323](https://bugzilla.redhat.com/show_bug.cgi?id=2323323). The sources disagree on whether 256 or 257 made the refusal the default.
  - Debian 13 ships systemd 257 — [wlug thread](https://list.wlug.org.nz/hyperkitty/list/wlug@list.wlug.org.nz/thread/RBERY4PFJOGXT3SB3Q7D7F545HSNERMK)
  - The host Ubuntu in this WSL already runs **systemd 259.5** [T1].
- **Podman 6 and cgroup v1:**
  - **Podman 6.0.0 (released 24 June 2026) removed cgroup v1** ("refuses to start on a cgroups v1 host"), along with iptables, CNI, slirp4netns and BoltDB. Check with `stat -fc %T /sys/fs/cgroup` = `cgroup2fs`. RHEL 8 still defaults to cgroup v1 — [Linuxiac](https://linuxiac.com/podman-6-0-lands-with-breaking-changes-amd-gpus-support/); [Fedora Changes/Podman6](https://fedoraproject.org/wiki/Changes/Podman6)
  - Kubernetes is also removing cgroup v1 support ([KEP-5573](https://www.kubernetes.dev/resources/keps/5573/)).

### Inferences
- The two current Meshly guests predate the refusal: Ubuntu 24.04 has systemd 255 (verified) and Debian 12 has 252. They would probably still boot on a v1 host under Podman 4 or 5, but this is untested and not worth supporting.
- Any newer guest image will not boot there:
  - Debian 13 has systemd 257.
  - Ubuntu 26.04 has 259; the WSL host here is 26.04 with 259.5.
- Hosts at risk: RHEL/Alma/Rocky 8, Amazon Linux 2, Ubuntu 20.04 (hybrid by default), and older Debian.
- The agent should probe the host once (cgroup2fs and a Podman version) and report it to the control plane. The scheduler should then place systemd-mode VPSs only on cgroup v2 machines. A move target must also be cgroup v2, or the VPS will come back without its services.

### Gaps
- No cgroup v1 or hybrid host was tested.
- Amazon Linux 2023's cgroup default and Amazon Linux 2's end-of-life date were not checked this session.

## 4. How LXC/Incus system containers boot full systemd, what `security.nesting` does, and LXCFS (correct `/proc` views): can Podman use LXCFS, and how do other platforms show correct limits?

### Takeaway
LXC/Incus make a container feel like a VM with three things Podman lacks by default:
1. a per-container user-namespace idmap;
2. LXCFS files over `/proc/{cpuinfo,meminfo,stat,uptime,diskstats,swaps,…}` and `/sys/devices/system/cpu/online`;
3. seccomp-notify syscall interception (`sysinfo`, `mknod`, `setxattr`, `mount`, `bpf`), plus `security.nesting` for Docker inside.

Podman can borrow LXCFS by bind-mounting its files. It cannot borrow syscall interception. Today a 1-CPU / 512 MB Meshly VPS **shows the whole host** (verified):
- `nproc` = 16
- `/proc/cpuinfo` lists 16 CPUs
- `free` shows 7757 MB total
- `/proc/uptime` shows the host's uptime

### Cited Findings
- **Resource views [T1]:** inside `--cpus 1 --memory 512m`, cgroup files show `cpu.max = 100000 100000` and `memory.max = 536870912`. But `nproc` = 16, `/proc/cpuinfo` has 16 processors, `free` total = 7757 MB, and `/proc/uptime` = 1130 s (the WSL VM's uptime). lxcfs is not installed on this host.
- **Incus instance options:**
  - `security.nesting` ("Whether to allow nesting inside of the instance") defaults to `false` for containers.
  - `security.idmap.isolated` (a unique idmap per instance), `security.idmap.size` and `security.idmap.base`.
  - Syscall intercepts: `security.syscalls.intercept.sysinfo`, `.mknod`, `.mount` (with `.mount.allowed`, `.mount.shift`, `.mount.fuse`), `.setxattr`, `.bpf` and `.bpf.devices`.
  - `boot.autostart` restores the last state when unset.
  - Source: [Incus instance options](https://linuxcontainers.org/incus/docs/main/reference/instance_options/)
- **Docker inside Incus/LXD:**
  - Set `security.nesting=true` to run Docker inside an Incus container — [Incus FAQ](https://linuxcontainers.org/incus/docs/main/faq/)
  - Also enable the `mknod` and `setxattr` intercepts for Docker's OverlayFS driver — [LXD FAQ](https://documentation.ubuntu.com/lxd/latest/faq); [Incus syscall interception](https://sources.debian.org/src/incus/6.0.6-2/doc/syscall-interception.md)
  - Community results with this recipe are mixed — [discuss.linuxcontainers.org](https://discuss.linuxcontainers.org/t/whos-got-docker-working-in-an-incus-lxc/23947)
- **LXCFS:**
  - It makes `/proc/cpuinfo`, `/proc/diskstats`, `/proc/meminfo`, `/proc/stat`, `/proc/swaps`, `/proc/uptime`, `/proc/slabinfo`, `/proc/pressure/{io,cpu,memory}` and `/sys/devices/system/cpu/online` container-aware.
  - It is used with Docker by bind-mounting each file, e.g. `-v /var/lib/lxcfs/proc/meminfo:/proc/meminfo:rw`, and the folder `-v /var/lib/lxcfs/sys/devices/system/cpu:/sys/devices/system/cpu:rw`. It is started as `lxcfs /var/lib/lxcfs`.
  - Upgrades reload with SIGUSR1 rather than restarting, because a restart would leave containers "with broken fuse mounts".
  - `/proc/uptime` shows "how long the container is running".
  - Swap needs `swapaccount=1`; `-u` zeroes swap fields.
  - Source: [lxc/lxcfs](https://github.com/lxc/lxcfs)
- **LXCFS limits:**
  - `--enable-cfs` virtualizes CPU from shares and quota — [lxcfs man page](https://dyn.manpages.debian.org/testing/lxcfs/lxcfs.1); [LKML RFD 2021](https://lkml.iu.edu/2107.2/07382.html)
  - Combining a cpuset with a CFS quota can make LXCFS show 1 core — [discuss.linuxcontainers.org](https://discuss.linuxcontainers.org/t/using-limits-cpu-allowance-will-reduce-the-amount-of-cores-to-1/5499)
  - busybox `free` uses `sysinfo()` and bypasses LXCFS. LXD fixes that with `security.syscalls.intercept.sysinfo` — [discuss.linuxcontainers.org](https://discuss.linuxcontainers.org/t/busybox-free-inside-container/4941)
  - `Shmem` in `/proc/meminfo` still shows the host's value under LXCFS — [lxc-users](https://groups.google.com/a/lists.linuxcontainers.org/g/lxc-users/c/ZoHNZUpUWGs)
- "Docker/Podman does not provide any substitutes for /proc/ files" — [Zabbix ZBX-12164](https://support.zabbix.com/si/jira.issueviews:issue-html/ZBX-12164/ZBX-12164.html). systemd-nspawn guests also see total host memory instead of `MemoryMax` — [systemd-devel 2023](https://lists.freedesktop.org/archives/systemd-devel/2023-August/049345.html)
- Sysbox "virtualizes portions of procfs & sysfs inside the container" — [nestybox/sysbox](https://github.com/nestybox/sysbox)

### Inferences
- **LXCFS for Meshly (optional; not tested with Podman here).**
  - Host: install `lxcfs` (Ubuntu/Debian package; WSL has systemd, so it runs as a service) and start it with `--enable-cfs` where the version supports it.
  - Per VPS, add read-only binds for each virtualized file:
    `-v /var/lib/lxcfs/proc/cpuinfo:/proc/cpuinfo:ro -v /var/lib/lxcfs/proc/meminfo:/proc/meminfo:ro -v /var/lib/lxcfs/proc/stat:/proc/stat:ro -v /var/lib/lxcfs/proc/uptime:/proc/uptime:ro -v /var/lib/lxcfs/proc/diskstats:/proc/diskstats:ro -v /var/lib/lxcfs/proc/swaps:/proc/swaps:ro -v /var/lib/lxcfs/sys/devices/system/cpu:/sys/devices/system/cpu:ro`
  - Only bind the files that exist under `/var/lib/lxcfs`.
  - It fixes `free` (procps reads meminfo), `top`, `htop`, `uptime` and tools that read `/proc/cpuinfo`.
  - It does **not** fix `nproc`, `os.availableParallelism()` or other users of `sched_getaffinity` unless Meshly also sets `--cpuset-cpus`. That pins cores, which competes with the owner's work on a laptop.
  - A crashed or restarted lxcfs breaks every running VPS's `/proc` reads until the VPS restarts. The agent would need a health check.
  - Value: medium. It is cosmetic for most apps but matters for tools that size themselves from `/proc/meminfo` (JVMs read cgroups; many Node and Python tools don't).
- Incus itself is not a drop-in for Meshly: it is a daemon with its own storage and image model. Its options are the checklist of what a "VPS-like" container needs.

### Gaps
- How LXCFS picks the memory limit for processes in systemd sub-cgroups (e.g. `/system.slice/nginx.service` inside the VPS cgroup) was not verified. It likely walks up to the nearest limit, but this needs a test.
- No test of LXCFS with `--userns` plus idmap Podman containers.

## 5. Docker or Podman inside the VPS: can a rootful Podman system container with user namespaces run Docker, and is Sysbox usable (with Podman, in 2026)?

### Takeaway
**Yes, Docker runs inside a Meshly VPS, but only with a user namespace plus 5 extra capabilities and a writable `/proc/sys`** (verified step by step).

With today's flags `docker.service` fails. Each missing piece shows up in turn:
1. capabilities: `SYS_ADMIN,NET_ADMIN,NET_RAW,MKNOD`, and **`AUDIT_WRITE`** because Docker's own default set includes it;
2. `--sysctl net.ipv4.ip_forward=1`;
3. `--security-opt unmask=/proc/sys`, so Docker can set IPv6 sysctls in nested network namespaces.

With all three, `docker run` works, and the nested root is still the VPS's unprivileged mapped root. Published ports and Docker restart policies across a VPS reboot were not verified, because WSL hung mid-test.

Sysbox is alive (v0.7.2, 23 Nov) but has no Podman support and no WSL or Debian 12 hosts in its list, so it is **not usable** for Meshly.

### Cited Findings
- **Docker inside [T2/T3/T5].** Ubuntu `docker.io 29.1.3-0ubuntu3~24.04.2`, `containerd 2.2.1`, `runc 1.3.4`, guest with `--uidmap 0:800000:65536 … --rootfs <dir>:idmap`, Meshly's limits and `no-new-privileges`:
  - **e1 (today's flags):** `docker.service: failed`.
  - **e2 (`--cap-add SYS_ADMIN,NET_ADMIN,NET_RAW,MKNOD --sysctl net.ipv4.ip_forward=1`):** dockerd is `active` (storage `overlayfs` via the containerd snapshotter, cgroup driver `systemd`, cgroup v2). But `docker run` fails: `runc create failed: … unable to apply caps: can't apply capabilities: operation not permitted`.
  - **e3 (e2 plus `--security-opt unmask=ALL --device /dev/fuse`):** the same caps error.
  - **E4 (e2 plus `AUDIT_WRITE`):** the caps error is gone, but networking fails: `failed to set up container networking: … failed to configure ipv6: failed to disable IPv6 on container's interface eth0`. `/proc/sys` is read-only by default.
  - **E5 (E4 plus `--security-opt unmask=/proc/sys`):** `docker run --rm busybox` prints `hello-from-nested`. The nested process's `uid_map` is `0 800000 65536`, the VPS's own mapping, so it has no extra privilege.
  - **The rest of T5 did not finish.** The next steps were a published port (`docker run -d -p 8080:80 busybox httpd`), host-wide sysctl writes, and a `--restart unless-stopped` container across a VPS reboot. During them the whole WSL VM stopped answering (`wsl.exe`: `Wsl/Service/HCS_E_CONNECTION_TIMEOUT`). At that moment Windows had **847 MB free of 16 GB** and the `vmmemWSL` working set was trimmed to 368 MB. Those three checks are **unverified**.
  - In E4, a `--restart unless-stopped` container that had never started stayed `created` after a VPS reboot, while `docker.service` came back `active`. That shows only that dockerd restarts with the VPS.
- **Nested building blocks [T1]** (default capabilities plus NNP, user namespace on, kernel 6.18, crun 1.21):
  - `unshare -U -r id` works (nested userns).
  - Overlayfs mounts inside a nested userns work, and so does a new procfs in a nested pid plus user namespace.
  - `/dev/fuse` is absent by default.
  - Inside the VPS, `/sys/fs/cgroup` lists all controllers (`subtree_control: memory pids` after systemd), and `mkdir` there works (delegation works).
  - Podman's masks under `/proc`: acpi, kcore, keys, latency_stats, scsi, timer_list, interrupts; read-only: bus, fs, irq, sys, sysrq-trigger [T2].
- Podman's default masked paths are `/proc/acpi, /proc/kcore, /proc/keys, /proc/latency_stats, /proc/sched_debug, /proc/scsi, /proc/timer_list, /proc/timer_stats, /sys/firmware, /sys/fs/selinux, /sys/devices/virtual/powercap`, and its read-only paths are `/proc/asound, /proc/bus, /proc/fs, /proc/irq, /proc/sys, /proc/sysrq-trigger, /sys/fs/cgroup`. `unmask=ALL` "unmasks all the paths that are masked or made read-only". `--sysctl` allows `net.*` per network namespace (not with `--network=host`) — [podman-run](https://docs.podman.io/en/latest/markdown/podman-run.1.html)
- **Red Hat's Podman-in-Podman recipes** (July 2021, Podman 3.2):
  - Rootful inside rootful: `--cap-add=sys_admin,mknod --device=/dev/fuse --security-opt label=disable` (CAP_SYS_ADMIN "to mount the required file systems").
  - Rootless inside rootful: `--user podman --security-opt label=disable --security-opt unmask=ALL --device /dev/fuse`.
  - It uses fuse-overlayfs because "overlay over overlay is often denied".
  - Source: [Red Hat blog](https://www.redhat.com/en/blog/podman-inside-container)
- Rootless Docker needs the setuid `newuidmap` and `newgidmap` — [Docker rootless docs](https://docs.docker.com/engine/security/rootless/). Under `no-new-privileges`, setuid binaries don't work. **Verified [T3]:** `sudo` as a normal user fails with *"The "no new privileges" flag is set, which prevents sudo from running as root"*, and `crontab -l` as a user fails with `fopen: Permission denied`. Both work without the flag.
- **Ubuntu 24.04's AppArmor restriction** (`kernel.apparmor_restrict_unprivileged_userns=1`):
  - It blocked rootless Podman inside Incus containers (`userns_create` denied, "failed to find unprivileged_userns profile") — [discuss.linuxcontainers.org](https://discuss.linuxcontainers.org/t/error-with-rootless-podman/24250/9); [apparmor list, Jan 2026](https://lists.ubuntu.com/archives/apparmor/2026-January/013959.html)
  - Setting the sysctl to 0 is the common, host-wide workaround — [Docker forums](https://forums.docker.com/t/cannot-get-docker-desktop-to-run-on-ubuntu-24-04/141004/35); see also [Ubuntu discourse](https://discourse.ubuntu.com/t/understanding-apparmor-user-namespace-restriction/58007)
- **Sysbox status:**
  - Docker sponsors it, but it is "community open-source" with "best effort" support, and Sysbox Enterprise is deprecated. It runs "systemd, Docker, Kubernetes, K3s, buildx" inside without privileged mode, uses "Linux user-namespace on all containers", and virtualizes parts of procfs and sysfs. Its README never mentions Podman — [nestybox/sysbox](https://github.com/nestybox/sysbox)
  - Releases: v0.7.2 (23 Nov; device passthrough plus sysfs fixes), v0.7.1 (31 Jul; Ubuntu 24.04 support), v0.7.0 (02 Jun; runc CVE-2025-31133/52565/52881 ports), v0.6.7 (09 May), v0.6.6 (04 Jan). No release note mentions Podman — [sysbox releases](https://github.com/nestybox/sysbox/releases)
  - The page shows no years. The runc CVEs were disclosed in November 2025, and earlier notes dated v0.7.0 to 2026-06-02 ([ecosyste.ms](https://repos.ecosyste.ms/hosts/GitHub/repositories/nestybox/sysbox)), so **v0.7.2 is most likely 23 Nov 2026** (inferred).
  - Supported hosts: Ubuntu 18.04–24.04 (24.04 needs kernel 6.8+), Debian 10/11 only, Fedora 34–37, Amazon Linux 2 and 2023 (kernel 6.1+, partly work in progress). Shiftfs is unneeded on kernel ≥5.19. WSL2 is not listed — [distro-compat.md](https://github.com/nestybox/sysbox/blob/master/docs/distro-compat.md)
  - Sysbox pods list "Podman (WIP)" only as a workload *inside* — [sysbox-pods-preview](https://github.com/anyfiddle/sysbox-pods-preview). Docker-in-Podman nesting problems were tracked upstream as a Docker or Sysbox matter — [podman#4131](https://github.com/containers/podman/issues/4131)

### Inferences
- **Offer "Docker inside" as an opt-in VPS setting, only on hosts where the user namespace is active.** Flags to add:
  `--cap-add SYS_ADMIN,NET_ADMIN,NET_RAW,MKNOD,AUDIT_WRITE --sysctl net.ipv4.ip_forward=1 --security-opt unmask=/proc/sys`
  - With a user namespace these capabilities only act on the VPS's own namespaces, which systemd's doc endorses for `CAP_SYS_ADMIN`.
  - Without one, `SYS_ADMIN` plus a writable `/proc/sys` is close to root on the host: a container can write host-wide sysctls such as `kernel.core_pattern`. **Never** enable it without a user namespace.
- `AUDIT_WRITE` conflicts with systemd's advice not to pass audit capabilities. Inside a user namespace, writing audit records needs the capability in the initial namespace, so it should be inert. It is needed only because runc copies Docker's default set. The alternative is `"default-capabilities"` trimming in Docker's `daemon.json` (not verified).
- Native overlayfs worked in nested user namespaces, so `/dev/fuse` and fuse-overlayfs are not needed on 6.x kernels. Keep `--device /dev/fuse` off unless users ask for `rootless podman` or sshfs.
- Nested images live on the VPS's 10–40 GB disk and make the S3 write log busier (every layer pulled is written). Warn users, or count it against their disk.
- Rootless Docker or Podman inside the VPS also needs `no-new-privileges` dropped (for `newuidmap`). On AppArmor Ubuntu hosts it may hit the userns restriction (not tested).

### Gaps
- Not tested: AppArmor-enforcing Ubuntu servers (the `containers-default` profile vs `mount` and `userns`), SELinux hosts (`label=disable`?), Podman inside the VPS, and `--userns=auto` (versus explicit maps).
- **Unverified because WSL hung during T5:**
  - Published ports from nested containers (docker-proxy and DNAT inside the VPS network namespace).
  - Whether `unmask=/proc/sys` under a user namespace still refuses host-wide sysctls such as `kernel.core_pattern` and `kernel.sysrq`. Expected yes, because those files belong to the initial user namespace's root, but it is not shown.
  - Whether Docker `--restart unless-stopped` containers come back after a VPS reboot.
- Memory use of dockerd plus containerd inside a VPS was not measured. Nested Docker on a laptop with under 1 GB of free Windows RAM coincided with the WSL VM hanging (see T5 above). Cause and effect are not established.

## 6. Fallbacks if systemd isn't possible: cloud-init NoCloud, a "startup commands" box, `/etc/rc.local`, s6/supervisord/tini, and what a minimal "Meshly init" should do

### Takeaway
Keep a non-systemd mode for disks without systemd, cgroup v1 hosts, and failed conversions. Keep catatonit as PID 1 (`--init`) and replace the endless sleep with a small **Meshly init** script that does the following on every boot:
1. clears stale state (`/run/*.pid`, cron's reboot marker);
2. runs `/etc/rc.local` and `/etc/meshly/boot.d/*`;
3. starts `cron` (so `@reboot` jobs run) and `sshd` if installed;
4. runs `/etc/meshly/stop.d/*` on SIGTERM.

A "startup commands" box should follow **GCP semantics (every boot)**, because that is what "start my app after a move" needs. Separately, a first-boot setup box can follow EC2 semantics (first boot only). cloud-init NoCloud can serve both later in systemd mode.

### Cited Findings
- **NoCloud data sources:**
  - Inline in `/etc/cloud/cloud.cfg.d/*.cfg` (`datasource: NoCloud: meta-data: … user-data: …`), `seedfrom: file:///path/`, or a vfat/iso9660 volume labelled `CIDATA`.
  - "Both `user-data` and `meta-data` must be present". `meta-data` must contain `instance-id`, which "is what is used to determine if this is 'first boot'".
  - Source: [cloud-init NoCloud](https://docs.cloud-init.io/en/latest/reference/datasources/nocloud.html)
  - The seed folders are `/var/lib/cloud/seed/nocloud` and `/var/lib/cloud/seed/nocloud-net` — [DataSourceNoCloud.py](https://sources.debian.org/src/cloud-init/25.3-2/cloudinit/sources/DataSourceNoCloud.py); [var-lib-cloud.txt](https://sources.debian.org/src/cloud-init/25.3-2/doc/var-lib-cloud.txt)
- **cloud-init module frequencies:**
  - Scripts Per Boot (`scripts/per-boot`): always.
  - Per Instance: once-per-instance. Per Once: once.
  - `bootcmd` ("early in the boot process"): always.
  - `runcmd` ("`rc.local`-like time-frame"): once-per-instance.
  - Source: [cloud-init modules](https://docs.cloud-init.io/en/latest/reference/modules.html)
- **EC2 user data:** "user data scripts and cloud-init directives run only during the boot cycle when you first launch an instance". Per-boot runs need a config change — [AWS user data](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/user-data.html); [AWS knowledge center](https://repost.aws/knowledge-center/execute-user-data-ec2)
- **GCP:** the Linux guest agent runs `startup-script` "during each boot after the initial boot" (and on the initial boot) — [GCP startup scripts](https://docs.cloud.google.com/compute/docs/instances/startup-scripts/linux)
- Podman's `--init` "forwards signals and reaps processes" and nothing more — [podman-run](https://docs.podman.io/en/latest/markdown/podman-run.1.html)
- **[T1]** In systemd mode `/run` is a fresh tmpfs, so the `@reboot` cron job ran on every container start (twice in two boots).

### Inferences
- **Meshly init (legacy mode).** The command replaces `vpsInit`; keep `--init`.
  ```
  /bin/sh -c '
    log=/var/log/meshly-boot.log; echo "boot $(date -Is)" >>$log
    rm -f /run/*.pid /var/run/*.pid /run/crond.reboot /var/run/crond.reboot   # /run is on the disk in this mode
    [ -x /etc/rc.local ] && /etc/rc.local >>$log 2>&1
    for f in /etc/meshly/boot.d/* /var/lib/cloud/scripts/per-boot/*; do [ -x "$f" ] && "$f" >>$log 2>&1; done
    command -v cron >/dev/null && cron                      # runs @reboot jobs and crontabs
    [ -x /usr/sbin/sshd ] && mkdir -p /run/sshd && /usr/sbin/sshd
    trap "for f in /etc/meshly/stop.d/*; do [ -x \"\$f\" ] && \"\$f\"; done; exit 0" TERM INT
    while :; do sleep 86400 & wait $!; done'
  ```
  - Without `--systemd`, `/run` and `/tmp` live on the VPS disk. Stale PID files and Debian cron's reboot marker (`/run/crond.reboot`) survive a crash or move, which can stop daemons from starting or `@reboot` jobs from running. The marker behaviour is from memory of Debian's cron patch and was **not verified**; clearing these files in the script is cheap.
- **Startup-commands box:** the control plane stores the script. The agent writes it into `<mnt>/etc/meshly/boot.d/50-user` **before** `podman start` (the disk is mounted on the host then). It runs every boot in both modes. In systemd mode, ship a `meshly-boot.service` unit (`After=network-online.target`, `Type=oneshot`, `ExecStart=/bin/sh -c 'for f in /etc/meshly/boot.d/*; do [ -x "$f" ] && "$f"; done'`).
- **cloud-init (later, systemd mode only):** add `cloud-init` to the image. The agent writes `<mnt>/var/lib/cloud/seed/nocloud/{meta-data,user-data}` with `instance-id: <vps-id>`.
  - Keep the ID the same across moves, so per-instance modules don't re-run.
  - Change it for a deliberate clone, so keys and IDs are regenerated.
- **tini, catatonit, s6 and supervisord** only reap or supervise what they are told to. Users would have to learn a Meshly-specific format. systemd units are what tutorials, `pm2 startup`, nginx, MySQL and Docker already produce, so the fallback is for edge cases only.

### Gaps
- DigitalOcean and Hetzner user-data semantics (first boot only, via cloud-init) were not fetched.
- Debian's `/run/crond.reboot` behaviour was not verified.

## 7. How EC2, DigitalOcean, Hetzner, Linode, Fly.io Machines, Railway and Render bring workloads back after a host failure, and what users therefore expect

### Takeaway
VPS providers treat host failure as **an unplanned reboot of the same disk on other hardware**. RAM and uptime are lost; IP addresses, disk and the instance identity are kept, and whatever the OS starts at boot comes back. EC2 documents this precisely, Linode automates it with Lassie, and DigitalOcean and Hetzner do it on a best-effort basis.

App platforms (Fly, Railway, Render) restart the *process* under restart policies. Their disks are tied to a host (Fly) or cause brief downtime (Render).

Users of a "VPS like EC2" therefore expect enabled services to come back with no login. Meshly's S3 copy plus restart elsewhere already beats Fly's host-bound volumes. It just needs an init that starts things.

### Cited Findings
- **EC2 automatic recovery:**
  - AWS "will attempt to move your instance … to a different host", and it "will appear to the instance as an unplanned reboot".
  - Preserved: instance ID, public, private and Elastic IPs, metadata, placement group, EBS volumes, AZ. Lost: RAM, and instance store (CloudWatch recovery only). "uptime resets to zero".
  - Simplified automatic recovery is on by default for supported types. Health events are named `AWS_EC2_SIMPLIFIED_AUTO_RECOVERY_SUCCESS` and `…_FAILURE`.
  - Manual stop/start usually migrates the instance to new hardware and changes the public IPv4 (unless it is an EIP).
  - Source: [AWS EC2 instance recovery](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/ec2-instance-recover.html)
- **Linode Lassie (Shutdown Watchdog):**
  - It boots a Linode that powers off unexpectedly, "up to 5 times within a 15 minute period" — [Akamai docs](https://techdocs.akamai.com/cloud-computing/docs/recover-from-unexpected-shutdowns-with-lassie)
  - A shell `reboot` or `halt` looks unexpected, so it boots again. After a host power failure the Linode is started again ("Host initiated restart") — [Linode community](https://www.linode.com/community/questions/17657/why-did-lassie-reboot-my-linode)
- **DigitalOcean:**
  - Live migration moves running Droplets for planned work — [DO docs](https://docs.digitalocean.com/products/droplets/resources/live-migration)
  - On hypervisor failure, a community answer says DO "automatically attempt[s] to recover the Droplet by restarting it on healthy hardware", but this is not an official statement — [DO community](https://www.digitalocean.com/community/questions/hypervisor-droplet-stanby-node)
  - In a 2024 SFO2 incident Droplets were not restarted automatically — [DO community](https://www.digitalocean.com/community/questions/sfo-blues-why-were-droplets-not-restarted-automatically?answer=35109)
- **Hetzner Cloud:**
  - No official automatic-restart promise was found. 2018 user reports conflict — [LowEndTalk](https://www.lowendtalk.com/discussion/145328/hetzner-cloud-very-unstable)
  - The SLA counts a server available when the host works and the instance was started — [Hetzner cloud SLA (de)](https://www.hetzner.com/de/legal/cloud-server/)
- **Fly Machines:**
  - Restart policies are `no`, `always` and `on-failure` ("up to `max_retries` (default 10) times within a 5-minute window"). The default is `on-fail` for `fly launch`/`deploy` and `always` for `fly m run` — [Fly docs](https://docs.fly.io/machines/guides-examples/machine-restart-policy)
  - Volumes are tied to one host: "if the server cannot be restarted, the data is gone" unless a snapshot is restored — [Fly community](https://community.fly.io/t/volumes-disappeared-after-hardware-failure/19849)
  - Fly "strongly recommend[s] redundancy" — [Fly docs: host unavailable](https://fly.io/docs/apps/trouble-host-unavailable/)
- **Railway:** the default restart policy is "On Failure", capped at 10 restarts. "Always" is not available on the free plan — [Railway docs](https://docs.railway.com/deployments/restart-policy)
- **Render:**
  - A persistent disk prevents zero-downtime deploys ("Render stops the existing instance before bringing up the new instance") — [Render disks](https://render.com/docs/disks)
  - Disk-backed services need brief maintenance downtime — [Render maintenance](https://render.com/docs/platform-maintenance)
  - When moved, "the systems detach the disk from the source host and attach it to the target host" — [Render RCA 2024-03-26](https://render.com/blog/root-cause-analysis-extended-service-disruption-3-26-24)

### Inferences
- Meshly's "offline more than 5 minutes, then restore the newest copy elsewhere" is EC2 auto recovery with a crash-consistent disk: up to about 2 s of writes can be lost, like a power cut. The user-facing promise should match AWS's wording: "an unplanned reboot on another machine; memory and running processes are lost; your disk, IP name and boot services come back".
- Show an event like AWS Health's: "Recovered on another machine at 14:02 (unplanned reboot)". Also list failed units after the move (section 8).
- Meshly's current behaviour (any non-running VPS that should be On is started again) already matches Lassie, including "poweroff inside comes back". Document it, or use the exit-code split from section 1.

### Gaps
- No official DigitalOcean or Hetzner documentation on automatic restart after a host failure was found; only community reports.

## 8. Recommendation for Meshly's agent: exact flags and failure modes

### Takeaway
**Boot every VPS with real systemd as PID 1 on cgroup-v2 hosts. Keep a "Meshly init" legacy mode for everything else.** Four changes:
1. **Image:** ship the VPS images with systemd and an empty machine-id.
2. **Container:** change `create()` to `--systemd=always … /sbin/init` with no `--init`; cap `/tmp`; put the journal on the disk; give each boot its own boot ID; add `CAP_SYS_BOOT`; drop `no-new-privileges` for VPSs.
3. **Stop time:** raise the stop timeout to 30 s.
4. **Hosts:** make the installer add a `containers` subuid/subgid range so user namespaces (and later Docker-inside) are available.

Every flag below was exercised in T1–T5, except `--userns=auto` itself and LXCFS.

### Cited Findings
- All flags and behaviours here are verified in sections 1–5 [T1–T5]:
  - Systemd mode with `--rootfs` and `:idmap`.
  - `--tmpfs /tmp:…size=` and `-v <mnt>/var/log/journal:/var/log/journal` (no `:idmap` under a user namespace).
  - The boot_id bind.
  - `SYS_BOOT` giving exit codes 129 and 130.
  - `no-new-privileges` breaking `sudo` and user crontabs.
  - The Docker-inside recipe.
- The agent restarts any VPS that should be On and isn't running (`internal/agent/vps.go:424-446`) and stops with `-t 10` (`vps.go:741-759`).
- `--userns=auto` needs `containers` in `/etc/subuid` and `/etc/subgid` — [podman-run](https://docs.podman.io/en/latest/markdown/podman-run.1.html)
- Podman 6 and systemd ≥256/258 drop cgroup v1 — [Linuxiac Podman 6](https://linuxiac.com/podman-6-0-lands-with-breaking-changes-amd-gpus-support/); [LWN](https://lwn.net/Articles/1038458/)

### Inferences
**A. Host probe (once at agent start; reported to the control plane):**
- `stat -fc %T /sys/fs/cgroup` = `cgroup2fs` means systemd mode is allowed. Anything else means legacy mode only, and the scheduler must not move systemd-mode VPSs there.
- A user namespace is available if `/etc/subuid` and `/etc/subgid` have a `containers:` line. The installer should add one, for example `containers:2147483647:2147483648`, the range used in Podman's examples (not re-verified this session).
- Treat Podman ≥4.4 (`--rootfs …:idmap`) with crun as the baseline (a version guess). The current fallback loop (retry without userns) stays.

**B. Per-disk boot mode:** systemd mode if `<mnt>/usr/lib/systemd/systemd` exists and `/sbin/init` resolves, inside `<mnt>`, to it. Otherwise legacy mode. New disks come from the systemd images, so they are systemd mode.

**C. Systemd-mode create** (Go args; the order matters only in that `--rootfs` comes last before the command):
```
podman create --name fyp-vps-<id> --hostname <name> \
  --label fyp.vps=<id> --label fyp.vpsmachine=<machine> --label fyp.vpsgen=<gen> \
  --systemd=always -e container=podman \
  --cpus <c> --memory <m>m --memory-swap <m>m --pids-limit 4096 \
  --cpu-shares 2 --oom-score-adj 1000 \
  --cap-add SYS_BOOT \
  --tmpfs /tmp:rw,nosuid,nodev,mode=1777,size=<clamp(m/4, 64, 1024)>m \
  -v <mnt>/var/log/journal:/var/log/journal \
  -v <agent-state>/vps-<id>/boot_id:/proc/sys/kernel/random/boot_id:ro \
  -e PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin -e HOME=/root \
  --network fyp-vpsnet-<id> \
  [--userns=auto:size=65536 --rootfs <mnt>:idmap   |   --rootfs <mnt>] \
  /sbin/init
```
- Rewrite the `boot_id` file with a fresh UUID (`/proc/sys/kernel/random/uuid`) before **every** `podman start` and `podman restart`.
- `mkdir -p <mnt>/var/log/journal` before the first start.
- `-e container=podman` is inferred, not tested.

**D. Optional additions:**
- **Docker inside (user namespace only):** `--cap-add SYS_ADMIN,NET_ADMIN,NET_RAW,MKNOD,AUDIT_WRITE --sysctl net.ipv4.ip_forward=1 --security-opt unmask=/proc/sys`.
- **`ufw`/`iptables` inside:** `--cap-add NET_ADMIN,NET_RAW`. This is namespaced, so it is safe with a user namespace. It is weaker without one (inferred).
- **LXCFS:** the binds from section 4.

**E. Lifecycle changes:**
- `stop` and `restart`: `-t 30` instead of `-t 10`. The image drop-in `DefaultTimeoutStopSec=20s` lets systemd finish before Podman's SIGKILL. systemd's built-in default is 90 s (systemd docs, not fetched).
- **On container exit**, read `podman inspect --format '{{.State.ExitCode}}'`:
  - **129:** the guest ran `reboot`; start it again at once.
  - **130:** the guest ran `poweroff`. Either start it again (Lassie-style; current behaviour) or set desired power Off in the control plane. Pick one and document it.
  - **Anything else** (0, 137 for an OOM kill of PID 1, …): start it again with the existing `mayTry` backoff.
- **After each start**, run `podman exec fyp-vps-<id> systemctl is-system-running --wait` with a 60 s timeout:
  - `running`: OK.
  - `degraded`: collect `systemctl --failed --plain --no-legend` and show it ("after moving to another machine, myapp.service failed to start").
- **Write files into `<mnt>` only while the VPS is stopped** (SSH keys, startup scripts, cloud-init seed, boot-mode flag). While it runs, the rootfs folder has Podman's idmapped overmount (T3).
- **Move:** keep `/etc/machine-id`, SSH host keys and the cloud-init `instance-id`. **Clone:** truncate `/etc/machine-id`, delete `/etc/ssh/ssh_host_*`, and use a new `instance-id`.
- **Drop `--security-opt no-new-privileges` for VPSs**; keep it for app containers in `runtime.go`. It breaks `sudo` and user crontabs (T3) and rootless tools. It adds little, since the VPS owner is root inside anyway, and the host boundary comes from the user namespace, capabilities and seccomp.

**F. Legacy-mode create:** today's command with the Meshly init script from section 6 replacing `vpsInit` (keep `--init`).

**G. Failure modes to design for:**
1. **cgroup v1 or hybrid host, or Podman 6 refusing to run:** no systemd mode there. Never place or move a systemd VPS onto such a host.
2. **No subuid range:** `--userns=auto` fails (as on this PC). VPS root becomes host root with 11 capabilities, there is no idmap, and Docker-inside must stay disabled.
3. **RAM-backed tmpfs:** `/tmp`, `/run` and the journal count against `--memory`, and filling them triggers OOM. Mitigate with the capped `/tmp`, the disk journal and the journald drop-in (`SystemMaxUse=200M`, `RuntimeMaxUse=32M`). `/run` stays uncapped; Podman notes that mounting over `/run` breaks `--init`, and overriding it was not tested.
4. **SIGKILL at the stop timeout:** a killed shutdown leaves databases to crash-recover at the next boot, so use the longer timeout.
5. **Crash-consistent restore after a host loss:** up to about 2 s of writes lost, then ext4 journal replay. Apps that need a clean stop recover as after a power cut, so tell users.
6. **Things that cannot work in a Podman VPS:**
   - snapd and snaps (certbot via snap, so suggest apt or pip).
   - udev, kernel modules, `swapon`, audit.
   - Sysctls outside `net.*` (`/proc/sys` is read-only, e.g. `vm.max_map_count` for Elasticsearch, `vm.overcommit_memory` for Redis).
   - Setting the clock (the host's clock is used).
   - `ufw` and `iptables` without `NET_ADMIN`.
   - Document these in the VPS help.
7. **Converted disks start dormant services:** previously installed packages come up at the first systemd boot (verified with nginx), which can cause port clashes. Show the list first.
8. **Moves change the VPS's IP and bridge:** services bound to a fixed old IP break. Recommend `0.0.0.0` or hostnames (inferred).
9. **Shared boot ID:** without the `boot_id` bind, `journalctl -b -1` is useless after a reboot (T1/T3).
10. **lxcfs crash** (if adopted): every VPS's `/proc` reads fail until it restarts.
11. **Machine-id duplicates:** if an image ships a non-empty machine-id (T1), clones and every new VPS from that image share one ID.
12. **Ubuntu AppArmor or SELinux hosts:** possible denials for nested user namespaces (AppArmor) or cgroup writes (SELinux `container_manage_cgroup`). Test on one native Ubuntu 24.04 and one Fedora/RHEL-family server before rollout.
13. **WSL laptops short of Windows RAM:** the whole WSL VM can stop answering (`Wsl/Service/HCS_E_CONNECTION_TIMEOUT`), freezing every VPS and the agent on that laptop.
    - This happened on this PC on 2026-11-27 during the nested-Docker test, with 847 MB of 16 GB free on Windows.
    - About 30 minutes later the numbers were: 630 MB free, about 3 GB in "Memory Compression", and `vmmemWSL` (one VM shared by Ubuntu and Docker Desktop) at 4.9 GB committed but only 336 MB resident. Windows had paged most of the VM out.
    - The project's notes record the same hang before; the fix was `wsl --shutdown`.
    - On WSL hosts, owner-protection should watch **Windows** free memory (the desktop app can report it), not only WSL's `free`.
    - Nested Docker should be priced as heavy.
    - The control plane's 5-minute offline rule will then move the VPSs, which is correct.

### Gaps
- Not tested here: `--userns=auto` with a real subuid range, AppArmor and SELinux hosts, Podman with the systemd cgroup manager, the NBD-image rootfs, LXCFS, `-e container=podman`, `systemctl is-system-running --wait` inside a Podman container, and Debian 12.
- These should be the first CI and spike checks after the change.
