# Detecting a "slow but alive" provider and moving its VPS (gray failure, replication lag, migration over slow links)

Scope: a Meshly VPS (microVM) runs on a volunteer laptop in Lahore. Upload is 5-30 Mbps and the RTT to the hub is 50-310 ms. A Go agent heartbeats about every 10 s. Disk writes go to a local log that is shipped in order to a hub. The failure mode studied: the link becomes very slow but stays up, so heartbeats and the Piko tunnel look fine while the replication backlog grows. Earlier architecture research (local disk plus an ordered log shipped to a hub) is not repeated here.

---

## Q1. What the gray-failure and fail-slow literature says about detection

### Takeaway
All four papers agree: liveness heartbeats cannot see "slow but alive". Detection must measure what the workload experiences (multi-dimensional health, approximations of the app's view, comparison with peers, adaptive thresholds over time windows). Mitigation must be automatic but heavily damped, because false positives are costly and slowness is often transient or caused by something outside the node.

### Cited Findings
**Gray Failure (Huang et al., HotOS 2017, Microsoft Azure)**
- Defines gray failure as differential observability: "a system is defined to experience gray failure when at least one app makes the observation that system is unhealthy, but observer observes that system is healthy." — [Gray Failure, HotOS'17](https://www.microsoft.com/en-us/research/wp-content/uploads/2017/06/paper-1.pdf)
- Its canonical examples match Meshly's case closely: "if a system's request-handling module is stuck but its heartbeat module is not, then an error-handling module relying on heartbeats will perceive the system as healthy," and "if a link is operating at significantly lower bandwidth than usual, a connectivity test will reveal no problems but an application using the link may obtain bad performance." — [Gray Failure](https://www.microsoft.com/en-us/research/wp-content/uploads/2017/06/paper-1.pdf)
- Gray failure is described as "behind most cloud incidents" in their production experience. — [Gray Failure](https://www.microsoft.com/en-us/research/wp-content/uploads/2017/06/paper-1.pdf)
- Recommendation 1, close the observation gap: "we advocate moving from singular failure detection (e.g., with heartbeats) to multi-dimensional health monitoring," likened to checking temperature and blood pressure as well as heartbeat. — [Gray Failure §4.1](https://www.microsoft.com/en-us/research/wp-content/uploads/2017/06/paper-1.pdf)
- Recommendation 2, approximate application views: measure "metrics that approximate the observations of its apps" (for example Pingmesh-style probes). Caveat: "overly active probing may further burden an already degraded system." — [Gray Failure §4.2](https://www.microsoft.com/en-us/research/wp-content/uploads/2017/06/paper-1.pdf)
- Recommendation 3, use scale: aggregate many components' observations and apply statistical inference to find components with "persistent but occasional failures." — [Gray Failure §4.3](https://www.microsoft.com/en-us/research/wp-content/uploads/2017/06/paper-1.pdf)
- Recommendation 4, use temporal patterns: failures move from latent, to gray, to complete. There is "a window of opportunity" between the first app-visible symptom (t1) and the observer's detection (t2), but early reaction must avoid "too many false positives" because most latent faults are benign. — [Gray Failure §3.3, §4.4](https://www.microsoft.com/en-us/research/wp-content/uploads/2017/06/paper-1.pdf)
- The paper warns that recovery can "kill rather than heal". In the Azure storage example, a crash leads to a reboot, the node looks healthy again, and the loop repeats ("vicious loop"). — [Gray Failure §2, §3.4](https://www.microsoft.com/en-us/research/wp-content/uploads/2017/06/paper-1.pdf)

**Fail-Slow at Scale (Gunawi et al., FAST 2018), 101 incidents from 12 institutions**
- Network fail-slow examples: a NIC degraded "from 1 Gbps to 1 Kbps" in one machine and slowed a whole 100-machine cluster. A "1 Gbps throughput degraded to 150 Mbps with just 1% loss rate". Packet loss of "1-50%" collapsed throughput "by orders of magnitude". — [Fail-Slow at Scale](https://www.usenix.org/system/files/conference/fast18/fast18-gunawi.pdf)
- Symptoms come in four forms: permanent slowdown (the most common), transient (up-and-down) slowdown, partial slowdown, and transient stop. — [Fail-Slow at Scale §3.3](https://www.usenix.org/system/files/conference/fast18/fast18-gunawi.pdf)
- 39% of root causes are external (environment, power, temperature, configuration). Diagnosis can take "hours to months". — [Fail-Slow at Scale Table 1](https://www.usenix.org/system/files/conference/fast18/fast18-gunawi.pdf)
- Designer advice: convert fail-slow into fail-stop ("a dead node is better than a slow node", from one operator story). Detect recurrence: components that "flip-flop" online/offline are better kept offline. Do not silently mask slowness ("Software systems should not just silently work around fail-slow hardware").
- Listed challenges of automatic shutdown: it must have no false positives; removal can cause "excessive re-replication load"; removing 10-20%-degraded machines "could reduce availability and data loss could ensue"; and when the cause is external, "the solution is to isolate the external factors, not to shutdown the slow device." — [Fail-Slow at Scale §6.3](https://www.usenix.org/system/files/conference/fast18/fast18-gunawi.pdf)
- A recurring good/bad flapping example: disks auto-removed when "bad" and re-added when "good" kept doing so, and "the good-bad continuous transitions caused issues that affected user VMs." — [Fail-Slow at Scale §4.2](https://www.usenix.org/system/files/conference/fast18/fast18-gunawi.pdf)

**IASO (Panda et al., USENIX ATC 2019, Nutanix, 39,000 nodes)**
- Peer-based, load-aware, and built on timeout counts rather than per-request latency. It was deployed for more than 1.5 years on 39,000 nodes and caught 232 fail-slow incidents in 7 months, a fail-slow annual failure rate of 1.02%. Before IASO there were more than 25 full outages (IOPS went to zero); after it, only 2 (false negatives). It had 9 confirmed false positives. — [IASO](https://www.usenix.org/system/files/atc19-panda_0.pdf)
- Concrete damping design. Scores are updated every 5 s epoch on a 1-100 scale using an AIMD rule (TCP-style: multiplicative increase on timeouts, additive decrease when healthy). ScoreDB takes the 30th percentile of all peers' scores over a 10-minute sliding window, so a node must look bad about 70% of the time for 10 minutes before quarantine. This "put[s] an upper bound on the time to isolate." — [IASO §2.2](https://www.usenix.org/system/files/atc19-panda_0.pdf)
- Mitigation is graded and set by the customer: (1) restart the service instance and remove its leadership (the default); (2) shut down the VM; (3) shut down the host, migrating its VMs. IASO quarantines at most one instance at a time so the cluster never drops below its fault-tolerance level. It rolls back automatically once the node recovers. — [IASO §2.3](https://www.usenix.org/system/files/atc19-panda_0.pdf)
- Field result: cluster IOPS dropped to near zero at 09:15, and IASO restored it "just after 10 minutes." Known false negative: under low load, slowness may not produce timeouts. — [IASO §3](https://www.usenix.org/system/files/atc19-panda_0.pdf)

**Perseus (Lu et al., FAST 2023 Best Paper, Alibaba)**
- Three failed attempts at Alibaba first. (1) Fixed SLO latency thresholds: workload-driven spikes trigger false alarms ("Setting a relaxed threshold easily mislabels normal performance variations... a strict one could leave many fail-slow cases undiscovered"), so they keep a hard threshold only "as a fail-safe measure like timeout". (2) Peer evaluation with a 2×median adaptive threshold: needed about 2 hours of tuning per roughly 300-node cluster, and the tuned values did not carry over to other clusters. (3) Refactored IASO: precision only 0.48. — [Perseus §3](https://www.usenix.org/system/files/fast23-lu.pdf)
- Final design: fit latency against throughput (load) per node with polynomial regression, use the prediction upper bound as an adaptive threshold, group consecutive slow entries into events with a sliding window and slowdown ratio, then score risk by duration × degree. Precision 0.99, recall 1.00 on 315 fail-slow drives. In production, 304 cases among 248K drives, and isolating them cut node P99.99 latency by 48%. — [Perseus](https://www.usenix.org/system/files/fast23-lu.pdf); [USENIX page](https://www.usenix.org/conference/fast23/presentation/lu)

### Inferences
- Meshly's scenario is textbook gray failure. The observer (heartbeat long-poll plus tunnel liveness) sees the node as healthy, while the "app" (the replication shipper, and the user's durability guarantee) sees it as failing. The fix the literature prescribes is to make replication health a first-class health dimension reported in the heartbeat (backlog bytes, oldest-unacked age, recent goodput), not a separate dashboard metric.
- Perseus's lesson carries over directly: a slow link is only a problem relative to the write load. 5 Mbps is fine for an idle VPS and fatal for one writing 2 MB/s. Judge the link by "can it drain this VPS's write rate", not by raw Mbps.
- IASO's numbers (5 s samples, 10 min window, 30th percentile, at most one quarantine at a time, auto-rollback) are a ready-made damping template.
- The fail-slow cause is usually external (the ISP), so "evict the node permanently" is wrong. "Stop placing new VPSs and move existing ones, then re-admit after a sustained healthy period" fits better.

### Gaps
- None of these papers studies residential WAN uplinks specifically. Their datasets are datacenter hardware.
- Perseus's exact regression parameters (sliding-window size, slowdown-ratio values) were not extracted.

---

## Q2. How real systems measure replication lag / RPO and what thresholds they use

### Takeaway
Production DR and replication systems all measure lag in time (seconds or minutes of unprotected data). Several also project drain time from backlog and upload rate. Typical defaults: Kafka drops a replica after 30 s; Zerto warns at 15-25% over the target RPO; Azure Site Recovery warns when its cache cannot be uploaded within 30 min and goes critical at 45 min; Kubernetes evicts after 5 min unreachable; Patroni refuses to fail over to a replica more than X bytes behind.

### Cited Findings
- **Kafka**: `replica.lag.time.max.ms` default 30000 (30 s): "If a follower hasn't sent any fetch requests or hasn't consumed up to the leaders log end offset for at least this time, the leader will remove the follower from isr." `min.insync.replicas` with `acks=all` makes writes fail rather than proceed under-replicated. `unclean.leader.election.enable` lets an out-of-ISR replica become leader "as a last resort, even though doing so may result in data loss." — [Kafka broker configs](https://kafka.apache.org/39/generated/kafka_config.html)
- **PostgreSQL**: `pg_stat_replication` exposes `write_lag`, `flush_lag` and `replay_lag`, each the "Time elapsed between flushing recent WAL locally and receiving notification" that the standby wrote, flushed or applied it. Docs caution these "are not predictions of how long it will take for the standby to catch up", and that after catch-up the value shows the last round-trip, not zero. — [PostgreSQL monitoring stats](https://www.postgresql.org/docs/current/monitoring-stats.html)
- **Patroni**: `maximum_lag_on_failover` is "the maximum bytes a follower may lag to be able to participate in leader election". Rule: `loop_wait + 2*retry_timeout <= ttl`. — [Patroni dynamic configuration](https://patroni.readthedocs.io/en/latest/dynamic_configuration.html). The commonly used value is 1048576 bytes (1 MiB) per [EDB](https://enterprisedb.com/node/1263721); I did not confirm it as the built-in default. If every replica exceeds the limit, Patroni refuses to promote any of them — [Netdata guide](https://www.netdata.cloud/guides/postgres/postgres-failover-with-patroni/). Worst-case loss is bounded by that many bytes "plus the amount that is written in the last sampling window" — [Patroni replication_modes.rst](https://sources.debian.org/src/patroni/4.1.0-2/docs/replication_modes.rst) (via search summary).
- **Azure Site Recovery (process server, VMware/physical to Azure)**: "Site Recovery monitors pending and outgoing data every five minutes, and estimates that data in the process server cache can't be uploaded to Azure within 30 minutes" is a warning; "within 45 minutes" is critical. Other critical signals: "No heartbeat from the process server for 15 minutes"; CPU or memory above 80% (warning) or 95% (critical) "for the last 15 minutes". — [Microsoft Learn: Monitor the process server](https://learn.microsoft.com/en-us/azure/site-recovery/vmware-physical-azure-monitor-process-server). The Azure blog gives the same table as "Achievable RPO >30 mins warning, >45 mins critical", notes "throughput is measured in terms of achievable RPO", and says critical health "completely blocks" selecting that process server for new machines. — [Azure blog](https://azure.microsoft.com/en-us/blog/monitoring-enhancements-vmware-physical-azure/)
- **Zerto**: the RPO is "the time between writing checkpoints to the journal". VPG0009 (Warning) fires when the actual RPO is "between 15% and 25% more than the target RPO". VPG0010 (Error) fires at "at least 25% more". Listed causes include "IO burst" ("After the IO burst the RPO should return to under the target") and "The network is slow". A "meeting configured RPO" alert clears it. — [Zerto VPG0009](https://help.saas.zerto.com/ErrorsGuide/Alerts_ALL.2.055.html); [Zerto VPG0010](https://help.saas.zerto.com/ErrorsGuide/Alerts_ALL.2.056.html)
- **AWS Elastic Disaster Recovery**: `NOT_CONVERGING` is defined as "The rate of data changes on the source server exceeds the available replication bandwidth." The console shows "Replication lag" and "ETA". Causes of growing lag include "a spike in write operations. Lag grows until Elastic Disaster Recovery flushes the backlog" and "Insufficient bandwidth". — [AWS DRS replication performance errors](https://docs.aws.amazon.com/drs/latest/userguide/replication-performance-errors.md). Sizing rule: "Minimum bandwidth >= sum of average write speed of all source servers", "adding at least 20% headroom to account for burst writes". — [AWS DRS bandwidth requirements](https://docs.aws.amazon.com/drs/latest/userguide/comm-bandwidth-planning.md). Replication states include STALLED, BACKLOG, RESCAN, INITIAL_SYNC, CONTINUOUS, PAUSED and DISCONNECTED, and `retry-data-replication` only works when stalled, disconnected or stopped — [AWS CLI drs retry-data-replication](https://docs.aws.amazon.com/cli/latest/reference/drs/retry-data-replication.html) (via search summary). "Lag" appears in the console as a duration (one user saw "Lag 6 days") — [AWS re:Post](https://repost.aws/questions/QUl8-XAt3YS6S5wHeIjmU28w/aws-elastic-disaster-recovery-source-server-lag).
- **Kubernetes**: the node controller checks nodes every 5 s (`--node-monitor-period`). Pods get automatic tolerations for `node.kubernetes.io/not-ready` and `unreachable` "with tolerationSeconds=300", meaning "Pods remain bound to Nodes for 5 minutes after one of these problems is detected." Eviction is rate-limited to `--node-eviction-rate` 0.1/s (one node per 10 s). If at least `--unhealthy-zone-threshold` (0.55) of a zone's nodes are unhealthy, the rate drops, and clusters of 50 nodes or fewer stop evicting entirely. — [K8s Taints and Tolerations](https://kubernetes.io/docs/concepts/scheduling-eviction/taint-and-toleration/); [K8s Nodes](https://kubernetes.io/docs/concepts/architecture/nodes/)
- **Nomad**: the `disconnect` block's `lost_after` sets how long after `heartbeat_grace` a client may reconnect before its allocations are marked lost. `replace` (default true) starts a replacement. `reconcile` (default `best_score`; also `keep_original`, `keep_replacement`, `longest_running`) picks which copy survives when the original reconnects. Example values: `lost_after = "6h"` and `stop_on_client_after = "12h"`. — [Nomad disconnect block](https://developer.hashicorp.com/nomad/docs/job-specification/disconnect)
- **Fly.io**: a machine failing service checks is "marked as unhealthy by the proxy, and it won't be routed to", but "Machines won't automatically restart or stop due to failing their health checks, this needs to be done manually." — [Fly health checks](https://fly.io/docs/reference/health-checks/)

### Inferences
- Two families of metric exist. (a) Lag-as-age: Kafka, Zerto, Postgres. (b) Lag-as-projected-drain-time: Azure "can't be uploaded within 30 min", AWS DRS "ETA". Meshly needs both. Age is the RPO the user would actually suffer if the laptop died now. Drain time is how long a clean move would take.
- Industry thresholds sit at three timescales: seconds (Kafka 30 s, ISR eviction), minutes (K8s 5 min, Azure 15 min sustained signals), and tens of minutes (Azure 30/45 min drain). A reasonable Meshly mapping, which is design inference and not sourced: warn when the oldest unacked write is older than about 30-60 s; stop new placements and degrade health when projected drain exceeds about 5 min; begin a move when drain exceeds about 30 min or the backlog keeps growing over a 10-min window.
- The Kubernetes small-cluster rule (no evictions when 55% or more of a zone is unhealthy and the cluster has 50 nodes or fewer) matters for Meshly. If the whole Lahore ISP degrades at once, mass-migrating would overload the hub. Meshly should treat "many nodes in the same ASN/city slow at once" as a network event and rate-limit moves.
- Nomad's `reconcile` problem has a direct analogue: if a VPS is restarted elsewhere and the original laptop comes back, there are two divergent disks. Meshly must fence the original (`keep_replacement`) and never merge.

### Gaps
- No official AWS doc found defining numeric thresholds for DRS "Lag" or "Stalled".
- Patroni's built-in default for `maximum_lag_on_failover` was not confirmed from the primary doc.
- Current Kubernetes `node-monitor-grace-period` default was not extracted (the docs page was not fully parsed).

---

## Q3. How to measure the link and replication health

### Takeaway
Measure the uploader's actual goodput (acked bytes per second at the hub) and compare it with the VPS's write rate. Three numbers then drive decisions: backlog bytes; the age of the oldest unacked write (current RPO exposure); and estimated drain time = backlog ÷ (goodput − write rate). When goodput ≤ write rate, the backlog cannot drain (AWS's NOT_CONVERGING condition).

### Cited Findings
- AWS DRS defines the convergence condition: replication fails to converge when "the rate of data changes... exceeds the available replication bandwidth", and recommends bandwidth ≥ sum of write rates plus at least 20% headroom. — [AWS DRS bandwidth](https://docs.aws.amazon.com/drs/latest/userguide/comm-bandwidth-planning.md); [AWS DRS errors](https://docs.aws.amazon.com/drs/latest/userguide/replication-performance-errors.md)
- Azure estimates drain time every 5 minutes from "pending and outgoing data" and alerts on a 30/45 min projected upload time, i.e. backlog ÷ throughput. — [Azure process server monitoring](https://learn.microsoft.com/en-us/azure/site-recovery/vmware-physical-azure-monitor-process-server)
- Zerto's RPO is the time between journal checkpoints, i.e. the age of the newest durable consistent point at the target. — [Zerto VPG0010](https://help.saas.zerto.com/ErrorsGuide/Alerts_ALL.2.056.html)
- Postgres warns that lag times measure the latest round-trip, not catch-up time. They show non-zero when idle and similar values while WAL is generated. — [PostgreSQL docs](https://www.postgresql.org/docs/current/monitoring-stats.html)
- Perseus shows that latency must be judged relative to load (the latency-vs-throughput regression), not against fixed thresholds. — [Perseus](https://www.usenix.org/system/files/fast23-lu.pdf)
- The Gray Failure paper warns that active probes can burden an already degraded system. — [Gray Failure](https://www.microsoft.com/en-us/research/wp-content/uploads/2017/06/paper-1.pdf)

### Inferences (design proposals, not sourced facts)
- Signals the Go agent should put in every heartbeat:
  1. `backlog_bytes`: bytes written locally but not acked by the hub.
  2. `oldest_unacked_age_s`: now minus the timestamp of the oldest unacked batch. This is the "seconds of unprotected writes", the RPO the user would lose if the laptop died now. It matches Zerto's checkpoint-age definition.
  3. `goodput_bps`: hub-acked bytes per second, as an EWMA over about 30 s and about 5 min. Measure passively from real shipping, not active speed tests, to avoid the probing burden.
  4. `write_rate_bps`: EWMA of local write bytes per second.
  5. `drain_eta_s = backlog_bytes / max(goodput_bps − write_rate_bps, ε)`. Infinite or negative means not converging.
  6. `drain_if_paused_s = backlog_bytes / goodput_bps`. This is the downtime cost of a drain-then-move done now. It is the key number for the move decision.
- Compute these at the hub as well, from its own view of received batches. A laptop whose agent is wedged still heartbeats, so the hub's view is the "app's view" in Huang et al.'s terms.
- Arithmetic for scale (link rates from the brief): 5 Mbps ≈ 0.625 MB/s ≈ 2.2 GB/hour, and 30 Mbps ≈ 3.75 MB/s ≈ 13.5 GB/hour, before protocol overhead. A 2 GB backlog therefore takes about 53 min at 5 Mbps and about 9 min at 30 Mbps to drain with the VM paused. Any sustained write rate above 0.625 MB/s can never be protected over a 5 Mbps link.
- Goodput should be judged on hub-side acks. Home uplinks commonly show bufferbloat, where TCP send buffers fill and RTT rises. The send rate the laptop observes overstates delivery. (General networking knowledge, not sourced here.)

### Gaps
- No public source found on residential upload variability in Pakistan (time-of-day dips, load-shedding patterns), which would set EWMA windows.
- No product found that publishes the exact "oldest unacked age" metric name. Zerto's checkpoint age is the closest.

---

## Q4. Deciding to evict or move off a degraded node: hysteresis, flapping, cost model, and the four options

### Takeaway
Use graded, damped responses: first stop placing new work on the node, then (if the backlog keeps growing) move the VPS. Use separate enter and exit thresholds, time windows of about 10 minutes, rate limits, and a reconnect/fencing rule. For a single-copy VPS, "move now" always loses the backlog. The real choice is between downtime (drain-then-move), data loss (move immediately), or degraded performance (throttle writes). Industry precedent: Fly.io calls "restore from backup" migration lossy and "backup and restore" migration "untenable downtime".

### Cited Findings
- **Damping templates**: IASO requires a node to look bad at the 30th percentile of a 10-minute window, quarantines at most one instance at a time, and rolls back automatically — [IASO](https://www.usenix.org/system/files/atc19-panda_0.pdf). Kubernetes waits 300 s before evicting, evicts at most one node per 10 s, and stops in small clusters when 55% or more of a zone is unhealthy — [K8s Nodes](https://kubernetes.io/docs/concepts/architecture/nodes/); [K8s taints](https://kubernetes.io/docs/concepts/scheduling-eviction/taint-and-toleration/). Azure uses 15-minute sustained conditions and blocks placement on critical — [Azure](https://learn.microsoft.com/en-us/azure/site-recovery/vmware-physical-azure-monitor-process-server); [Azure blog](https://azure.microsoft.com/en-us/blog/monitoring-enhancements-vmware-physical-azure/).
- **Flapping**: good/bad toggling of disks in and out of a pool "caused issues that affected user VMs". Recommendation: components that flip-flop are better kept offline, and devices that pass diagnosis and return often fail again. — [Fail-Slow at Scale](https://www.usenix.org/system/files/conference/fast18/fast18-gunawi.pdf)
- **Cost of false positives vs negatives**: in IASO, a false positive leaves the cluster in "a reduced fault tolerance state" temporarily, while a false negative "can be an entire cluster outage which can stay undetected for hours." — [IASO](https://www.usenix.org/system/files/atc19-panda_0.pdf)
- **Transient spikes self-heal**: Zerto and AWS both say an IO burst raises lag temporarily, and it returns once the backlog flushes. "If the lag is temporary (post-reboot or write spike), wait for replication to converge." — [Zerto VPG0009](https://help.saas.zerto.com/ErrorsGuide/Alerts_ALL.2.055.html); [AWS DRS errors](https://docs.aws.amazon.com/drs/latest/userguide/replication-performance-errors.md)
- **Moving stateful VMs is hard even for Fly.io**: "No matter the backup interval, a 'restore from backup migration' will lose data, and a 'backup and restore' migration incurs untenable downtime." Even to a nearby server, "draining incurs minutes of interruption." Fly's solution is stop, boot on the new host with a dm-clone device that reads unhydrated blocks over the network (iSCSI) from the old volume, and hydrate in the background. This needs the source host to stay reachable. — [Fly.io: Making Machines Move](https://fly.io/blog/machine-migrations/)
- **Throttling as a response**: QEMU's `dirty-limit` capability throttles vCPUs "to keep their dirty page rate within vcpu-dirty-limit", and auto-converge throttles the guest (starting at 20% and adding 10% each time progress stalls). Both show the precedent of slowing the guest so replication can keep up. — [QEMU QMP reference](https://www.qemu.org/docs/master/interop/qemu-qmp-ref.html)
- **Kafka's analogue to "stop writes rather than lose data"**: with `acks=all` and `min.insync.replicas`, producers get NotEnoughReplicas errors instead of accepting under-replicated writes. — [Kafka configs](https://kafka.apache.org/39/generated/kafka_config.html)

### Inferences: the four options with costs (B = backlog bytes, G = goodput, W = write rate)

| Option | Data loss | Downtime | Works if link dies mid-way? | Notes |
|---|---|---|---|---|
| 1. Drain-then-move (pause/stop VM, flush log, restart from hub on another host) | 0 | ≈ B/G plus boot. Example: 2 GB at 5 Mbps ≈ 53 min; 200 MB at 10 Mbps ≈ 2.7 min | If the link dies during drain, you fall back to option 2 with a smaller loss | Best when B/G is small. Downtime grows linearly with backlog, so act early |
| 2. Move immediately (fence the laptop, restart from the stale hub copy) | Everything after the hub's last consistent point (oldest_unacked_age seconds of writes) | Boot time only (seconds to a minute) | Yes | Same as the laptop-vanished case. Must fence the old VM (kill it or revoke its tunnel) to prevent split-brain |
| 3. Keep running, throttle writes (cap guest disk write rate to about 0.8×G, or block-I/O backpressure when the backlog exceeds a cap) | Bounded by the cap | 0, but the VPS is slower | N/A | Bounds RPO without moving. Analogous to QEMU dirty-limit and Kafka min.insync. Hurts write-heavy workloads |
| 4. Live migration (pre-/post-copy RAM plus remaining disk backlog to a new host) | 0 if it completes | Short pause if it converges; see Q5 | Pre-copy: abort, VM stays at source. Post-copy: VM lost | Over 5-30 Mbps uplinks it is usually slower than option 1 and riskier (see Q5) |

- Recommended decision ladder (inference, combining IASO, K8s and Azure patterns). Each stage needs its condition sustained for N minutes to enter and a lower condition sustained for M > N minutes to exit (hysteresis):
  - **Healthy**: oldest_unacked < 30 s and drain_eta converging.
  - **Degraded** (about 5 min sustained: oldest_unacked > 60 s or drain_if_paused > 5 min): mark node unschedulable for new VPSs (like a K8s NoSchedule taint or Azure "critical blocks selection"), notify the provider and the user, start write throttling if the user's policy allows.
  - **Evacuate** (10-min window: backlog growing, drain_if_paused > 15-30 min, or oldest_unacked > the user's RPO budget): carry out the user's chosen policy (drain-then-move, or move-now).
  - **Exit**: re-admit only after, say, 30-60 min healthy. Count recurrences, and apply a cool-down or demotion after K flaps in 24 h (Fail-Slow's "flip-flop" advice).
  - Rate-limit evacuations globally and per ASN/city, and suspend auto-evacuation if a large share of nodes in one network degrade together (the K8s unhealthy-zone rule). The hub's ingress is shared.
- Drain-then-move has the property that its downtime cost grows the longer you wait. Option 3 (throttling) keeps that cost bounded, which suggests throttling should start at "Degraded", not "Evacuate". This is a design inference.
- Hybrid: the Fly.io dm-clone pattern adapted. Stop the VM on the laptop, boot it on the new host from the hub copy plus a lazy "pull missing recent blocks from the laptop" layer. The fetch pulls the backlog's blocks on demand while the background shipper finishes. Downtime is roughly boot time and loss is zero if the laptop stays reachable. If the laptop dies mid-hydration, the VPS now holds a mixed disk. That is safe only if the backlog is applied as ordered, whole batches (a prefix), never block-by-block out of order. This is an inference and has not been verified.

### Gaps
- No public cost model found that weighs "minutes of downtime vs seconds of lost writes" numerically for VPS products. It is a product/SLA choice.
- No source found on how Fly.io handles the case where the source host dies mid-hydration.

---

## Q5. Live migration over slow links (pre-copy, post-copy, convergence, throttling, microVM support)

### Takeaway
Live migration over a 5-30 Mbps home uplink is technically possible for small, mostly idle VMs, but it is not a practical general tool. Moving 1-4 GiB of RAM takes about 5 minutes to an hour before counting disk backlog. Pre-copy will not converge for any guest dirtying memory faster than about 0.6-3.75 MB/s. Post-copy loses the VM if the flaky link drops. Firecracker has no live migration. Cloud Hypervisor has it, but without the convergence tooling QEMU has.

### Cited Findings
- **Pre-copy convergence**: convergence fails when the dirty rate exceeds transfer bandwidth; AWS DRS gives the same condition for disk ("rate of data changes... exceeds the available replication bandwidth"). — [AWS DRS errors](https://docs.aws.amazon.com/drs/latest/userguide/replication-performance-errors.md). The Xen migration algorithm iterates "until either a very small number of pages remain to be sent or a limit of 30 iterations is reached." — [CloudNet, VEE 2011](https://users.cs.utah.edu/~kobus/docs/cloudnet.vee.pdf)
- **Bandwidth sensitivity of downtime (CloudNet)**: a SPECjbb VM's pause time is 0.04 s on gigabit "but rises to 7.7 seconds on a 100 Mbps connection. This nearly 200X increase is unacceptable for most applications... because a migration across a slower link causes each iteration to last longer, increasing the chance that additional pages will be modified." The tests assumed a 10 ms RTT. CloudNet's WAN optimizations cut memory migration time by 65% and bandwidth by 50% (19 GB) when migrating four VMs Texas to Illinois. — [CloudNet](https://users.cs.utah.edu/~kobus/docs/cloudnet.vee.pdf)
- **QEMU knobs**: `auto-converge` ("automatically throttle down the guest to speed up convergence"); `cpu-throttle-initial` default 20%; `cpu-throttle-increment` default 10% "each time auto-converge detects that migration is not making progress"; `cpu-throttle-tailslow`; `dirty-limit` (since 8.1, throttles vCPUs to keep dirty rate within `vcpu-dirty-limit`, "Requires KVM with accelerator property 'dirty-ring-size'"); `downtime-limit` (ms; the docs example shows 300); `max-bandwidth` (bytes/s); `postcopy-ram`; and "cancelling is not allowed after the postcopy phase has started." — [QEMU QMP reference](https://www.qemu.org/docs/master/interop/qemu-qmp-ref.html)
- **Post-copy risk**: post-copy bounds total traffic and time, "the down side is that during the postcopy phase, a failure of either side causes the guest to be lost." QEMU now has postcopy recovery. On network error, both sides enter `POSTCOPY_PAUSED` and an admin can resume with `migrate resume=true` once the network returns. Meanwhile any vCPU touching a missing page "can be halted until the recovery is complete." — [QEMU postcopy docs](https://www.qemu.org/docs/master/devel/migration/postcopy.html)
- **KubeVirt policy precedent**: `completionTimeoutPerGiB` is the max time per GiB "before the migration gets aborted / switched to post-copy mode", for example 8 GiB times out after 1200 s at 150 s/GiB. `progressTimeout` is 150 s. An alpha stall detector uses `stallProgressTimeout` 40 s. `allowPostCopy` and `allowAutoConverge` default false, and "Post-copy migration... poses some risk of data loss if a failure occurs during the post-copy phase." Example bandwidth `bandwidthPerMigration: 64Mi`. Note the inconsistency: the prose says `completionTimeoutPerGiB` defaults to 150 s, while the sample config on the same page shows 800. — [KubeVirt live migration](https://kubevirt.io/user-guide/compute/live_migration/)
- **Cloud Hypervisor**: supports TCP/TLS live migration between hosts (`ch-remote send-migration destination_url=tcp:...`), with `downtime_ms` (max target downtime, default 300 ms), `timeout_s` (default 3600 s), and `timeout_strategy` (`cancel` "will abort the migration and keep the VM running on the source", or `ignore`). The docs describe the TCP mode as "setup without storage", so disk must be shared or moved separately. No auto-converge or dirty-limit equivalent was found in the docs. — [Cloud Hypervisor live_migration.md](https://github.com/cloud-hypervisor/cloud-hypervisor/blob/main/docs/live_migration.md)
- **Firecracker**: snapshot/restore only (no live migration). "Snapshots must be resumed on an software and hardware configuration which is identical to what they were generated on." Diff snapshots "are still in developer preview". Network and vsock packet loss "can be expected on guests that are resumed". — [Firecracker snapshot-support.md](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md)
- **GCP**: VMs live-migrate by default during host maintenance. A host *error* ("total hardware failure") "might prevent the live migration of your instance". — [GCP host maintenance](https://cloud.google.com/compute/docs/instances/host-maintenance-overview)

### Inferences (arithmetic from the stated link rates; 1 GiB = 8.59 Gbit; ignores compression, zero pages and protocol overhead)
| RAM | 5 Mbps | 10 Mbps | 30 Mbps |
|---|---|---|---|
| 1 GiB | ≈ 29 min | ≈ 14 min | ≈ 4.8 min |
| 2 GiB | ≈ 57 min | ≈ 29 min | ≈ 9.5 min |
| 4 GiB | ≈ 1.9 h | ≈ 57 min | ≈ 19 min |
- That is a single first pass only. Every page dirtied meanwhile must be resent, plus the disk backlog, which is the very thing that triggered the move. Zero-page skipping and compression help idle guests (much of a 1 GiB microVM may be zero pages), but that was not measured here.
- Convergence ceiling: 10 Mbps ≈ 1.25 MB/s ≈ 305 4-KiB pages/s. A guest dirtying more than that never converges without throttling. With a 300 ms downtime target (the CH default and the QEMU example), the final round can hold only about 375 KB (about 90 pages) at 10 Mbps, so almost any active guest needs heavy auto-converge or dirty-limit throttling for a long time. In effect the guest becomes "throttled for 10-60 minutes, then a short pause", which may be worse for users than a clean 3-10 minute drain-then-move.
- KubeVirt's 150 s/GiB budget implies about 57 Mbps of sustained goodput. Home uplinks of 5-30 Mbps would time out under datacenter-tuned defaults.
- Compared with drain-then-move: drain-then-move sends only the disk backlog (no RAM) and has no fragile post-copy phase. A cold restart loses guest RAM state (processes restart), but user data on disk is intact. For a home-link fleet, live migration only wins when the RAM is small, the guest is near idle, and the link is at the high end. That rules it out as the default.
- Firecracker (if Meshly uses it) cannot live-migrate at all. Snapshot plus copy plus restore is "drain-then-move with RAM included", which is strictly more bytes than a cold restart. Cloud Hypervisor's migration exists but needs shared or separately moved storage, and the doc shows no convergence throttling.
- Conclusion: live migration over Lahore home uplinks is not realistic as a routine evacuation tool. It might be an opportunistic option for tiny, idle VPSs on 30 Mbps links. Pre-copy with a timeout that falls back to drain-then-move is the only safe form. Never use post-copy over these links.

### Gaps
- No measured study found of live migration over residential uplinks (5-30 Mbps, 50-300 ms RTT). CloudNet tested 100 Mbps and above with a 10 ms RTT.
- Typical dirty-page rates for small VPS workloads (idle web app, Postgres) were not found.
- Cloud Hypervisor's internal pre-copy iteration and stop criteria were not documented on the page fetched.

---

## Q6. Should the user choose per VPS ("prefer uptime" vs "prefer no data loss")?

### Takeaway
Yes. Mature systems expose exactly this availability-versus-durability knob per workload: GCP (live-migrate vs terminate), Kafka (unclean leader election, min.insync.replicas), Patroni (max lag to be failover-eligible), Nomad (replace and reconcile policy), Zerto (target RPO per VPG) and IASO (customer-chosen mitigation level). Meshly should offer two or three presets plus an RPO budget, with a safe default.

### Cited Findings
- GCP: "You can configure instances to continue running during host maintenance, while Compute Engine live migrates them to another host or you can choose to stop your instance instead", plus a separate restart behavior and a "host error recovery timeout". — [GCP host maintenance](https://cloud.google.com/compute/docs/instances/host-maintenance-overview)
- Kafka: `unclean.leader.election.enable` trades availability for possible data loss. `min.insync.replicas` plus `acks=all` trades write availability for durability. — [Kafka configs](https://kafka.apache.org/39/generated/kafka_config.html)
- Patroni: `maximum_lag_on_failover` bytes. A replica beyond it cannot be promoted, so a strict setting can mean no failover, i.e. downtime instead of loss. — [Patroni](https://patroni.readthedocs.io/en/latest/dynamic_configuration.html); [Netdata](https://www.netdata.cloud/guides/postgres/postgres-failover-with-patroni/)
- Nomad: per-job `disconnect { lost_after, replace, reconcile }`. — [Nomad](https://developer.hashicorp.com/nomad/docs/job-specification/disconnect)
- Zerto: target RPO is set per VPG in SLA settings, and alerts are relative to it. — [Zerto VPG0010](https://help.saas.zerto.com/ErrorsGuide/Alerts_ALL.2.056.html)
- IASO: "three options that our customers can set" for mitigation severity. — [IASO](https://www.usenix.org/system/files/atc19-panda_0.pdf)
- KubeVirt: `allowWorkloadDisruption` / `allowPostCopy` per cluster or migration policy, choosing pause vs post-copy when the completion time is exceeded. — [KubeVirt](https://kubevirt.io/user-guide/compute/live_migration/)

### Inferences (product proposal)
- Presets:
  - **"Protect my data"** (default for VPSs with persistent disks): throttle writes when the backlog exceeds the cap. On evacuation, drain-then-move. Never auto-restart from a stale copy unless the laptop has been unreachable past a long timeout (and even then, show the loss window).
  - **"Keep me online"**: on evacuation, fence and restart immediately from the hub copy. Show the user how many seconds of writes were lost (oldest_unacked_age at the time of the cut).
  - **"Balanced"**: drain-then-move if drain_if_paused ≤ X min (for example 5), otherwise move immediately.
- Pair each preset with a user-visible RPO budget (for example 30 s, 5 min, 1 h). Use it as the Zerto-style target, with warning at +15% and error at +25%.
- Even "Keep me online" must fence the original VM before the restart. Otherwise the laptop's VPS and the new one diverge (Nomad's reconcile problem).
- Show live "unprotected writes: N s / M MB" in the dashboard so users see the risk before the system acts. This is differential observability exposed to the customer.

### Gaps
- No VPS/VM product found that offers exactly a "prefer uptime vs prefer no data loss" toggle for single-copy local-disk VMs. The precedents above are adjacent (DR, databases, schedulers).
