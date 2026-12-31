# Labs on servers without hardware virtualization (PVM)

Edorax's lab machines are microVMs, and a microVM needs `/dev/kvm`. Most cheap cloud servers have none: their provider doesn't pass the CPU's virtualization (Intel VT-x, AMD-V) on to them. PVM gives such a server `/dev/kvm` in software, so it can run labs too.

This page says how a machine's agent decides, how an owner sets PVM up, what runs differently, and the limits.

## How the agent decides

The agent checks the machine each time it starts (`internal/labsvm` in meshly-agent). It finds one of three cases:

| `/dev/kvm` here | Lab machines run in | Lab kernel | Lab tools folder |
|---|---|---|---|
| The CPU's own (KVM) | Firecracker, jailed | `vmlinux` | `labs-tools/` |
| PVM's (the `kvm_pvm` module is loaded) | Cloud Hypervisor, in a locked-down Podman container | `vmlinux` built as a PVM guest | `labs-pvm/` |
| None | Nothing: the agent says why, and what would help | | |

When there is none, the reason names the fix:

- A Mac or WSL 2: the existing messages (a newer chip or system, nested virtualization).
- A container VPS (OpenVZ, LXC): neither KVM nor PVM can work, since the provider runs the kernel.
- An ARM server: PVM is for x86-64 only.
- A CPU with virtualization but no module loaded: `modprobe kvm_intel` or `kvm_amd`.
- A physical machine: switch virtualization on in its firmware.
- An x86-64 VM without virtualization: `sudo meshly labs pvm`. If Secure Boot is on, or the system isn't Debian or Ubuntu, the message says that must change first.

The agent reports the case to the control plane (`labs_vm` in the host report: `pvm`, or empty for the CPU's own). The control plane places lab sessions on machines with the CPU's own virtualization first, and the Labs page shows "x86-64 with PVM" for the others.

## Setting up a server

On an Ubuntu or Debian x86-64 server that has joined (`sudo meshly join`):

1. `sudo meshly labs pvm`. It downloads PVM's kernel (cocoonstack/pvm release v0.1.0, Linux 6.12.33, about 100 MB), checks its pinned SHA-256, installs it, loads `kvm_pvm` at every boot, and sets that kernel for the next boot only.
2. `sudo reboot`. If the server doesn't come back, restart it from the provider's panel: it then boots the kernel it ran before.
3. `sudo meshly labs pvm` again. On PVM's kernel it makes that kernel the default (`/etc/default/grub.d/99-meshly-pvm.cfg`), installs the PVM lab tools (`labs-pvm-linux-amd64.tar.gz` from the control plane) and restarts the agent.
4. `meshly labs on`, as on any lab machine.

`meshly join` and `meshly update --labs` install the PVM lab tools by themselves on a server that already runs PVM's kernel.

To go back: remove `/etc/default/grub.d/99-meshly-pvm.cfg` and `/etc/modules-load.d/kvm-pvm.conf`, run `update-grub`, and reboot.

## What runs differently

**Cloud Hypervisor, not Firecracker.** Firecracker's snapshots leave out PVM's CPU registers (MSRs 0x4b564df0 to 0x4b564df7), so a lab machine restored from one fails. Loophole Labs' Firecracker fork adds them; Cloud Hypervisor saves every register the kernel lists. So PVM machines use Cloud Hypervisor (v55.0, pinned in `scripts/labs-pvm-tools.sh`).

**The jail.** Firecracker's jailer only starts Firecracker. Cloud Hypervisor runs in the same locked-down Podman container instead, as the machine's own user, with the machine's folder mounted at `/vm`, the `kvm` group added, and `NET_ADMIN` only when the machine has a network card (multi-machine labs).

**The snapshot.** A lab's template is still two files, `vm.snap` and `vm.mem`: Cloud Hypervisor's `config.json` and `state.json` packed into `vm.snap`, its `memory-ranges` as `vm.mem`. The agent's template and copy code is the same for both.

**The kernel.** The PVM lab kernel is built from PVM's kernel tree at the commit cocoonstack's host kernel uses (`scripts/labs-kernel/pvm-source.sh`), with `pvm.config` on top of the usual lab config: `CONFIG_PVM_GUEST`, PIE, no 5-level paging, and Cloud Hypervisor's devices (virtio over PCI, `hvc0` console). `PVM=1 SOURCE=DIR scripts/labs-kernel/build.sh` builds it; CI's `labs-kernel` job builds it as `x86_64-pvm`.

## Building the PVM lab tools

```bash
scripts/labs-kernel/pvm-source.sh /tmp/linux-pvm
PVM=1 SOURCE=/tmp/linux-pvm scripts/labs-kernel/build.sh microvm-kernel-ci-x86_64-6.1.config vmlinux-pvm
scripts/labs-pvm-tools.sh vmlinux-pvm dist/download/labs-pvm-linux-amd64.tar.gz
```

`package-provider.sh` does the last step when `LABS_KERNEL_PVM` names the kernel. Upload `labs-pvm-linux-amd64.tar.gz` with the other downloads; the deploy scripts take it.

## Limits

- x86-64 only. ARM servers need virtualization from their provider.
- Debian or Ubuntu with GRUB: PVM's kernel comes as Debian packages.
- Secure Boot must be off: PVM's kernel is unsigned.
- Not on container VPSs (OpenVZ, LXC), whose kernel the provider runs.
- Slower: PVM runs the guest kernel in user mode behind shadow page tables, so system calls and page faults cost more. UNVERIFIED: how much slower for our labs, until measured on a real server.
- Snapshot and restore under PVM are not on cocoonstack's tested list. Our labs need them; check them on each new PVM kernel or Cloud Hypervisor release.
