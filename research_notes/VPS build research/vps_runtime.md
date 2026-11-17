# Which runtime should run a Meshly VPS, and how to drive it from the Go agent

Researched 2026-11-15. Codebase context read first: `internal/agent/runtime.go` (the `Driver` interface: `List/Start(spec, hostPort, lowPriority)/Logs/LogsSince/Remove/Restart/Stats`, which Podman implements through the CLI), `internal/agent/reconciler.go`, `docs/decisions/0017-vps.md` (Shell tier = container on community machines, Full tier = microVM on KVM machines; the way in is a browser terminal and `ccloud ssh` carried over the agent's outgoing connection), and `docs/decisions/0004-podman-for-containers.md` (rootful Podman, no daemon, `--cpu-shares 2 --oom-score-adj 1000` for owner protection, and "WSL has no systemd for rootless setups").

Source convention: "[fetched]" means I read the page during this session. "(not re-fetched)" means the claim comes from well-known project docs that I did not re-read today; check it before quoting it as fact. Everything under "Inferences" is my reasoning, not something a source says.

---

## 1. Runtime options compared: KVM need, isolation, boot, overhead, disks, snapshots, networking, WSL2, licence, Go integration

### Takeaway
For the Full tier, **Cloud Hypervisor** fits a "real Ubuntu VPS" best. It boots the stock Ubuntu cloud image through firmware with a cloud-init seed disk, has a REST API over a unix socket, and supports snapshot/restore and live migration. It is under active release (v54.1, 11 Nov 2026). **Firecracker** is a strong second choice, but it needs a hand-built kernel and rootfs, and **its official Go SDK was archived on 10 Nov 2026**. For the Shell tier (no KVM), use a **Podman system container** first and add gVisor (`runsc`, systrap platform) as optional hardening. Kata, Sysbox and Incus are poor fits for a small team with a daemonless Podman agent.

### Cited Findings

**Firecracker**
- Latest releases: v1.18.0 (09 Nov) adds Nitro Sandboxes, which use `/dev/nitro_enclaves` instead of `/dev/kvm` through a new `PUT /enclave` API. v1.17.0 (10 Sep) adds official 6.18 guest kernels and lets x86_64 boot `bzImage` as well as ELF. v1.16.2 bumps the snapshot format, so 1.16.0/1.16.1 snapshots don't load and the reverse also holds. v1.16.0 lists host kernel support for 5.10, 6.1 and 6.18 — [Firecracker releases](https://github.com/firecracker-microvm/firecracker/releases) [fetched]
- Guest kernel: x86_64 supports uncompressed `vmlinux` and `bzImage`, and `vmlinux` is recommended because `bzImage` costs boot time and memory. Recommended configs are in `resources/guest_configs`, with supported guest versions 5.10, 5.10-no-acpi and 6.1 on that page. `./tools/devtool build_ci_artifacts kernels 6.1` builds them — [rootfs-and-kernel-setup.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/rootfs-and-kernel-setup.md) [fetched]
- Firecracker boots a kernel plus a rootfs. It has no firmware/UEFI path in these docs, and the getting-started guide asks for "an uncompressed Linux kernel binary, and an ext4 file system image (to use as rootfs)" — [getting-started.md](https://www.GitHub.com/firecracker-microvm/firecracker/blob/main/docs/getting-started.md) (via search snippet)
- Snapshots: Full snapshots hold all guest memory plus device state. Diff snapshots are a "developer preview". The API sequence is `PATCH /vm {"state":"Paused"}` → `PUT /snapshot/create {snapshot_type, snapshot_path, mem_file_path}` → `PATCH /vm {"state":"Resumed"}`, and `PUT /snapshot/load` is called before the VM is configured. **Disk backing files are not included in a snapshot** (they are fsynced), so the user must back them up. A snapshot can only be resumed "on identical software and hardware". Network connectivity after resume isn't guaranteed. Resuming the same snapshot twice duplicates random seeds and tokens. Firecracker trusts snapshot files, so you must add your own authentication — [snapshot-support.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md) [fetched]
- Go SDK: `firecracker-go-sdk` says "As of November 10 2026, this project is no longer maintained". It is archived because firecracker-containerd is being sunset, and needs Go ≥1.23. It had CNI support (requires CAP_SYS_ADMIN and CAP_NET_ADMIN) and a jailer and snapshot example — [firecracker-go-sdk](https://github.com/firecracker-microvm/firecracker-go-sdk) [fetched]
- Firecracker advertises boot to user space in about 125 ms and under 5 MiB memory overhead per microVM, is Apache-2.0, and ships a `jailer` that chroots, drops privileges and places the VMM in cgroups/namespaces — [Firecracker README](https://github.com/firecracker-microvm/firecracker) (not re-fetched)
- Block devices are virtio-blk on raw files. Net and block devices have built-in token-bucket rate limiters (`rx_rate_limiter`/`tx_rate_limiter`, and `rate_limiter` on drives) — [Firecracker API swagger](https://github.com/firecracker-microvm/firecracker/blob/main/src/firecracker/swagger/firecracker.yaml) (not re-fetched)

**Cloud Hypervisor**
- Latest: v54.1 (11 Nov) is a security point release for a virtio-pmem use-after-free (GHSA-3r3x-6hgg-2m38). v54.0 (14 Oct) brings n-2 live-migration compatibility, `vm.cancel-migration`, faster vCPU snapshot/restore, `memory_restore_mode=copyonwrite`, flat VMDK, offloads off by default, **nested virtualization disabled by default for guests**, and balloon statistics. v53.0 (12 Jul) adds an offloaded snapshot/restore daemon, userfaultfd postcopy, mTLS-encrypted migration, and QCOW2 and VHDX fixes — [CH releases](https://github.com/cloud-hypervisor/cloud-hypervisor/releases) [fetched]
- v48.0 shipped 12 Sep 2025 — [habr](https://habr.com/ru/post/947180). The project bans AI-generated contributions — [Techzine](https://techzine.eu/news/infrastructure/134597/cloud-hypervisor-prohibits-ai-generated-code-in-new-release)
- Boots the **stock Ubuntu 24.04 cloud image** with firmware: `qemu-img convert -p -f qcow2 -O raw noble-server-cloudimg-amd64.img cloudimg-amd64.raw`, then download `hypervisor-fw` (rust-hypervisor-firmware), then `./cloud-hypervisor --firmware ./hypervisor-fw --disk path=cloudimg-amd64.raw,image_type=raw path=/tmp/ubuntu-cloudinit.img,image_type=raw --cpus boot=4 --memory size=1024M --net "tap=,mac=12:34:56:78:90:ab,ip=192.168.249.1,mask=255.255.255.0"`. Networking uses `sudo setcap cap_net_admin+ep ./cloud-hypervisor`. Direct kernel boot is also supported (`--kernel vmlinux.bin --cmdline "console=hvc0 root=/dev/vda1 rw"`). Guests can be 64-bit Linux, Windows 11 or Windows Server 2025. **"The minimum supported host kernel version is 6.8."** — [CH README](https://github.com/cloud-hypervisor/cloud-hypervisor/blob/main/README.md) [fetched]
- API: a REST server on a unix socket (`--api-socket path=/tmp/cloud-hypervisor.sock`), driven as `curl --unix-socket … -X PUT http://localhost/api/v1/vm.boot`. It is OpenAPI 3.0, with the spec at `vmm/src/api/openapi/cloud-hypervisor.yaml`. `ch-remote` is the CLI client. D-Bus is optional (feature `dbus_api`) — [CH api.md](https://github.com/cloud-hypervisor/cloud-hypervisor/blob/main/docs/api.md) [fetched]. The full endpoint set (`vm.create`, `vm.boot`, `vm.shutdown`, `vm.pause`, `vm.resume`, `vm.snapshot`, `vm.restore`, `vm.resize`, `vm.add-disk`, `vm.add-net`, `vm.power-button`, `vmm.ping`, `vmm.shutdown`) is listed in the OpenAPI yaml (not re-fetched; api.md shows only a subset).
- Licence is Apache-2.0 OR BSD-3-Clause. Disk formats are raw, qcow2 and VHD/VHDX (v53 release notes mention QCOW2/VHDX fixes [fetched]), plus vhost-user-blk. `--net` and `--disk` accept `rate_limiter` / `bw_size`/`ops_size` options. A virtio-balloon with free-page reporting is available — [CH docs](https://github.com/cloud-hypervisor/cloud-hypervisor/tree/main/docs) (not re-fetched except where marked)

**QEMU (microvm machine type / q35)**
- passt connects to QEMU natively through QEMU's socket back-end (QEMU ≥7.2) and "doesn't require any security capabilities". libvirt supports passt natively — [passt about](https://passt.top/passt/about/) [fetched]
- Incus VMs are implemented with QEMU — [Incus instances](https://linuxcontainers.org/incus/docs/main/explanation/instances/) [fetched]
- QEMU's `microvm` machine type, QMP JSON control socket, qcow2 internal/external snapshots and GPL-2.0 licence — [QEMU microvm docs](https://www.qemu.org/docs/master/system/i386/microvm.html) (not re-fetched)

**Kata Containers**
- QEMU is the default hypervisor, and Cloud Hypervisor has its own config. The Go runtime is the default, with runtime-rs as the newer one — [Kata blog: Kata with Cloud Hypervisor](https://katacontainers.io/blog/kata-containers-with-cloud-hypervisor/), [hypervisors.md](https://github.com/kata-containers/kata-containers/blob/c64b07f98144/docs/hypervisors.md)
- Podman support is murky. Kata 3.2 Limitations says Podman is unsupported — [Limitations.md](https://github.com/kata-containers/kata-containers/blob/3.2.0/docs/Limitations.md). Red Hat has a KB on it — [Red Hat](https://access.redhat.com/node/7026003). passt ships a Podman+Kata contrib README — [passt contrib](https://passt.top/passt/tree/contrib/kata-containers/README.md). Kata needs KVM.

**gVisor**
- systrap has been the default platform since mid-2023. It uses seccomp `SECCOMP_RET_TRAP`, **needs no hardware virtualization**, and "is a better choice when running inside a VM, or on a machine without virtualization support". The KVM platform is best on bare metal. In nested VMs "the systrap platform will often provide better performance". ptrace "is no longer supported" — [gVisor platforms](https://gvisor.dev/docs/architecture_guide/platforms/) [fetched]; [systrap release blog](https://gvisor.dev/blog/2023/04/28/systrap-release/)
- The production guide recommends bare metal with KVM for best performance — [gVisor production guide](https://gvisor.dev/docs/user_guide/production)

**Incus / LXD**
- Incus offers three instance types. System containers ("full Linux distributions using a shared kernel", liblxc). Application containers, pulled from OCI registries with umoci and skopeo. VMs through QEMU, which ship a built-in agent for exec and file transfer and "support fewer features than containers" — [Incus instances](https://linuxcontainers.org/incus/docs/main/explanation/instances/) [fetched]
- Incus runs as a daemon (`incusd`), has a REST API and an official Go client (`github.com/lxc/incus/client`), and supports snapshots and `incus move` / `incus copy` between servers — [Incus docs](https://linuxcontainers.org/incus/docs/main/) (not re-fetched)

**Sysbox**
- The Sysbox-EE repo was archived on 7 Aug 2025 — [docker-archive/nestybox.sysbox-ee](https://github.com/docker-archive/nestybox.sysbox-ee). Community Sysbox, sponsored by Docker, released v0.7.0 with runc CVE-2025-31133/52881/52565 ports — [newreleases v0.7.0](https://newreleases.io/project/github/nestybox/sysbox/release/v0.7.0). Release dates conflict across trackers (v0.6.6 on 2025-01-04 versus v0.7.0 dated 2026-06-02) — [ecosyste.ms](https://repos.ecosyste.ms/hosts/GitHub/repositories/nestybox/sysbox). Sysbox targets Docker/containerd/CRI-O, not Podman (not re-fetched).

**Podman system container (`--systemd=always`)**
- `--systemd=always` "enforces the systemd mode". Podman mounts tmpfs on /run, /run/lock, /tmp and /var/lib/journal, mounts /sys/fs/cgroup writable on cgroup v2, sets the stop signal to SIGRTMIN+3, and sets `container_uuid`. `--oom-score-adj` accepts −1000 to 1000. pasta is the default network only for rootless containers — [podman-run](https://docs.podman.io/en/latest/markdown/podman-run.1.html) [fetched]

**Running inside WSL2**
- `.wslconfig` `[wsl2] nestedVirtualization` defaults to **`true`** (Windows 11 only). `loadDefaultKernelModules` loads `tun`, `ip_tables` and `br_netfilter` at boot, and `loadKernelModules` adds more. `networkingMode` defaults to NAT (or mirrored/consomme). `vmIdleTimeout` defaults to 60000 ms. `[boot] systemd=true` in wsl.conf enables systemd (default false). `isolateDistroCgroup` and cgroup v2 are the defaults. The docs page was updated 2026-10-16 — [MS Learn: wsl-config](https://learn.microsoft.com/en-us/windows/wsl/wsl-config) [fetched]
- The older KVM-in-WSL guide (2020, deprecated by its author for a 2022 update) builds kvm_intel and sets `options kvm-intel nested=1 enable_shadow_vmcs=1 enable_apicv=1 ept=1`. It needed hand-picked VMX CPU flags for QEMU, reports "significant performance improvements" after tuning, and warns to keep VM images inside the WSL ext4 filesystem rather than `/mnt/c` — [boxofcables.dev](https://boxofcables.dev/accelerated-kvm-guests-on-wsl-2/) [fetched]
- A WSL issue reports that vmx exposure to guests regressed on some Windows builds — [microsoft/WSL#40735](https://github.com/microsoft/WSL/issues/40735) (search snippet only)
- No published Firecracker-on-WSL2 or Cloud-Hypervisor-on-WSL2 benchmark turned up. Oracle's write-up on Firecracker in OCI VMs versus bare metal reports "modest overhead" in nested VMs and the best tail latency on bare metal — [Oracle blog](https://blogs.oracle.com/cloud-infrastructure/firecracker-oci-vm-vs-bm)

### Inferences
- **Comparison matrix** (combines the citations above with my judgement):

| Runtime | Needs KVM | Isolation | Boot (order of magnitude) | Real Ubuntu VPS feel | Snapshot | Go integration | Fit |
|---|---|---|---|---|---|---|---|
| Cloud Hypervisor | yes | hardware VM, Rust VMM, seccomp+Landlock | sub-second direct boot; a few seconds with firmware and cloud image | **yes**: stock cloud image, apt kernel updates, cloud-init | memory+device state; disk is yours to copy | small hand-written HTTP-over-unix client, or code generated from the OpenAPI yaml | **Full tier, first choice** |
| Firecracker | yes (or Nitro) | hardware VM, minimal device model, jailer | ~125 ms | partial: host-supplied kernel, hand-built rootfs, no firmware | good, but same hardware/software required; disk not included | SDK archived Nov 2026, so write your own client (the API is small) | runner-up; better for many short-lived sandboxes |
| QEMU microvm/q35 | yes for usable speed | hardware VM, large C device model | ~1 s+ | yes | rich (qcow2, QMP) | QMP (`digitalocean/go-qemu`) or libvirt | fallback if CH is missing on a distro |
| Kata | yes | VM per pod | ~1 s | no: container-shaped, ephemeral rootfs | weak | via Podman `--runtime` | skip |
| Incus | VMs yes, containers no | VM or LXC system container | seconds | yes | excellent, plus `incus move` | official Go client | strong product, but a second daemon breaks decision 0004 |
| gVisor runsc | no (systrap) | user-space kernel, strong for syscalls | ~containers | partial: systemd support is not documented | checkpoint/restore exists but is not VPS-grade | `podman --runtime runsc` | Shell-tier hardening |
| Podman `--systemd=always` | no | shared kernel (weak) | ~1 s | yes-ish: systemd, sshd, apt | `podman container checkpoint` (CRIU), commit/export | existing driver | **Shell tier, ship first** |
| Sysbox | no | userns-based, stronger than plain runc | ~containers | yes | no | Docker only | skip (stagnant, not Podman) |

- The CH host-kernel floor of 6.8 matters. Ubuntu 22.04 GA (5.15) fails it, while Ubuntu 24.04 (6.8) and the dev laptop's WSL 6.18 pass. The agent's KVM capability probe should also check the kernel version and fall back to the Shell tier below it.
- Firecracker's "identical software and hardware" restriction on snapshots, and the fact that neither VMM includes disks in snapshots, mean that "restart elsewhere from a disk copy" should be a **cold boot from a copied disk**, not a memory-snapshot restore. Treat memory snapshots as a same-host optimisation (fast stop/start) at most.
- Cloud Hypervisor v54 disabling nested virtualization for guests is good: tenants can't run KVM inside the VPS.

### Gaps
- No measured numbers for CH or Firecracker boot or IO under WSL2 nested virtualization on Intel or AMD. Meshly should benchmark on the dev laptop (fio inside the guest, plus `time` to SSH-ready).
- I did not confirm whether gVisor can run full systemd as PID 1 for a "system container" (historically limited). It needs a test.
- Not verified this session: the full CH OpenAPI endpoint list, CH rate-limiter syntax, and Firecracker's balloon free-page-reporting support.
- Whether AMD WSL2 hosts expose nested SVM reliably on current Windows 11 builds (the WSL issue above suggests regressions exist).

---

## 2. Guest image: OCI or cloud image to bootable disk, init, SSH keys and hostname, guest agent

### Takeaway
On Cloud Hypervisor, the simplest path is to **convert the official Ubuntu cloud image to raw, attach a NoCloud cloud-init seed disk** (SSH keys, hostname, user), and boot with `hypervisor-fw`. No custom kernel or rootfs build is needed, and the VPS can upgrade its own kernel. If Meshly wants OCI-based images (or Firecracker), build an ext4 rootfs from a Dockerfile that adds systemd, sshd and udev. Strip host keys and machine-id, and supply a host-side kernel.

### Cited Findings
- CH cloud-image recipe: `qemu-img convert` qcow2 to raw, `--firmware hypervisor-fw`, and a second raw disk made by `scripts/create-cloud-init.sh` as the cloud-init seed — [CH README](https://github.com/cloud-hypervisor/cloud-hypervisor/blob/main/README.md) [fetched]
- Firecracker rootfs recipe: `dd if=/dev/zero of=rootfs.ext4 bs=1M count=50; mkfs.ext4 rootfs.ext4`, mount it, copy `/bin /etc /lib /root /sbin /usr` out of a container with tar, and create `/dev /proc /run /sys /var`. "/sbin/init … must never exit", and a minimal init can be a single ELF binary. The CI rootfs is minimized Ubuntu 22.04 from `./tools/devtool build_ci_artifacts rootfs` — [rootfs-and-kernel-setup.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/rootfs-and-kernel-setup.md) [fetched]
- Dockerfile for a bootable Ubuntu 24.04 microVM rootfs: `apt-get install systemd systemd-sysv openssh-server sudo ca-certificates curl iproute2`, then `systemctl enable ssh` ("enable, don't start: no init runs during a build"), `rm -f /etc/ssh/ssh_host_*`, `: > /etc/machine-id`, and `rm -f /var/lib/dbus/machine-id /.dockerenv`. Without those removals "every VM anyone ever boots from it shares one identity". Ubuntu 24.04 uses `ssh.socket`. `systemctl is-system-running` reports `offline` under plain `docker run` — [iximiuz Labs, 2026-07-31](https://labs.iximiuz.com/tutorials/build-custom-rootfs-image-for-microvm-playgrounds-d1d0eba9) [fetched]
- Weaveworks Ignite boots OCI images on Firecracker, with base images built on Docker Hub images plus systemd and openssh — [weaveworks/ignite](https://github.com/weaveworks/ignite/blob/main/docs/usage.md) (search snippet). Ignite is archived (not re-fetched).
- Firecracker guest network can be set without iproute2 through the kernel arg `ip=172.16.0.2::172.16.0.1:255.255.255.252::eth0:off` — [network-setup.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/network-setup.md) [fetched]
- MMDS (Firecracker's metadata service) must be enabled on a network interface and configured before boot — [wener.me notes](https://wener.me/notes/os/virt/firecracker) (search snippet). See the [Firecracker MMDS docs](https://github.com/firecracker-microvm/firecracker/blob/main/docs/mmds/mmds-user-guide.md) (not re-fetched).

### Inferences
- **Recommended image pipeline (CH)**, my design:
  1. Agent downloads and caches `noble-server-cloudimg-amd64.img` once (verify SHA256SUMS), converts it to raw (or keeps qcow2 as a backing file), then per VPS runs `cp --sparse=always base.raw vps-<id>.raw` (or `cp --reflink=auto` on btrfs/xfs) and `truncate -s <N>G vps-<id>.raw`. cloud-init's growpart expands the root filesystem on first boot.
  2. Seed disk (NoCloud): write `meta-data` (`instance-id: <vps-id>`, `local-hostname: <name>`), `user-data` (`#cloud-config` with `users: [{name: ubuntu, ssh_authorized_keys: [...], sudo: ALL=(ALL) NOPASSWD:ALL}]`, `ssh_pwauth: false`, `package_update: false`) and optionally `network-config`. Build it as a vfat/iso9660 volume labelled `cidata` (`cloud-localds seed.img user-data meta-data` from `cloud-image-utils`, or `mkfs.vfat -n cidata` plus `mcopy`). That is pure file work from Go, and `cloud-localds` can be avoided by writing a FAT image with a Go library.
  3. Boot with `--firmware hypervisor-fw`. Each VPS gets fresh host keys and machine-id from cloud-init because the image is a cloud image.
- For the **Firecracker or OCI path**: `podman create ubuntu-vps:24.04` → `podman export` → `mkfs.ext4 -d <dir> -L root rootfs.ext4 <size>` (mkfs.ext4 `-d` populates from a directory without root mount; e2fsprogs ≥1.43). Use Firecracker's 6.1 guest config with virtio-blk and ext4 built in, and run systemd as init (boot time goes up but the "VPS" feel matters). Inject keys through MMDS plus a tiny first-boot unit, or through a NoCloud seed drive (cloud-init supports both).
- **Guest agent**: not needed for an MVP. SSH and cloud-init cover access and identity. For the browser terminal over the agent's outgoing tunnel, the host agent can dial the guest's sshd on its tap IP (or over virtio-vsock with `socat VSOCK-CONNECT`). A guest agent can come later for graceful shutdown and stats (`vm.power-button` / ACPI shutdown already handles shutdown).

### Gaps
- I did not fetch the exact `create-cloud-init.sh` contents or e2b's or fly's builder sources. e2b (Firecracker, Docker-to-ext4 template builder) and fly (init in Rust) are known approaches but were not verified this session.
- No source checked for whether `hypervisor-fw` versus CH's EDK2 `CLOUDHV.fd` is preferable for Ubuntu 24.04 kernels with Secure Boot shim. Test both.

---

## 3. Resource control and protecting the laptop owner

### Takeaway
Treat the VMM process like a container. Put each VM's VMM (and its passt or virtiofsd helpers, if any) in its own cgroup v2 with `cpu.weight=1`, `cpu.max` equal to vCPUs×100 ms, `memory.max` equal to guest RAM plus about 64–128 MiB, `memory.swap.max=0`, and `oom_score_adj=1000`. Size vCPUs and RAM in the VM config. Use the balloon with free-page reporting so idle guest RAM goes back to the owner. The disk quota is simply the fixed size of the disk file.

### Cited Findings
- Meshly's current owner-protection policy for containers is `--cpu-shares 2 --oom-score-adj 1000`, `--memory` equal to `--memory-swap`, and `--pids-limit 256` — `internal/agent/runtime.go` (repo code, read this session)
- Podman `--oom-score-adj` range is −1000 to 1000, and `--cpu-shares` defaults to 1024 — [podman-run](https://docs.podman.io/en/latest/markdown/podman-run.1.html) [fetched]
- WSL2 caps the whole WSL VM by default at 50% of Windows RAM and all logical processors, with 25% swap (`memory`, `processors`, `swap` in `.wslconfig`). `autoMemoryReclaim` defaults to `dropCache`. `isolateDistroCgroup` defaults to true and requires cgroup v2 — [MS Learn wsl-config](https://learn.microsoft.com/en-us/windows/wsl/wsl-config) [fetched]
- CH v54 adds balloon statistics (`vm.balloon-stats`, `ch-remote balloon-stats`) — [CH releases](https://github.com/cloud-hypervisor/cloud-hypervisor/releases), [CH api.md](https://github.com/cloud-hypervisor/cloud-hypervisor/blob/main/docs/api.md) [fetched]
- The Firecracker jailer runs the VMM in a chroot with its own uid/gid and cgroup settings (`--cgroup cpu.weight=…`, `--cgroup-version 2`) — [jailer.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/jailer.md) (not re-fetched)
- cgroup v2 `cpu.weight` is 1–10000 (default 100), `cpu.max` is "$MAX $PERIOD", and `memory.max`, `memory.swap.max` and `memory.oom.group` are the relevant memory knobs — [kernel cgroup-v2 docs](https://docs.kernel.org/admin-guide/cgroup-v2.html) (not re-fetched)

### Inferences
- **How to do it from Go without systemd** (WSL has no systemd by default, per decision 0004 and the MS docs default `systemd=false`):
  1. `mkdir /sys/fs/cgroup/meshly/vm-<id>` and make sure the parent's `cgroup.subtree_control` contains `+cpu +memory +pids +io`.
  2. Write `1` to `cpu.weight` (lowest; equivalent to `--cpu-shares 2`), write `"<vcpus*100000> 100000"` to `cpu.max`, write `<ram+overhead>` to `memory.max`, write `0` to `memory.swap.max` and `1` to `memory.oom.group`.
  3. Start the VMM with `exec.Cmd` and `SysProcAttr{UseCgroupFD: true, CgroupFD: fd}` (Go ≥1.22 supports clone-into-cgroup on Linux), so the process is born inside the cgroup with no race. Then write `/proc/<pid>/oom_score_adj` = 1000.
  4. If systemd is present (org servers), `systemd-run --scope -p CPUWeight=1 -p MemoryMax=… -p MemorySwapMax=0` is an equivalent one-liner.
- **OOM behaviour**: the guest sees a fixed RAM size and runs its own OOM killer inside. The host kills the whole VMM (the entire VPS) only if `memory.max` is hit. Keep the host overhead margin generous, because the VMM allocates guest RAM lazily but cannot give it back without a balloon or free-page reporting. This is the main difference from containers: an idle VM that once touched 2 GiB keeps holding it.
- **Disk quota**: the raw or qcow2 file size is the hard quota (sparse until written). Use `fallocate` or `truncate` and track `du` against the machine's donation limit. The `io` cgroup (`io.weight=1`, or `io.max` rbps/wbps) protects the owner's disk, though `io.max` needs the underlying block device major:minor. Inside WSL that is the ext4.vhdx device `/dev/sdX`.
- **vCPU over-commit**: set `--cpus boot=N` to at most the donated cores, and enforce via `cpu.max` so a busy guest can't exceed the donation even when the owner is idle (or allow bursting with only `cpu.weight=1`, which is Meshly's choice).

### Gaps
- No measured VMM memory overhead for CH with firmware boot under WSL2. Measure `memory.current` of the cgroup minus guest RAM in use.
- Not verified this session: whether Firecracker's balloon supports free-page reporting/hinting in v1.16–1.18.

---

## 4. Networking for a VM behind home NAT

### Takeaway
Simplest safe path from Go: **one tap per VM, a /30 per VM, and one Meshly-owned nftables table** that masquerades guest traffic out the host's default interface. It drops guest egress to TCP 25/465/587, RFC1918, CGNAT, link-local, the host itself and the metadata IP, and VM-to-VM traffic. Add the VMM's built-in rate limiter (or `tc`) for bandwidth. passt is an attractive rootless alternative for QEMU, but it is not documented for Cloud Hypervisor and has no egress filtering, so stick with tap plus nftables.

### Cited Findings
- Firecracker's reference setup: `ip tuntap add tap0 mode tap user $(id -u) group $(id -g)`, `ip addr add 172.16.0.1/30 dev tap0`, `ip link set tap0 up`, and `echo 1 > /proc/sys/net/ipv4/ip_forward`. nftables (recommended): `nft add rule firecracker postrouting ip saddr 172.16.0.2 oifname eth0 counter masquerade` and `nft add rule firecracker filter iifname tap0 oifname eth0 accept`. Use one /30 and tap per microVM in a shared table. The API is `PUT /network-interfaces/my_network0 {"host_dev_name":"tap0","guest_mac":"06:00:AC:10:00:02"}` — [network-setup.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/network-setup.md) [fetched]
- Cloud Hypervisor creates the tap itself when given `--net "tap=,mac=…,ip=192.168.249.1,mask=255.255.255.0"`, which needs `cap_net_admin` on the binary — [CH README](https://github.com/cloud-hypervisor/cloud-hypervisor/blob/main/README.md) [fetched]
- passt needs no root or capabilities, works with QEMU and libvirt natively and with Kata through an out-of-tree patch, and supports vhost-user. The page doesn't mention Cloud Hypervisor or egress filtering. It claims "4 to 50 times IPv4 TCP throughput of existing, conceptually similar solutions" — [passt about](https://passt.top/passt/about/) [fetched]
- WSL loads `tun`, `ip_tables` and `br_netfilter` by default. In NAT mode the WSL VM sits behind Windows NAT, and `firewall=true` lets Windows Firewall and Hyper-V rules filter WSL traffic — [MS Learn wsl-config](https://learn.microsoft.com/en-us/windows/wsl/wsl-config) [fetched]

### Inferences
- **A concrete nftables ruleset** the agent writes atomically with `nft -f -` (my design). Here `$WAN` is the host's default-route interface (`eth0` in WSL NAT mode), and VMs live in 10.213.0.0/16 with a /30 each:
  ```
  table inet meshly {
    set blocked4 { type ipv4_addr; flags interval; elements = { 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, 100.64.0.0/10, 169.254.0.0/16, 127.0.0.0/8, 224.0.0.0/4 } }
    chain forward { type filter hook forward priority 0; policy accept;
      iifname "mvm-*" ip daddr @blocked4 drop
      iifname "mvm-*" tcp dport { 25, 465, 587 } drop
      iifname "mvm-*" oifname "mvm-*" drop
      iifname "mvm-*" oifname $WAN accept
      oifname "mvm-*" ct state established,related accept
      oifname "mvm-*" drop }
    chain input { type filter hook input priority 0; policy accept;
      iifname "mvm-*" udp dport 53 accept          # if the host runs a DNS forwarder
      iifname "mvm-*" ct state established,related accept
      iifname "mvm-*" drop }                        # guest cannot reach host services
    chain postrouting { type nat hook postrouting priority 100;
      ip saddr 10.213.0.0/16 oifname $WAN masquerade } }
  ```
  The blocked set must leave out the VM subnet's own gateway for DNS, or the agent must run a forwarder. Give guests a public resolver (1.1.1.1) through cloud-init `network-config` to avoid exposing the host resolver. Inside WSL the "LAN" seen by the guest is the WSL NAT 172.x network and then the Windows host, so blocking RFC1918 covers both the WSL host network and the owner's home LAN.
- **Tap creation from Go**: use `github.com/vishvananda/netlink` (`netlink.LinkAdd(&netlink.Tuntap{Mode: netlink.TUNTAP_MODE_TAP, …})`, `AddrAdd`, `LinkSetUp`), or shell out to `ip`. Let the agent create the tap (the agent runs as root) and pass the name to CH (`--net tap=mvm-<id>,mac=…`), so CH itself needs no `cap_net_admin`. Name the tap `mvm-<shortid>` (15-character IFNAMSIZ limit).
- **Rate limit**: prefer the VMM's own limiter (Firecracker `rx_rate_limiter`/`tx_rate_limiter`, CH `--net …,rate_limiter_config`), since it needs no `tc` or `ifb` setup. Otherwise use `tc qdisc add dev mvm-x root tbf rate 20mbit burst 256k latency 50ms` (this is guest ingress, because traffic from host to tap is the guest's download) plus an ingress policer for the guest's upload.
- **The way in**: the agent proxies the browser terminal or `ccloud ssh` stream to `10.213.x.2:22` on the tap. No inbound port opens on the owner's router, which matches 0017.
- WSL `networkingMode=mirrored` would put guest egress directly on the owner's LAN interface name. Detect the default-route interface at runtime instead of hard-coding `eth0`.

### Gaps
- No source tested nftables masquerade from nested guests through WSL's NAT and Windows Firewall end to end. It's likely fine because WSL already NATs Docker and Podman traffic, but it needs a test.
- CH's exact `rate_limiter` syntax for `--net` and in the `vm.create` JSON was not fetched this session.

---

## 5. Without KVM (the Shell tier): gVisor or a Podman system container

### Takeaway
**Ship the Podman system container first.** It reuses the existing driver, rootful Podman, and the current CPU, memory and OOM flags, and gives systemd, sshd and apt. Then offer `--runtime=runsc` (gVisor systrap) on machines where it's installed, as an "isolated shell" upgrade, after testing that systemd works under gVisor. Neither is safe for full root for strangers on a laptop. Raise the bar with `--userns=auto`, no extra capabilities and `no-new-privileges`, plus the same nftables egress policy (port 25, RFC1918).

### Cited Findings
- `--systemd=always` behaviour (tmpfs mounts, writable cgroup v2, SIGRTMIN+3 stop signal) — [podman-run](https://docs.podman.io/en/latest/markdown/podman-run.1.html) [fetched]
- gVisor systrap needs no virtualization and is the default, and KVM is not required — [gVisor platforms](https://gvisor.dev/docs/architecture_guide/platforms/) [fetched]
- 0004 already accepts "Containers share the host's kernel, so a kernel escape would reach the machine" and "In practice Podman runs as root" — `docs/decisions/0004-podman-for-containers.md` (repo)
- 0017 already frames the Shell tier as "Cheap, can vanish, files don't last. Like a spot instance", with outgoing limits and port 25 blocked — `docs/decisions/0017-vps.md` (repo)
- Sysbox (userns-isolated system containers) is Docker-oriented, its EE line is archived, and community releases are sporadic — [docker-archive sysbox-ee](https://github.com/docker-archive/nestybox.sysbox-ee), [ecosyste.ms](https://repos.ecosyste.ms/hosts/GitHub/repositories/nestybox/sysbox)
- Incus system containers are the canonical "full distro on a shared kernel" option — [Incus instances](https://linuxcontainers.org/incus/docs/main/explanation/instances/) [fetched]

### Inferences
- **Isolation ranking for the Shell tier**: plain rootful Podman with root in the container is weakest. `--userns=auto` (container root maps to an unprivileged host uid range) is noticeably better and nearly free. gVisor (user-space kernel; the host kernel only sees a small seccomp-filtered syscall set from the Sentry) is strongest without KVM, at a CPU and IO cost on syscall-heavy work (systrap beats ptrace, but IO-heavy apt, compilers and databases will still be slower).
- **Suggested Shell-tier command** (an extension of the existing `Podman.Start`):
  ```
  podman run -d --name vps-<id> --hostname <name> \
    --systemd=always --userns=auto \
    --label fyp.machine=<m> --label fyp.instance=<id> --label fyp.kind=vps \
    --cpus <n> --memory <m>m --memory-swap <m>m --pids-limit 1024 \
    --cpu-shares 2 --oom-score-adj 1000 \
    --security-opt no-new-privileges \
    --network meshly-vps \                     # a podman bridge net whose egress the agent filters with nftables
    --volume vps-<id>-root:/home \             # or a whole-rootfs persistence strategy, see below
    ghcr.io/meshly/vps-ubuntu:24.04            # FROM ubuntu:24.04 + systemd systemd-sysv openssh-server sudo; CMD ["/sbin/init"]
  ```
  Image build steps match the iximiuz Dockerfile in §2 (strip host keys and machine-id, `systemctl enable ssh`). Inject SSH keys by writing `/root/.ssh/authorized_keys` through `podman cp` after create, or through a mounted secret. Terminal access is `podman exec -it vps-<id> bash` or sshd. `no-new-privileges` breaks `sudo` inside the box. Since the user is root anyway, that is acceptable, or drop the flag only for the root-shell kind.
- Tightening `--pids-limit` beyond 256 is needed because systemd plus journald plus sshd plus user processes exceed 256 quickly (inference).
- **Persistence**: "files don't last" can be relaxed cheaply with `podman container commit` or `podman export` for snapshots, but long term the Full tier is the persistent product.
- gVisor on Podman is `podman run --runtime=/usr/local/bin/runsc --runtime-flag=platform=systrap …`, with runsc installed from gVisor's apt repo. Whether systemd boots under runsc must be tested before promising it. Fall back to a tiny init plus sshd under runsc if not.

### Gaps
- Not verified: systemd as PID 1 under gVisor (2025–2026 status), `--userns=auto` with `--systemd=always` on rootful Podman 4.x/5.x in WSL, and gVisor's overhead numbers on systrap for apt or compile workloads.

---

## 6. Recommendation: the MVP path for a small Go team, exact commands, and pitfalls

### Takeaway
(1) Ship the **Shell tier on Podman** everywhere now (a small change to the existing driver). (2) Build the **Full tier on Cloud Hypervisor** for hosts that pass a capability probe: `/dev/kvm` read/write, host kernel ≥6.8, `tun` present, and a `cloud-hypervisor` binary pinned to v54.x. Use stock Ubuntu 24.04 cloud images with a NoCloud seed, a raw sparse disk per VPS, tap plus nftables networking, a cgroup v2 per VMM, and a ~300-line Go HTTP-over-unix-socket client against the CH OpenAPI. Do **not** take a dependency on firecracker-go-sdk (archived 10 Nov 2026). Moving a VPS elsewhere means stop, copy the disk, then cold boot on the target. Memory snapshots are a same-host extra.

### Cited Findings
- firecracker-go-sdk archived on 10 Nov 2026 — [firecracker-go-sdk](https://github.com/firecracker-microvm/firecracker-go-sdk) [fetched]
- CH is actively released (v54.1, 11 Nov), the host kernel minimum is 6.8, it boots the cloud image with firmware, and its REST API is on a unix socket — [CH releases](https://github.com/cloud-hypervisor/cloud-hypervisor/releases), [CH README](https://github.com/cloud-hypervisor/cloud-hypervisor/blob/main/README.md), [CH api.md](https://github.com/cloud-hypervisor/cloud-hypervisor/blob/main/docs/api.md) [fetched]
- Snapshots exclude disks and need identical hardware and software to restore (Firecracker) — [snapshot-support.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md) [fetched]
- WSL nested virtualization is on by default on Windows 11, `vmIdleTimeout` is 60 s, and VM images should stay off `/mnt/c` — [MS Learn wsl-config](https://learn.microsoft.com/en-us/windows/wsl/wsl-config), [boxofcables.dev](https://boxofcables.dev/accelerated-kvm-guests-on-wsl-2/) [fetched]
- gVisor on nested VMs: systrap often beats KVM — [gVisor platforms](https://gvisor.dev/docs/architecture_guide/platforms/) [fetched]

### Inferences

**Interface change (Go).** The current `Driver` is container-shaped: `Start(spec, hostPort, lowPriority)`, no stop-without-remove, and no snapshot. Add a separate interface and let the reconciler switch on `spec.Kind == "vps"`:
```go
type VMDriver interface {
    List() ([]VM, error)                       // from state dir + vmm.ping per socket
    Create(spec proto.VPSSpec) error           // disk copy+resize, seed.img, tap, nft, cgroup
    Start(id string) error                     // spawn VMM in cgroup, PUT vm.create, PUT vm.boot
    Stop(id string, graceful bool) error       // PUT vm.power-button, wait, then PUT vm.shutdown / kill
    Delete(id string) error                    // stop, rm disk/seed/sockets, tap, nft elements, cgroup
    Snapshot(id, dest string) error            // stopped: cp --sparse/--reflink of disk; running: vm.pause+fsfreeze? -> copy -> vm.resume
    Stats(ids []string) (map[string]ContainerStat, error) // cgroup cpu.stat + memory.current
    Console(id string) (io.ReadCloser, error)  // serial log file (--serial file=…)
}
```
State per VPS lives in `/var/lib/meshly/vps/<id>/{disk.raw, seed.img, api.sock, serial.log, vm.json}`. The control plane is the source of truth, and `vm.json` lets the agent re-adopt running VMMs after it restarts (check by `vmm.ping` on each socket). This mirrors the label-based discovery `List()` does for Podman today.

**Go client for CH.** About 30 lines of transport: `http.Client{Transport: &http.Transport{DialContext: func(ctx, _, _ string) (net.Conn, error) { return (&net.Dialer{}).DialContext(ctx, "unix", sock) }}}`, then `PUT http://localhost/api/v1/vm.create` with the JSON body. Either hand-write the five structs needed (`payload`/`cpus`/`memory`/`disks`/`net`/`serial`/`balloon`) or generate them from `vmm/src/api/openapi/cloud-hypervisor.yaml` with `oapi-codegen`. Prefer hand-written: fewer types, and version pinning is explicit.

**Exact Full-tier lifecycle (Cloud Hypervisor v54.x on an x86_64 host).**
```
# one-time per host (agent install)
install -m0755 cloud-hypervisor ch-remote hypervisor-fw /usr/local/lib/meshly/   # pin versions + sha256
modprobe kvm_intel || modprobe kvm_amd; modprobe tun; modprobe vhost_net || true
test -r /dev/kvm -a -w /dev/kvm                                   # agent runs as root; else chgrp kvm
uname -r  # require >= 6.8 for CH support
curl -O https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-amd64.img  # verify SHA256SUMS
qemu-img convert -p -f qcow2 -O raw noble-server-cloudimg-amd64.img base-noble.raw

# create
cp --sparse=always --reflink=auto base-noble.raw /var/lib/meshly/vps/$ID/disk.raw
truncate -s ${DISK_GB}G /var/lib/meshly/vps/$ID/disk.raw
cloud-localds /var/lib/meshly/vps/$ID/seed.img user-data meta-data   # NoCloud, label cidata
ip tuntap add mvm-$SHORT mode tap && ip addr add 10.213.$N.1/30 dev mvm-$SHORT && ip link set mvm-$SHORT up
nft -f meshly.nft   # table inet meshly, see §4

# start (agent spawns this inside /sys/fs/cgroup/meshly/vm-$ID with cpu.weight=1, memory.max, oom_score_adj=1000)
cloud-hypervisor --api-socket path=/var/lib/meshly/vps/$ID/api.sock \
  --firmware /usr/local/lib/meshly/hypervisor-fw \
  --cpus boot=$VCPUS --memory size=${MEM}M \
  --disk path=/var/lib/meshly/vps/$ID/disk.raw path=/var/lib/meshly/vps/$ID/seed.img,readonly=on \
  --net tap=mvm-$SHORT,mac=$MAC \
  --balloon size=0,free_page_reporting=on \
  --serial file=/var/lib/meshly/vps/$ID/serial.log --console off
#   (or start with only --api-socket and send the same config as PUT vm.create + PUT vm.boot)

# stop / start / snapshot / move
ch-remote --api-socket …/api.sock power-button      # ACPI shutdown; wait for exit; then kill as fallback
ch-remote --api-socket …/api.sock pause && ch-remote … snapshot file:///…/snap && ch-remote … resume   # same-host only
# move elsewhere: stop -> copy disk.raw (+seed.img) -> recreate tap/nft/cgroup on target -> start (cold boot)
```
Guest IP comes from cloud-init `network-config` (static 10.213.N.2/30, gw .1, DNS 1.1.1.1). The guest MAC must be stable per VPS so netplan matching survives a move.

**Firecracker as an alternative** (if chosen later for density or fast sandboxes): use the same tap, nft and cgroup plumbing. Use `jailer --id $ID --exec-file firecracker --uid … --gid … --cgroup-version 2 --cgroup cpu.weight=1 …`, a host-supplied 6.1 guest `vmlinux`, an ext4 rootfs from the Dockerfile in §2 via `mkfs.ext4 -d`, keys through MMDS or a NoCloud drive, and your own HTTP client to `/machine-config`, `/boot-source`, `/drives/rootfs`, `/network-interfaces/eth0`, `/actions {"action_type":"InstanceStart"}`. Expect to maintain a kernel and image pipeline, which CH's firmware path avoids.

**Fallback ordering**, as the capability probe decides:
1. `/dev/kvm` usable and kernel ≥6.8 → Full tier (CH).
2. `/dev/kvm` usable but kernel <6.8 (e.g. Ubuntu 22.04 GA on an org server) → Shell tier for now. Optionally QEMU q35 with the same cloud image and seed, since QEMU has no 6.8 floor, but that adds a second VMM. Decide later.
3. No KVM (Oracle Free AMD, AWS t3/c7i non-metal) → Shell tier (Podman system container, gVisor where installed).

**Known pitfalls.**
- **WSL2 nested KVM**: nested virtualization works on Windows 11 by default but is slower, especially for IO and exits (Hyper-V → WSL2 → KVM guest). Keep disks on the WSL ext4 VHDX, never `/mnt/c` or `/mnt/d` (9p/drvfs). WSL shuts down idle VMs after `vmIdleTimeout`/`instanceIdleTimeout`, so the agent must keep the distro alive, since that is how the WSL agent already runs. A Windows update can toggle vmx exposure (see the WSL issue above), so re-probe `/dev/kvm` and nested capability on every agent start rather than once.
- **AMD laptops**: nested SVM support under WSL is less proven. Test before promising Full tier on AMD WSL hosts.
- **Cloud VMs**: AWS t3/c7i expose no `/dev/kvm` (except the newer nested-virt-capable instance types reported by [Classmethod](https://dev.classmethod.jp/en/articles/ec2-nested-virtualization-support-non-bare-metal/), which is worth checking) and Oracle Free AMD has none, so they get the Shell tier.
- **`/dev/kvm` permissions**: the agent runs as root, so this is fine. If it ever runs the VMM as an unprivileged uid (recommended for defence in depth, the jailer pattern), add that uid to the `kvm` group or chown per VM.
- **Tap names** are limited to 15 characters. Remove taps and nft elements on delete, and reconcile orphans at agent start.
- **Snapshots** need the same hardware and VMM version and exclude disks. Never resume the same memory snapshot twice: it duplicates RNG seeds and tokens. Use disk copies for "restart elsewhere".
- **cloud-init `instance-id`** must change if you intentionally clone a VPS, so host keys regenerate. Keep it stable across moves of the same VPS.
- **Billing and capacity**: a stopped VPS still holds its sparse disk on the owner's machine. Count it against the donation.
- **Version pinning**: CH ships every ~6–8 weeks (v53 in Jul, v54 in Oct, point releases in Nov). Pin the binary per agent release and test `vm.create` JSON compatibility on each bump.

### Gaps
- No end-to-end source shows Cloud Hypervisor plus cloud image plus tap plus nftables running inside WSL2 with a 6.x kernel. It is plausible from the components (tun is loaded by default, nested virtualization defaults on, the dev laptop has `/dev/kvm`), but it is unproven. **First spike**: run the "start" command above on the dev laptop, then measure boot-to-SSH time and `fio` throughput.
- Cost and benefit of Incus as the Full-tier engine (it has snapshots, `incus move`, a Go client, and both VMs and system containers in one tool) was not deeply evaluated. It conflicts with the daemonless choice in 0004 and adds a large dependency to laptops, but it could be the fastest path on organizations' Linux servers. That decision should be made explicitly.
