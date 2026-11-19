# Sharing a slow home upload between live traffic and background disk replication

Scope: a volunteer laptop (Lahore; upload often 5-30 Mbps, sometimes far lower; RTT 50-310 ms to the hub; WSL2 on Windows 11 or plain Linux) sends three things up one home link: (1) visitor traffic for the VPS through the Piko tunnel (HTTP over WebSocket), (2) the Go agent's heartbeat long-poll, (3) the Go uploader shipping the disk-write log to the hub. Goal: (1) and (2) stay responsive, (3) gets the leftovers, backlog stays small. Research date 2026-11-10. Where I ran commands on this machine's WSL2 it is marked "local check".

## 1. Background ("scavenger") transports: LEDBAT, uTP, Windows LEDBAT++/BITS, TCP-LP

### Takeaway
Delay-based scavenger congestion control does yield to foreground TCP when the bottleneck queue is a plain FIFO larger than its delay target (Windows says it yields within about 60 ms), but it stops yielding when the bottleneck buffer is small or runs AQM, and the only Go option is uTP (anacrolix). For Meshly the practical route is to copy LEDBAT++'s control law (60 ms target, RTT-based, periodic slowdowns) into the uploader's application-level rate limiter rather than adopt a new transport.

### Cited Findings
- RFC 6817 LEDBAT is **Experimental**. TARGET "MUST be 100 milliseconds or less", GAIN must be at most 1, BASE_HISTORY should be 10 one-minute minima (about a 10-minute base-delay window), at least 4 delay samples per RTT, INIT_CWND and MIN_CWND 2 MSS. It measures **one-way** delay (sender timestamps, receiver returns the delay) and "yields quickly when competing with standard TCP at a bottleneck link". When the bottleneck queue is smaller than TARGET, it behaves much like standard TCP. — [RFC 6817](https://www.rfc-editor.org/rfc/rfc6817.html)
- LEDBAT++ (IRTF draft-06, January 2026, still not a standard) is implemented as a TCP congestion controller in Windows. It sets **TARGET to 60 ms** (not 100), uses **RTT with TCP timestamps** instead of one-way delay, and takes the minimum of the 4 most recent samples. The additive increase is GAIN = 1/min(16, ceil(2·TARGET/base_delay)). Multiplicative decrease is W += max(GAIN − W·(delay/target − 1), −W/2). Slow start exits when queuing delay exceeds 3/4 of target. **Periodic slowdowns** drop cwnd to 2 packets for 2 RTTs so queues drain and the base delay is re-measured. The next slowdown comes 9× the slowdown duration later, which keeps the utilisation loss under 10%. — [draft-irtf-iccrg-ledbat-plus-plus-06](https://www.ietf.org/archive/id/draft-irtf-iccrg-ledbat-plus-plus-06.html)
- LEDBAT++ fixes these known RFC 6817 problems: the **latecomer advantage** (a new flow measures a base delay that is already inflated and pushes out older flows), **unfairness between LEDBAT flows**, **base-delay drift** (the estimate creeps up by roughly a fraction of the target every 10 minutes), **acting like TCP when the buffer is smaller than the target** (fixed by the dynamic GAIN) and fragile one-way-delay clocks. — [draft-06](https://www.ietf.org/archive/id/draft-irtf-iccrg-ledbat-plus-plus-06.html)
- Microsoft says Windows LEDBAT (LEDBAT++ on the send side, rLEDBAT on the receive side) "senses a foreground data flow in about 60 milliseconds" and yields, then uses the full bandwidth again once the foreground flow ends. Windows Update, SCCM, Windows Error Reporting and OneDrive use it. It is enabled per socket with `SIO_PRIORITY_HINT` = `SocketPriorityHintVeryLow`, set before `connect()`/`accept()`, or on a server with `Set-NetTCPSetting -SettingName InternetCustom -CongestionProvider LEDBAT` plus a `New-NetTransportFilter` on a port. TCP templates are not available on client Windows. "LEDBAT is not QoS": there are no priority levels, and foreground flows such as RDP or SSH should never use it. rLEDBAT needs TCP timestamps from the sender. — [Microsoft Networking Blog](https://techcommunity.microsoft.com/blog/networkingblog/ledbat-background-data-transfer-for-windows/3639278)
- Comparative studies (simulation and testbed, 2010-2013, before or around RFC 6817) rank how much each protocol yields: **LEDBAT yields most, then TCP-NICE, then TCP-LP**. TCP-LP adds early congestion detection to NewReno, based on how far one-way delay sits from a moving average. A **misconfigured LEDBAT competes as aggressively as TCP**, and **AQM at the bottleneck resets the relative priority** of low-priority protocols, so they stop yielding. — [Carofiglio et al., arXiv 1006.3017](https://arxiv.org/pdf/1006.3017); [Gong, Rossi, Leonardi, arXiv 1303.6817](https://arxiv.org/pdf/1303.6817)
- A UTS PhD thesis evaluated 7 less-than-best-effort mechanisms (including Apple LEDBAT, RFC 6817 LEDBAT, TCP-LP, Nice) and found existing low-impact schemes get **low throughput on high-delay paths**. It proposed "Yield TCP" to fix this. — [Ong thesis (CORE)](https://core.ac.uk/works/25820964)
- Go options: `github.com/anacrolix/go-libutp` wraps the C++ libutp reference implementation (BitTorrent's uTP, BEP-29, which is LEDBAT over UDP). `anacrolix/go-utp` has a pure-Go fallback (`purego`) that follows libutp's constants. The older `anacrolix/utp` is deprecated. I found no maturity or test-coverage data. — [go-utp on pkg.go.dev](https://pkg.go.dev/github.com/anacrolix/go-utp); [anacrolix/utp](https://github.com/anacrolix/utp)
- Linux ships TCP-LP (`tcp_lp`) and Vegas (`tcp_vegas`), and both can be chosen per socket. In WSL2 they are **modules** (CONFIG_TCP_CONG_LP=m, CONFIG_TCP_CONG_VEGAS=m). There is no LEDBAT TCP module in mainline Linux. — [WSL2 kernel config-wsl, 6.6 branch](https://raw.githubusercontent.com/microsoft/WSL2-Linux-Kernel/linux-msft-wsl-6.6.y/arch/x86/configs/config-wsl); local check: `/lib/modules/6.18.33.2-microsoft-standard-WSL2/kernel/net/ipv4/` contains `tcp_lp.ko`, `tcp_vegas.ko`, `tcp_bbr.ko`, `tcp_cdg.ko`.

### Inferences
- Home routers usually have large FIFO upload buffers (bufferbloat), and that is the case where LEDBAT-style backoff works best. But when the upload is very slow, a 60-100 ms target is roughly the latency budget for visitor requests, so the scavenger still adds up to 60-100 ms to every visitor packet. The uploader should aim for a smaller target, roughly **25-50 ms of RTT inflation**, because unlike Windows it knows exactly what it is competing with.
- Windows LEDBAT cannot be used here: the uploader runs inside WSL2/Linux, and the socket option applies only to Windows sockets.
- `tcp_lp` per socket (`setsockopt(TCP_CONGESTION, "lp")`) is a cheap kernel-level experiment for the uploader's TCP connection. Expect weaker yielding than LEDBAT, per the comparative studies. The module must be loaded and listed in `net.ipv4.tcp_allowed_congestion_control` for non-root use.
- uTP gives LEDBAT behaviour but would mean replacing HTTP/TCP with a custom UDP protocol on both the agent and the hub, plus NAT/firewall work. For a small team, an application-level delay-based limiter on ordinary TCP (section 4) gets most of the benefit.

### Gaps
- I found no 2023-2026 measurement of LEDBAT++ or uTP against foreground flows on 200-300 ms, 5-30 Mbps links. The ~60 ms yield figure is Microsoft's own claim.
- I found no production-maturity evidence for `go-utp/purego`.

## 2. Congestion control and sizing on long, lossy links: BBR v1/v2/v3, CUBIC, buffers, QUIC, parallel streams

### Takeaway
BBR copes with loss far better than CUBIC, but BBRv3 crowds CUBIC out. Running BBR on the replication connection would therefore hurt the visitors it is meant to protect. If BBR is used at all, it belongs on the tunnel connection, while replication stays on CUBIC (or LP) under an application-level rate cap. The WSL2 kernel ships `tcp_bbr` as a loadable module (not loaded by default) and has no CAKE. Window sizing is not the bottleneck: WSL2's default buffer maximums already exceed the 750 KB needed for 20 Mbps × 300 ms.

### Cited Findings
- BBRv3 (PAM 2024, "Promises and Potential of BBRv3", best paper award) **favours long-RTT flows over short-RTT ones** and "leaves little room for CUBIC flows, even when RTTs match". The imbalance remained with a 1×BDP buffer, and a BBRv3 flow that joined late took **more than 4 minutes** to reach a fair share in one test. — [Zeynali et al., PAM'24](https://inet-bbrv3eval.mpi-inf.mpg.de/)
- ANRW 2024 ("BBRv3 in the public Internet"): in a basic test, one BBRv3 flow left almost no bandwidth for a CUBIC flow, and turning on ECN made the imbalance worse. — [Zeynali et al., ANRW'24 PDF](https://pure.mpg.de/pubman/item/item_3621301_1/component/file_3621302/3673422.3674889.pdf)
- BBRv3 holds high throughput with few retransmissions at about **1% random loss**, which is a main reason it beats CUBIC. CUBIC's efficiency drops on fast, long-RTT links. — [NSF-hosted study summary](https://par.nsf.gov/servlets/purl/10545111); [Piotrowska, Applied Sciences 2024](https://www.mdpi.com/2076-3417/14/12/5053)
- Over Wi-Fi 6 (arXiv Dec 2025), BBRv3 and CUBIC take turns: queue build-up raises the RTT, BBRv3 backs off, and CUBIC recovers. Relevant because many volunteer laptops will be on Wi-Fi. — [arXiv 2512.18259](https://arxiv.org/pdf/2512.18259)
- The IETF BBR draft (draft-ietf-ccwg-bbr, October 2025) is Experimental, specifies BBRv3, and notes open-source implementations for TCP and QUIC. — [draft-ietf-ccwg-bbr-04](https://datatracker.ietf.org/doc/html/draft-ietf-ccwg-bbr-04)
- Since **Linux 4.13**, TCP paces internally when no `fq` qdisc is present (commit 218af599, Eric Dumazet), so BBR no longer requires `fq`. Before 4.13, BBR needed fq. Internal pacing uses one high-resolution timer per socket, so fq is still preferred on busy hosts. — [kernel commit "tcp: internal implementation for pacing"](https://upd.dev/kernel/linux/commit/218af599fa63); [bbr-dev thread](https://groups.google.com/g/bbr-dev/c/4jL4ropdOV8)
- Enabling BBR: `net.ipv4.tcp_congestion_control=bbr`, optionally `net.core.default_qdisc=fq`. A custom kernel without `CONFIG_TCP_CONG_ADVANCED` will not offer BBR. — [Linode/Akamai community](https://www.linode.com/community/questions/77); [OpenWrt forum](https://forum.openwrt.org/t/can-i-use-tcp-bbr-with-cake/69771/3)
- **WSL2 kernel config** (Microsoft config-wsl, 6.6.107.1): `CONFIG_TCP_CONG_BBR=m`, `CONFIG_TCP_CONG_CUBIC=y`, `CONFIG_DEFAULT_TCP_CONG="cubic"`, `CONFIG_NET_SCH_FQ=m`, `CONFIG_NET_SCH_FQ_CODEL=m`, `# CONFIG_NET_SCH_CAKE is not set`, `CONFIG_NET_SCH_HTB=m`, `CONFIG_NET_SCH_PRIO=m`, `CONFIG_NET_SCH_TBF=m`, `CONFIG_NET_CLS_U32=m`, `CONFIG_NET_CLS_FW=m`, `CONFIG_NET_CLS_BPF=m`, `CONFIG_IFB=m`, `CONFIG_NET_ACT_MIRRED=m`, `CONFIG_NET_SCH_NETEM=m`, `CONFIG_NETFILTER_XT_TARGET_DSCP=m`, `CONFIG_NETFILTER_XT_TARGET_MARK=m`. — [config-wsl](https://raw.githubusercontent.com/microsoft/WSL2-Linux-Kernel/linux-msft-wsl-6.6.y/arch/x86/configs/config-wsl)
- **Local check (this machine, 2026-11-10, kernel `6.18.33.2-microsoft-standard-WSL2`, BusyBox-based distro):** `tcp_available_congestion_control` = `reno cubic` (BBR not loaded yet). The current setting is `cubic`. `tcp_bbr.ko` is present in `/lib/modules/.../net/ipv4/`. `net/sched/` has `sch_fq`, `sch_fq_codel`, `sch_htb`, `sch_prio`, `sch_tbf`, `sch_netem`, `sch_hfsc`, `sch_sfq`, `cls_u32`, `cls_fw`, `cls_bpf`, `act_police`, `act_mirred` and **no `sch_cake.ko`**. `net.core.default_qdisc = fq_codel`. `net.ipv4.tcp_wmem = 4096 16384 4194304` (4 MiB max). `net.ipv4.tcp_rmem = 4096 131072 33554432` (32 MiB max). `net.core.wmem_max = 4194304`. The `tc` binary is **not installed** in this distro (BusyBox), so `iproute2` must be added. I did not load any module, so whether `modprobe tcp_bbr` succeeds is untested. (Commands run via `wsl.exe -u root -e sh -c ...`.)
- WSL 2.5.1+ supports a `kernelModules` key in `.wslconfig` pointing to a single modules VHDX (secondary source). Older Microsoft Q&A answers say the stock kernel has its drivers built in, so a module that is not built in cannot be loaded. — [DEV Community](https://dev.to/vast-cow/using-vhd-distributed-kernel-modules-in-wsl2-68h); [Microsoft Q&A](https://learn.microsoft.com/en-us/answers/questions/1426263/how-to-enable-modules-in-wsl2); [WSL2-Linux-Kernel README](https://github.com/microsoft/WSL2-Linux-Kernel)
- **quic-go:** upstream uses CUBIC by default. The BBR pull request #4054 (opened August 2023) is still open. Maintainer Marten Seemann (June 2024): "we won't be able to merge a 4000 LOC change". BBRv3 is tracked in issue #4565, also open. Forks such as apernet (Hysteria) and sagernet add a `congestion` package with BBR. — [quic-go PR #4054](https://github.com/quic-go/quic-go/pull/4054); [sagernet/quic-go/congestion](https://pkg.go.dev/github.com/sagernet/quic-go/congestion)
- `TCP_NOTSENT_LOWAT`: Cloudflare recommends 16 KB together with BBR, so that prioritisation decisions are made in the application rather than buried in a deep kernel send buffer. A 2025 report says 16 KB caused slow uploads at 50 ms RTT. Common values are 16-128 KB. — [Cloudflare blog](https://blog.cloudflare.com/http-2-prioritization-with-nginx/); [passt-dev thread](https://lists.passt.top/hyperkitty/list/passt-dev@passt.top/message/OV2T5P6FLWNM7PAOBM5QLWQJLK2MAVLH); [naiveproxy tuning wiki](https://github.com/klzgrad/naiveproxy/wiki/Performance-Tuning)

### Inferences
- **Bandwidth-delay product (BDP):** 20 Mbps × 0.3 s = 6 Mbit = **750 KB**. 30 Mbps × 0.31 s ≈ 1.16 MB. 5 Mbps × 0.3 s ≈ 190 KB. WSL2's 4 MiB `tcp_wmem` maximum and Linux autotuning cover this. The hub's receive buffer (`tcp_rmem` max, often 6 MB on stock distros) also covers it. **Raising the buffers is not the fix.** Oversized send buffers mostly add self-inflicted latency: at 5 Mbps, every 1 MB queued anywhere on the path adds about 1.7 s (8 Mbit ÷ 5 Mbps).
- **Choosing congestion control per connection:** Linux sets it per socket. In Go, `setsockopt(fd, IPPROTO_TCP, TCP_CONGESTION, "bbr")` through `net.Dialer.Control` and `syscall.RawConn`. This gives a split:
  - Tunnel and heartbeat: CUBIC, or BBR if the module loads, for loss tolerance.
  - Replication: CUBIC or `lp`, with an application-level pacer on top.
  - Do **not** put replication on BBRv1, which ignores loss and keeps its own probes going, so it would push the visitor flows aside. BBRv3 is not in mainline Linux, and WSL ships BBRv1 as `tcp_bbr`.
- **QUIC (quic-go) as the replication transport:** it would remove TCP head-of-line blocking and allow 0-RTT resumption after network changes. But upstream gives only CUBIC, and pluggable congestion control needs a fork. Since the main problem is sharing a bottleneck, not loss recovery, QUIC adds complexity for little gain at this stage.
- **Parallel streams:** N parallel TCP flows take about N× their share at the bottleneck, which is the opposite of yielding. Use one replication connection. Parallel flows only help when a single flow is limited by a window, and the BDP numbers above show it is not.
- **Separate TCP connections per traffic class:** kernel qdiscs and per-flow fairness (fq_codel) can only tell traffic apart by 5-tuple. If replication and the tunnel shared one WebSocket or HTTP/2 connection, head-of-line blocking inside it would defeat any prioritisation. So keep the uploader, the Piko tunnel and the heartbeat on **separate TCP connections**. Set `TCP_NOTSENT_LOWAT` (around 64-128 KB) on the replication socket so the Go writer, not the kernel, holds the backlog and can react quickly.

### Gaps
- I found no study of BBR v1/v3 against CUBIC specifically on 5-30 Mbps upload with 200-300 ms RTT and real home Wi-Fi loss rates. The 2024 papers use lab testbeds.
- `modprobe tcp_bbr` was not run on this machine (to avoid changing kernel state). Whether module autoloading works on every WSL version that volunteers run is unverified.

## 3. Traffic shaping and QoS on the sender: tc (fq_codel, CAKE, HTB), DSCP, bufferbloat, WSL2

### Takeaway
The queue that hurts visitors sits in the home router's upload buffer, and a laptop can only control it by keeping its own total send rate a little below the real upload rate (about 85-95%). That moves the queue onto the laptop, where it can be prioritised. In WSL2 an HTB + fq_codel tree (no CAKE) on `eth0` is technically possible for WSL-originated traffic, but it needs `iproute2`, root and a known link rate. DSCP marks are not reliably honoured by home routers or ISPs. An application-level limiter inside the Go uploader achieves the same effect more portably.

### Cited Findings
- OpenWrt SQM guidance: measure the line with SQM off, then set the shaper to **90%** (main SQM page) or **95%** (SQM details) of the measured rates. Forum practice is to start at **85%** and raise it until latency under load climbs. "The shaper has to be the slowest link, or the queue just moves back to the modem." Speed tests report goodput while the shaper counts gross bytes, so the two numbers do not map one-to-one. — [OpenWrt SQM details](https://openwrt.org/docs/guide-user/network/traffic-shaping/sqm-details); [OpenWrt SQM](https://openwrt.org/_export/xhtml/docs/guide-user/network/traffic-shaping/sqm); [OpenWrt forum](https://forum.openwrt.org/t/solved-bufferbloat-lag-fix/9100)
- CAKE: diffserv4 is the default tin set and diffserv8 is optional ("8 seems like overkill"). Its authors say "de-prioritization seems a good idea, prioritization not so much", and BitTorrent is best classified as the "background" tin. CAKE uses 8-way set-associative hashing to avoid fq_codel's hash collisions. It compensates for link-layer overhead (`overhead N`, `pppoe-ptm` 27, `bridged-ptm` 19, `ether-phy` 20, and so on). On a 12 Mbit outbound test, fat-flow delay peaked at about 6.4 ms and averaged 1.7 ms. — [bufferbloat.net CAKE wiki](https://www.bufferbloat.net/projects/codel/wiki/Cake/)
- WSL2's kernel has **no CAKE** (config-wsl `# CONFIG_NET_SCH_CAKE is not set`; no `sch_cake.ko` in the local check) but does have HTB, PRIO, TBF, fq_codel, fq, the u32/fw/bpf classifiers and xt DSCP/MARK targets as modules. — [config-wsl](https://raw.githubusercontent.com/microsoft/WSL2-Linux-Kernel/linux-msft-wsl-6.6.y/arch/x86/configs/config-wsl); local check above
- WSL networking modes: the default is NAT behind a Hyper-V virtual NIC. `networkingMode=mirrored` under `[wsl2]` in `.wslconfig` needs Windows 11 22H2 or later. Mirrored mode has known problems with TAP adapters and Hyper-V Default Switch VMs. — [Microsoft Learn, WSL networking](https://learn.microsoft.com/en-us/windows/wsl/networking); [WSL issue #11494](https://github.com/microsoft/WSL/issues/11494); [Sparklabs forum](https://www.sparklabs.com/forum/t/no-connection-in-wsl2-networkingmode-mirrored-with-a-tap-network/2225)
- Windows-side QoS: `New-NetQosPolicy -AppPathNameMatchCondition <exe> -ThrottleRateActionBitsPerSecond <bps>` throttles outbound traffic per executable path and takes effect immediately. — [Microsoft Learn, New-NetQosPolicy](https://learn.microsoft.com/en-us/powershell/module/netqos/new-netqospolicy)
- DSCP across the Internet: one large study found **more than 70% of paths** (over 25,000 source/destination pairs) showed some DSCP modification. In another, a DSCP value crossed **81% of paths unchanged while 13% were re-marked to 0**. **16.8% of 524 routers** cleared the top three bits. — [Exploring DSCP modification pathologies](https://www.bohrium.com/paper-details/exploring-dscp-modification-pathologies-in-the-internet/813020995089596417-2622); [TMA/MNM 2017 paper](https://dl.ifip.org/index.html/db/conf/tma/tma2017/mnm2017_paper13.pdf); [IETF 99 LE PHB measurements](https://datatracker.ietf.org/meeting/99/materials/slides-99-tsvwg-sessb-31measurements-concerning-the-dscp-for-a-le-phb-00.pdf)

### Inferences
- **Why a cap slightly below the upload rate matters:** if the laptop sends faster than the uplink, the excess queues in the router's FIFO and every visitor packet waits behind replication bytes. That wait is seconds at 5 Mbps, per the BDP arithmetic above. If the laptop's total egress stays at about 90% of the real upload rate, the router queue stays near empty and all queueing happens on the laptop, where the code controls it.
- **What host-side tc can do in WSL2 (NAT mode):** WSL's `eth0` is an ordinary Linux netdev, so an egress tree on it would shape everything leaving WSL (microVM traffic routed through WSL, the agent, the uploader). For example:
  - `tc qdisc add dev eth0 root handle 1: htb default 30`
  - Class 1:10 for the tunnel and heartbeat (rate 40%, ceil 90% of the measured upload), class 1:30 for replication (rate 10%, ceil 90%, lower prio).
  - fq_codel leaves under each class, and u32 or fw (iptables MARK) filters by the hub's port or IP.
  - It cannot see Windows-host traffic or other household devices, and it needs a link-rate number, which keeps changing on volunteer links.
  - The Hyper-V vSwitch and WinNAT may add their own buffering, which I did not verify.
- **Windows QoS policies** probably cannot target WSL traffic by executable, because WSL2 packets leave through a Hyper-V virtual NIC rather than from a Windows process. Matching by destination IP or port might work, but this is untested. Requiring volunteers to run admin PowerShell is also friction.
- **DSCP:** marking replication as LE (DSCP 1, RFC 8622) or CS1 costs nothing and may help on the rare CAKE/SQM router or in the hub's own network. Do not depend on it: typical ISP-supplied routers in Pakistan should be assumed to ignore it (not verified, see Gaps).
- **Recommendation:** do the prioritisation in Go. The uploader is the only bulk sender Meshly controls, and the tunnel and heartbeat are light. One adaptive limiter on the uploader (section 4) captures nearly all of the benefit of HTB without root, tc or kernel modules. Keep tc as an optional "power mode" on plain Linux hosts.

### Gaps
- I found no source showing `tc` shaping results inside WSL2, in either NAT or mirrored mode, or confirming whether WSL egress goes through any Windows-side QoS.
- I found no data on DSCP handling by consumer routers or ISPs in Pakistan (PTCL, Nayatel, StormFiber and others).

## 4. Application-level rate limiting in Go: token bucket plus delay-based adaptation

### Takeaway
Use `golang.org/x/time/rate` as a byte-rate pacer whose limit is retuned a few times per second. The control loop raises the rate while the RTT stays near its baseline and cuts it multiplicatively when the RTT inflates (LEDBAT++/Vegas style), with occasional slowdowns to re-measure the base RTT. A cap of about 90% of the best observed goodput stops it overfilling the router.

### Cited Findings
- `rate.NewLimiter(r, b)` is a token bucket (r events per second, burst b, bucket starts full). `WaitN(ctx, n)` blocks until n tokens are available, and **returns an error if n > burst**. `SetLimit` and `SetBurst` change the rate and burst at runtime, though reservations made before a change may briefly over- or under-shoot. It is safe for concurrent use. The current version is v0.16.0. Nothing in the docs targets byte-rate limiting specifically. — [pkg.go.dev golang.org/x/time/rate](https://pkg.go.dev/golang.org/x/time/rate)
- Control-law parameters to borrow from LEDBAT++: 60 ms target, the minimum of the last 4 RTT samples as the current delay, additive gain 1/min(16, ceil(2·target/base)), decrease capped at half per step, 2-RTT slowdowns scheduled at 9× their duration (under 10% utilisation loss). — [draft-irtf-iccrg-ledbat-plus-plus-06](https://www.ietf.org/archive/id/draft-irtf-iccrg-ledbat-plus-plus-06.html)
- RFC 6817 keeps the base delay as the minimum over 10 one-minute buckets, so the baseline follows route changes within about 10 minutes. — [RFC 6817](https://www.rfc-editor.org/rfc/rfc6817.html)
- Delay-based schemes lose their low-priority behaviour when the bottleneck has AQM or a small buffer. — [Gong, Rossi, Leonardi](https://arxiv.org/pdf/1303.6817); [RFC 6817](https://www.rfc-editor.org/rfc/rfc6817.html)

### Inferences
Concrete design for the Go uploader:
- **Pacer:** `lim := rate.NewLimiter(rate.Limit(bytesPerSec), burst)`.
  - Burst is at least the largest write chunk, about 64-256 KB.
  - Write in chunks of at most the burst size, calling `lim.WaitN(ctx, len(chunk))` before each `conn.Write`.
  - A small burst keeps the pacing smooth, so the uploader never dumps a whole BDP into the router at once.
- **Delay signal, cheapest option:** sample RTT out of band with a tiny ping on the **heartbeat or a separate small TCP/UDP probe** to the hub every 200-500 ms.
- **Delay signal, better option:** read `TCP_INFO` from the uploader's own socket via `golang.org/x/sys/unix.GetsockoptTCPInfo`, which reports `rtt`, `min_rtt`, `delivery_rate` and `notsent_bytes` on modern Linux (field availability not verified for WSL here).
- **Base RTT:** the minimum over a sliding window of about 2-10 minutes.
- **Queuing delay:** min(last 4 samples) − base RTT.
- **Control rule, every RTT or 250 ms:**
  - If queuing delay is below the target (about 30-50 ms, tighter than LEDBAT++'s 60 ms because visitor latency is the priority), increase the rate by about 5-10% of the current rate or by a fixed additive step.
  - If it is above the target, cut the rate by `rate *= max(0.5, 1 − k·(qdelay/target − 1))`.
  - Hard cap at 0.9 × the maximum goodput seen in the last N minutes.
  - Floor at a small value, such as 32-64 KB/s, so the replication heartbeat never stops entirely.
- **Foreground awareness, which a kernel scavenger cannot do:** the agent can see the Piko tunnel's byte counters. When tunnel egress rises, subtract it straight from the replication budget, `repl_rate = min(adaptive_rate, 0.9·link_est − tunnel_rate_ewma)`. This reacts within one sampling interval instead of waiting for the RTT to inflate.
- **Slowdowns:** every few minutes, drop to the floor for about 2 RTTs so the router buffer drains, and re-measure the base RTT. This is the LEDBAT++ latecomer and drift fix.
- **Expected reaction time:** with 250 ms sampling and a 4-sample min-filter, about 0.5-1 s from the start of visitor traffic to the replication cut. That is slower than Windows' ~60 ms claim for in-stack LEDBAT, but it is adequate for HTTP visitors, and the tunnel-counter feed-forward makes it near instant.

### Gaps
- I found no published Go library that implements a LEDBAT-style adaptive limiter on top of `x/time/rate`. This is custom code, probably around 200 lines.
- Whether `TCP_INFO` fields such as `delivery_rate` and `min_rtt` are exposed in WSL's kernel was not tested, though they are mainline features in modern kernels.

## 5. Reducing the bytes to send: zstd, coalescing, zero/TRIM, base-image dedup, delta encoding

### Takeaway
The biggest wins come from not sending bytes at all: coalescing rewrites of the same block before a batch ships, sending zero and TRIMmed blocks as metadata, and deduplicating against the base image the hub already holds. Then zstd at level 1-3 (klauspost, about 130-320 MB/s per core) roughly halves typical data. Already-compressed payloads, such as packages and media, gain almost nothing. Block-level delta encoding helps only for in-place updates like databases, and should come later.

### Cited Findings
- `klauspost/compress/zstd` single-stream on the Silesia corpus (212 MB):
  - Fastest (~zstd 1): **318 MB/s**, output 73.8 MB (34.8%).
  - Default (~zstd 3): **134 MB/s**, 67.7 MB (31.9%).
  - Better (~zstd 7): **67 MB/s**, 64.7 MB (30.5%).
  - Best (~zstd 11): **12 MB/s**, 60.1 MB (28.3%).
  - On enwik9, Fastest reaches 259 MB/s at 34.4% and Default 124 MB/s at 31.7%. cgo zstd is somewhat faster at equal levels (zstd 1: 372 MB/s on Silesia).
  - `EncodeAll` is safe for concurrent use and suits independent small blocks. Concatenated frames form a valid stream. Dictionaries (`WithEncoderDict`) help small, similar payloads but can make unsuitable data slightly larger. Encoders and decoders should be reused.
  - — [klauspost/compress zstd README](https://github.com/klauspost/compress/tree/master/zstd)
- VM image dedup (Jin & Miller, SYSTOR 2009): dedup savings are **often 50-80%** and grow with more and more similar images. Many small zero chunks appear in Linux images. Fixed-size chunking does about as well as variable-length chunking for VM images. Zero-block detection alone gives significant savings. — [SYSTOR 2009 slides](https://www.systor.org/2009/papers/2_1_2.pdf); [UCSC abstract](https://www.crss.ucsc.edu/pub/jin-systor09.html)
- Jin's 2010 follow-up: delta encoding as a post-processing step can **save about as much space as dedup** for some VMs. — [UCSC SSRC tech report](https://www.ssrc.ucsc.edu/pub/jin-tr10.html)
- A single 1 GB test image had **over 99% zero 4 KB blocks**, and deduplicating the non-zero rest added almost nothing. This is one image, not a study. — [libguestfs list, 2020](https://listman.redhat.com/archives/libguestfs/2020-June/024639.html)
- Vendor estimate, not peer reviewed: about 2:1 dedup for mixed VM fleets and 5:1 to 10:1 for templated or cloned VMs. — [Vinchin blog](https://www.vinchin.com/vm-tips/what-dedupe-ratio-is-typical-for-a-mixed-environment-of-similar-vms.html)

### Inferences
Ordered by bytes saved per line of code:
1. **Coalesce overwrites within a batch.** Keep only the last version of each block offset per shipped batch. This is where log files, journal and filesystem metadata, swap and database pages being rewritten repeatedly lose most of their volume. The longer the batch (for example, when the link is slow and the backlog grows), the more overwrites collapse, so a slow link compacts itself. The catch is that order must be preserved per batch: ship a batch as an atomic unit, the same crash-consistency argument as in the earlier architecture report.
2. **Zero blocks and TRIM/discard** should be sent as a range record ("blocks X..Y are zero" or "discarded"), not as data. Enable `discard` or periodic `fstrim` in the guest, and pass discard through the microVM's virtio-blk.
3. **Base-image dedup:**
   - The hub already has the golden image (Ubuntu or other).
   - Keep a per-block hash table for the base. A 10 GB base with 4 KB blocks is 2.6 M hashes, about 21 MB at 8 bytes each, or 84 MB with 32-byte SHA-256. 64 KB blocks would cut this 16×.
   - Before sending a block, check whether its hash equals the base block at the same offset (cheap: sends a "revert to base" marker) or any base block (needs the full index).
   - This matters most for the initial seed and after `apt` reinstalls the same package versions.
4. **zstd level 1-3 per batch:**
   - At 30 Mbps (3.75 MB/s) of upload, even Default at about 130 MB/s uses under 3% of one core, so compression CPU is never the bottleneck here.
   - Use `SpeedDefault` normally and `SpeedBetterCompression` (about 67 MB/s) when the backlog is large and CPU is idle. More ratio only pays when CPU is spare and the link is the limit.
   - zstd stores incompressible blocks raw, so already-compressed data (apt `.deb` contents, images, gzip'd logs) costs little CPU and gains about 0%.
5. **Delta encoding a block against its previous version** (xdelta- or rsync-style) needs the previous version on the sender, which means keeping a copy-on-write snapshot or reading the old block before overwrite. That adds I/O and complexity.
   - Gains are real for databases that change a few bytes per 4-16 KB page.
   - Most of the same benefit comes from coalescing plus zstd across a batch. A zstd window across neighbouring blocks also finds intra-batch similarity.
   - Defer this, or apply it only to hot blocks.
- **Realistic expectations by workload:**
  - Log-heavy workloads: high coalescing (append-mostly, but metadata blocks are rewritten) plus 3-10× zstd on text.
  - Database workloads: high coalescing of hot pages, about 2-3× zstd.
  - `apt upgrade`: little compression (packages are already compressed) but large dedup against the base if versions match. New versions do not dedup. These figures are reasoning, not measurements.

### Gaps
- I found no recent (2023-2026) measurement of write-stream (not whole-image) reduction for typical Linux VPS workloads (coalescing ratio, zstd ratio on dirty blocks). Meshly should instrument this itself: log bytes written, bytes after coalescing, bytes after zero/dedup and bytes after zstd per batch.
- I found no source quantifying how much an `apt upgrade` write stream dedups against the base image.
- I found no 2023-2026 source on xdelta or rsync-style block-delta savings for VM write logs.

## 6. Measuring the link continuously and reacting quickly

### Takeaway
Estimate the available upload as the uploader's own achieved goodput when it is not rate-limited, plus RTT inflation over the minimum RTT as the congestion signal. Refresh every 250-500 ms, apply a 2-10 minute minimum filter for the base RTT, and decay the maximum-goodput estimate over minutes so a degraded link is noticed. Run active speed tests rarely, if at all.

### Cited Findings
- LEDBAT++ samples RTT on every ACK (TCP timestamps) and filters with the minimum of the last 4 samples. Periodic 2-RTT slowdowns re-measure the base delay. — [draft-06](https://www.ietf.org/archive/id/draft-irtf-iccrg-ledbat-plus-plus-06.html)
- RFC 6817 keeps 10 one-minute minima for the base delay and needs at least 4 samples per RTT. — [RFC 6817](https://www.rfc-editor.org/rfc/rfc6817.html)
- Windows LEDBAT detects foreground traffic in about 60 ms. That figure is for an in-kernel, per-ACK controller. — [Microsoft Networking Blog](https://techcommunity.microsoft.com/blog/networkingblog/ledbat-background-data-transfer-for-windows/3639278)
- Speed-test goodput is not the same as the shaper's gross rate, so caps should be tuned below measured goodput and adjusted empirically. Start at 85% and raise until latency rises. — [OpenWrt SQM details](https://openwrt.org/docs/guide-user/network/traffic-shaping/sqm-details); [OpenWrt forum](https://forum.openwrt.org/t/solved-bufferbloat-lag-fix/9100)
- Over Wi-Fi, queue build-up and RTT inflation make delay-based controllers back off and recover in cycles. A controller has to tolerate Wi-Fi delay noise. — [arXiv 2512.18259](https://arxiv.org/pdf/2512.18259)

### Inferences
- **Signals, cheapest first:**
  - (a) Uploader goodput: bytes acknowledged by the hub per second. Use application-level acks per batch, or `TCP_INFO` `bytes_acked` / `delivery_rate`.
  - (b) RTT, from `TCP_INFO.rtt` on the uploader socket or a 1-packet probe on a separate connection. Note that the uploader socket's own RTT includes its own queue, which is the signal LEDBAT uses.
  - (c) Tunnel egress rate, from the agent's counters.
  - (d) Heartbeat round-trip latency, which is the user-facing SLO.
- **Link-capacity estimate:** C = max(goodput) over the last about 5 minutes, measured while RTT inflation stayed under target. Decay it toward current goodput when inflation persists, which signals a degraded link. When the backlog is empty, C is unknown; keep the last value and re-probe with a short ramp when work arrives.
- **Timescales:**
  - Rate adjustments every 250 ms (about 1 RTT at 300 ms).
  - Multiplicative cut within 1-2 samples of inflation above target.
  - Additive increase over several seconds.
  - Base-RTT window 2-10 minutes.
  - A slowdown or re-probe every 2-5 minutes, or whenever RTT stays above baseline.
- **Backlog metrics to report to the hub:**
  - Bytes pending after coalescing.
  - Estimated drain time = pending ÷ current replication rate.
  - Age of the oldest unshipped write, which is the effective RPO.
  - These let the control plane warn ("this VPS is 3 minutes behind") or refuse migration until it has caught up.
- **When the link is extremely slow** (for example, under 1 Mbps): replication may never catch up under a steady write rate. Coalescing helps most here because longer batches collapse more overwrites. Optionally throttle the guest's disk writes, at the cost of VPS performance, or mark the VPS as "replication degraded" rather than let the visitor traffic suffer.

### Gaps
- I found no 2023-2026 published evaluation of application-level delay-based rate controllers (as opposed to kernel congestion control) on home uplinks. The parameter suggestions above are derived from LEDBAT/LEDBAT++ and SQM practice, not measured on Meshly links. A netem test in WSL (`sch_netem` is present) with 5 Mbps, 300 ms and 1% loss would validate them cheaply.
- Not verified: how WSL2 NAT (Hyper-V vSwitch and WinNAT) affects RTT samples or adds hidden buffering.
