// Package proto holds the JSON contract shared by the control plane, the agent,
// the desktop app and the CLI.
//
// Words used throughout:
//   - workload: what a consumer asked for (a service with a URL, or a job)
//   - instance: one running copy (or one attempt) of a workload on one machine
//   - device:   the whole computer as its own OS sees it (Windows on a laptop),
//     as opposed to the WSL virtual machine the agent runs in
package proto

import (
	"encoding/json"
	"strings"
	"time"
)

// Mode is still sent to agents: agents built before Meshly became the only
// product turn the owner's protection on only when they see it.
const ModeMeshly = "meshly"

// Instance states. "assigned", "starting" and "running" are active: they hold
// capacity and appear in the machine's desired state.
const (
	StateAssigned = "assigned"
	StateStarting = "starting"
	StateRunning  = "running"
	StateExited   = "exited"  // a job finished (see exit code)
	StateFailed   = "failed"  // could not start, or a service kept crashing
	StateLost     = "lost"    // its machine went silent, broke or was removed
	StateEvicted  = "evicted" // removed because the owner needed the memory
	StateStopped  = "stopped" // removed by its consumer
)

// Workload kinds.
const (
	KindService = "service" // long-running, reachable through Piko at its URL
	KindJob     = "job"     // runs to completion, returns exit code and output
)

// Instance roles. A primary serves visitors through its Piko tunnel; a standby
// runs warm with no tunnel and becomes the primary when the primary is lost.
const (
	RolePrimary = "primary"
	RoleStandby = "standby"
)

type EnrollRequest struct {
	Key      string `json:"key"`
	Name     string `json:"name"`
	CPUMilli int    `json:"cpu_milli"`
	MemMB    int    `json:"mem_mb"`
	// What the machine really has, so an offer can be checked against it.
	OS         string `json:"os,omitempty"` // windows-wsl, linux, mac
	HWCPUMilli int    `json:"hw_cpu_milli,omitempty"`
	HWMemMB    int    `json:"hw_mem_mb,omitempty"`
}

type EnrollResponse struct {
	MachineID string `json:"machine_id"`
	Token     string `json:"token"`
	Mode      string `json:"mode"`
}

// InstanceReport is what the agent observed about one instance.
type InstanceReport struct {
	ID       string `json:"id"`
	State    string `json:"state"`
	ExitCode *int   `json:"exit_code,omitempty"`
	Output   string `json:"output,omitempty"` // the last lines of a copy that ended (agents before Lines: also a service's recent lines)
	Error    string `json:"error,omitempty"`
	Tunnel   bool   `json:"tunnel,omitempty"` // its Piko tunnel is connected: visitors reach it
	// Lines are what the copy wrote since the last sync that got an answer, oldest first.
	Lines []LogLine `json:"lines,omitempty"`
	// Health is what the agent's checks say about a running service copy:
	// starting (no check passed yet), healthy or unhealthy. Empty from agents
	// that predate health checks.
	Health      string `json:"health,omitempty"`
	HealthError string `json:"health_error,omitempty"` // the last failed check, e.g. "GET /healthz: 500"
	Restarts    int    `json:"restarts,omitempty"`     // times the agent restarted it for failing its checks
	// Listening: the TCP ports a running service copy's app listens on inside
	// its container, as its machine sees them (decision 0032). Null when not
	// known (a job, an older agent, no process id); empty when it listens on none.
	Listening []ListenPort `json:"listening"`
}

// ListenPort is one port an app listens on. Loopback: only on 127.0.0.1 or
// ::1, so nothing from outside its container reaches it.
type ListenPort struct {
	Port     int  `json:"port"`
	Loopback bool `json:"loopback,omitempty"`
}

// Health states of a running copy.
const (
	HealthStarting  = "starting"
	HealthHealthy   = "healthy"
	HealthUnhealthy = "unhealthy"
)

// Health check types.
const (
	CheckHTTP = "http" // GET Path: any 2xx or 3xx answer passes
	CheckTCP  = "tcp"  // the port accepts a connection and keeps it open
)

// HealthCheck is how the agent decides that a service copy works, not only
// runs. A copy gets visitors (its tunnel opens) only after a check passed.
// Failures in a row past Failures mean unhealthy: the copy stops getting
// visitors and is restarted; failing again after MaxRestarts restarts, it is
// reported failed, and the control plane moves it to another machine.
type HealthCheck struct {
	Type      string `json:"type"`                 // http or tcp
	Path      string `json:"path,omitempty"`       // http only, e.g. /healthz
	IntervalS int    `json:"interval_s,omitempty"` // seconds between checks
	TimeoutS  int    `json:"timeout_s,omitempty"`  // one check's limit
	Failures  int    `json:"failures,omitempty"`   // failed checks in a row that make it unhealthy
	GraceS    int    `json:"grace_s,omitempty"`    // after a start or restart, failures don't count for this long
}

// Defaults and limits of a health check. The control plane fills the defaults
// in, so the agent always sees a complete check.
const (
	HealthIntervalS    = 10
	HealthTimeoutS     = 2
	HealthFailures     = 3
	HealthGraceS       = 60
	HealthMaxRestarts  = 3 // restarts before the copy is reported failed
	HealthMaxIntervalS = 300
	HealthMaxGraceS    = 1800
)

// LogLine is one line of a copy's output (stdout and stderr), with the time its
// container runtime stamped on it.
type LogLine struct {
	At   int64  `json:"at"` // Unix nanoseconds
	Text string `json:"text"`
}

// DeviceReport is the whole computer as its own OS measures it. On Windows the
// desktop app reads it and hands it to the agent, because inside WSL the agent
// only sees its virtual machine.
type DeviceReport struct {
	CPUBusyPct float64 `json:"cpu_busy_pct"`
	MemTotalMB int     `json:"mem_total_mb"`
	MemAvailMB int     `json:"mem_avail_mb"`
	// DiskFreeMB is the free space on the computer's disk that holds the
	// agent's machine (on a Mac, the volume Meshly's VM grows on), which the
	// agent can't see from inside it. 0: not measured.
	DiskFreeMB int   `json:"disk_free_mb,omitempty"`
	At         int64 `json:"at"` // when it was measured (ms)
}

// HostReport comes from the agent's host reporter on every sync.
type HostReport struct {
	CPUBusyPct   float64       `json:"cpu_busy_pct"`     // the agent's machine (WSL), owner included
	MemTotalMB   int           `json:"mem_total_mb"`     // the agent's machine
	MemAvailMB   int           `json:"mem_avail_mb"`     // what its kernel says is available
	FreeCPUMilli int           `json:"free_cpu_milli"`   // usable for new work after the owner's reserve
	FreeMemMB    int           `json:"free_mem_mb"`      // usable for new work after the owner's reserve
	Device       *DeviceReport `json:"device,omitempty"` // the whole computer, when the desktop app reports it
	// The most this machine can offer: its cores, and its memory, before any reserve.
	HWCPUMilli int `json:"hw_cpu_milli,omitempty"`
	HWMemMB    int `json:"hw_mem_mb,omitempty"`
	// KVM: /dev/kvm opens here, so this machine could run a VPS as a microVM.
	KVM bool `json:"kvm,omitempty"`
	// VPSStore: this machine can keep VPS disks (a store that clones files,
	// decision 0021), with VPSRoomMB left for new ones; VPSStoreError says why not.
	VPSStore      bool   `json:"vps_store,omitempty"`
	VPSRoomMB     int    `json:"vps_room_mb,omitempty"`
	VPSStoreError string `json:"vps_store_error,omitempty"`
	// VPSSetAside: this agent checks whose a VPS disk it finds is, and sets
	// an older placement's disk aside before it makes the VPS again
	// (decision 0023), so a VPS may come back to this machine.
	VPSSetAside bool `json:"vps_set_aside,omitempty"`
	// Labs: this machine can run lab sessions as microVMs (KVM, Firecracker,
	// a guest kernel and the guest agent, and a disk store that clones files);
	// LabsError says why not. Arch is its CPU type (amd64, arm64).
	Labs      bool   `json:"labs,omitempty"`
	LabsError string `json:"labs_error,omitempty"`
	Arch      string `json:"arch,omitempty"`
	// LabsVM is what gives this machine /dev/kvm for its lab machines (the
	// agent's internal/labsvm): LabsVMKVM, the CPU's own virtualization,
	// where they run in Firecracker; or LabsVMPVM, PVM's in software, on an
	// x86-64 server without it, where they run in Cloud Hypervisor and start
	// and run slower. Agents from before PVM leave it out: KVM.
	LabsVM string `json:"labs_vm,omitempty"`
	// AgentVersion is the agent's release, such as v0.1.0, or dev and its
	// commit for a build from no release (decision 0056). Agents older than
	// v0.1.0 leave it out.
	AgentVersion string `json:"agent_version,omitempty"`
	// Sandboxes: this machine can run labs, and its guest agent answers the
	// sandbox ops (labguest.SandboxOps), so it can run agent sandboxes
	// (decision 0046) if the platform's admin trusts it with them.
	Sandboxes bool `json:"sandboxes,omitempty"`
	// SandboxInternet: this machine can run sandboxes, it can give them the
	// internet through its filter (its guest agent answers the net op,
	// labguest.SandboxNet; machines run jailed), and its owner allows it
	// (meshly labs internet on): websites see the machine's own address
	// (decision 0049).
	SandboxInternet bool `json:"sandbox_internet,omitempty"`
	// SandboxPause: this machine can run sandboxes and pause them (decision
	// 0061): a sandbox told to switch off is saved, its memory and its disk,
	// in a folder of its own that survives the agent's restarts, and switched
	// on again it carries on where it was.
	SandboxPause bool `json:"sandbox_pause,omitempty"`
	// SandboxPreview: this machine can run sandboxes and carry their preview
	// links (decision 0062): its guest agent answers the dial op
	// (labguest.SandboxDial), which joins a visit to a port inside the
	// sandbox.
	SandboxPreview bool `json:"sandbox_preview,omitempty"`
	// SandboxSecrets: this machine gives sandboxes the internet
	// (SandboxInternet) and can add their API keys on the way out (decision
	// 0063): its filter opens the TLS of a call to a key's website with its
	// own certificate authority, which its guest agent puts in the sandbox's
	// trust store (labguest.SandboxEnv), and swaps the key's placeholder for
	// the key.
	SandboxSecrets bool `json:"sandbox_secrets,omitempty"`
	// SandboxEgress: this machine gives sandboxes the internet
	// (SandboxInternet) and can send it through a gateway (decision 0064):
	// its filter asks the gateway in LabSpec.Egress to make each connection,
	// so websites see the gateway's fixed address, never the machine's.
	SandboxEgress bool `json:"sandbox_egress,omitempty"`
	// SandboxDockerfile: this machine runs sandboxes and makes templates from
	// a Dockerfile (LabMachineSpec.Dockerfile), and makes a template alone
	// when asked (LabSpec.TemplateOnly): decision 0065.
	SandboxDockerfile bool `json:"sandbox_dockerfile,omitempty"`
	// SandboxVolumes: this machine runs sandboxes and gives them volumes
	// (decision 0066): disks a person keeps, each a file on this machine,
	// put in a spare disk of the sandbox's (LabMachineSpec.VolumeSlots) and
	// mounted by its guest agent (labguest.SandboxVolumes).
	SandboxVolumes bool `json:"sandbox_volumes,omitempty"`
	// SandboxCopies: this machine gives sandboxes volumes (SandboxVolumes),
	// sends copies of the volumes it keeps (SyncResponse.VolumeCopies),
	// makes a volume that moved here from its copies (LabVolume.Restore),
	// and stops a sandbox that starts again elsewhere (LabSpec.Restart)
	// once the control plane hasn't answered for SandboxRestartFence:
	// decision 0067.
	SandboxCopies bool `json:"sandbox_copies,omitempty"`
	// LabsShare: the machine's owner lets lab sessions run here (the desktop
	// app's "Edorax labs", or meshly labs on). The control plane then gives
	// the machine the labs role: it runs lab sessions and nothing else, and
	// its owner earns credits for them as for apps.
	LabsShare bool `json:"labs_share,omitempty"`
	// VPSSystemd (decision 0035): this machine can start a VPS with systemd
	// as its first program (Podman on cgroup v2). Elsewhere a VPS whose disk
	// has systemd still starts, with Meshly's own init instead.
	VPSSystemd bool `json:"vps_systemd,omitempty"`
	// VPSCan lists what this agent can do for a VPS beyond the first
	// version: VPSCanRescue, VPSCanSetup, VPSCanMetadata (decision 0037).
	// An agent that predates a feature doesn't list it, and ignores it.
	VPSCan []string `json:"vps_can,omitempty"`
}

// What an agent can do for a VPS (HostReport.VPSCan).
const (
	VPSCanRescue   = "rescue"   // Spec.Rescue
	VPSCanSetup    = "setup"    // Spec.Setup
	VPSCanMetadata = "metadata" // Spec.Metadata, as /run/meshly/metadata.json
	VPSCanSnapshot = "snapshot" // Spec.CopyNow and VPSCopy.Now (decision 0039)
	VPSCanGrow     = "grow"     // a bigger Spec.DiskMB grows its disk while it runs (decision 0038)
	VPSCanNet      = "net"      // Spec.Net: a WireGuard tunnel to a gateway (decision 0044)
	// SyncResponse.VPSPrefetch: a VPS moving here is restored ahead of its
	// move, while it runs on where it is (decision 0054).
	VPSCanPrecopy = "precopy"
)

// Sample is one metrics reading. Instance "" is the whole device, "*" is all of
// Meshly's containers together, anything else one instance.
type Sample struct {
	At         int64   `json:"at"`
	Instance   string  `json:"instance"`
	CPUPct     float64 `json:"cpu_pct"`   // share of the whole device's CPU, 0 to 100
	CPUMilli   int     `json:"cpu_milli"` // CPU in use, 1000 = one core
	MemMB      int     `json:"mem_mb"`    // memory in use
	MemTotalMB int     `json:"mem_total_mb,omitempty"`
	// Traffic: what visitors asked this copy since the last reading, when it
	// serves a tunnel and they asked anything (agent/traffic.go).
	Traffic *Traffic `json:"traffic,omitempty"`
}

// Traffic is what visitors asked an app's copy over one reading (5 s): HTTP
// requests, answers by class, and the time from each request to the first
// line of its answer, measured on the copy's machine (decision 0031).
type Traffic struct {
	Requests     int     `json:"requests"`      // answered, plus connections the app refused
	Errors       int     `json:"errors"`        // 5xx answers, and refused connections (visitors got 502)
	ClientErrors int     `json:"client_errors"` // 4xx answers
	MsSum        float64 `json:"ms_sum"`        // the answers' times added up
	Timed        int     `json:"timed"`         // answers in MsSum
	Buckets      []int   `json:"buckets"`       // answers within each of TrafficBucketsMs (so cumulative)
}

// TrafficBucketsMs are the bounds of Traffic.Buckets, in milliseconds.
var TrafficBucketsMs = []float64{10, 25, 50, 100, 250, 500, 1000, 2500, 5000, 10000}

// Add puts o's counts into t.
func (t *Traffic) Add(o Traffic) {
	t.Requests += o.Requests
	t.Errors += o.Errors
	t.ClientErrors += o.ClientErrors
	t.MsSum += o.MsSum
	t.Timed += o.Timed
	if len(t.Buckets) < len(o.Buckets) {
		t.Buckets = append(t.Buckets, make([]int, len(o.Buckets)-len(t.Buckets))...)
	}
	for i, n := range o.Buckets {
		t.Buckets[i] += n
	}
}

// SyncRequest is sent by the agent on every long-poll. Each one is also a heartbeat.
type SyncRequest struct {
	HaveVersion int64            `json:"have_version"`
	Leaving     bool             `json:"leaving,omitempty"`
	Instances   []InstanceReport `json:"instances"`
	Host        HostReport       `json:"host"`
	// The owner's current offer; it can change at any time (desktop app limits).
	OfferCPUMilli int `json:"offer_cpu_milli,omitempty"`
	OfferMemMB    int `json:"offer_mem_mb,omitempty"`
	// RuntimeError is set while the container runtime does not work on this
	// machine: the control plane then treats it as unhealthy and moves its work.
	RuntimeError string `json:"runtime_error,omitempty"`
	// Samples are the metrics readings taken since the last sync.
	Samples []Sample `json:"samples,omitempty"`
	// Builds (builder machines only): how each build the control plane gave is going.
	Builds []BuildReport `json:"builds,omitempty"`
	// VPS: how each VPS the control plane listed (in vps or vps_remove) is.
	VPS []VPSReport `json:"vps,omitempty"`
	// VPSPrefetch: how far this machine is with each VPS it restores ahead
	// of its move here (SyncResponse.VPSPrefetch, decision 0054).
	VPSPrefetch []VPSPrefetchReport `json:"vps_prefetch,omitempty"`
	// Labs (lab machines only): how each lab session the control plane listed is.
	Labs []LabReport `json:"labs,omitempty"`
	// LabsPrefetch: how far this machine is with the labs' downloads
	// (SyncResponse.LabPrefetch, labprefetch.go). Nil from an agent that
	// doesn't download them ahead.
	LabsPrefetch *LabsPrefetchReport `json:"labs_prefetch,omitempty"`
}

// VPS power: what its owner wants.
const (
	VPSOn  = "on"
	VPSOff = "off"
)

// VPS states as an agent reports them.
const (
	VPSCreating = "creating" // its image is downloading or its container is being made
	VPSRunning  = "running"
	VPSStopped  = "stopped"
	VPSFailed   = "failed"  // it could not be made or started; Error says why
	VPSRemoved  = "removed" // listed in vps_remove and gone from this machine, disk included
)

// VPS tiers: what runs it.
const (
	VPSTierContainer = "container" // a Podman system container
)

// VPSSpec is a VPS this machine keeps. Unlike an instance, it is never removed
// because it is missing from the desired state: only vps_remove removes one.
type VPSSpec struct {
	ID       string `json:"id"`
	Name     string `json:"name"` // its hostname
	Image    string `json:"image"`
	Tier     string `json:"tier"`
	CPUMilli int    `json:"cpu_milli"`
	MemMB    int    `json:"mem_mb"`
	Power    string `json:"power"` // on or off
	// Restart goes up each time its owner asks for a reboot; the agent restarts
	// it once per increase.
	Restart int64 `json:"restart,omitempty"`
	// Generation goes up each time it is placed on a machine. Reports carry it
	// back, so one about an older placement is ignored.
	Generation int64 `json:"generation"`
	// Keys are the public keys (authorized_keys lines) that may log in over SSH.
	Keys []string `json:"keys,omitempty"`
	// DiskMB is its disk's size.
	DiskMB int `json:"disk_mb"`
	// Copies (decision 0021): every CopyEvery seconds the machine sends what
	// changed on the disk, sealed with CopyKey (base64, 32 bytes); 0 = no
	// copies. CopySeq is the newest copy the control plane has: a machine
	// without the disk restores it from that copy instead of starting afresh.
	CopyEvery int    `json:"copy_every,omitempty"`
	CopySeq   int64  `json:"copy_seq,omitempty"`
	CopyKey   string `json:"copy_key,omitempty"`
	// The write log (decision 0022): LogSeq is the newest record the hub has
	// (a machine starting the VPS's log afresh goes on after it). LagBudget
	// is, in seconds, how far behind the hub the VPS may fall before its
	// disk writes are slowed to what the upload carries; 0 never slows them
	// (past the log's ceiling, the machine sends a photo instead).
	LogSeq    int64 `json:"log_seq,omitempty"`
	LagBudget int   `json:"lag_budget,omitempty"`
	// AdoptGen (decision 0023) is the placement whose machine sent the
	// newest copy or log batch: that placement's disk holds everything the
	// copies hold, and maybe more (what it hadn't sent yet). A machine that
	// finds that disk here continues from it; one that finds an older
	// placement's disk sets it aside and restores the newest copy.
	AdoptGen int64 `json:"adopt_gen,omitempty"`
	// Drain: its owner moves it to another machine (decision 0024). This
	// machine stops it, sends a last copy that holds everything it saved,
	// and reports it drained; the control plane then moves it, and nothing
	// is lost. It isn't started again while Drain is set.
	Drain bool `json:"drain,omitempty"`
	// Startup (decision 0035) is a command its owner wants kept running:
	// started when the VPS starts, started again whenever it stops. The
	// machine writes it into the disk as /etc/meshly/startup.sh, run by the
	// meshly-startup service (systemd) or by Meshly's own init (basic).
	Startup string `json:"startup,omitempty"`
	// Systemd goes up each time its owner asks to turn systemd on for a disk
	// that has none: the machine installs it once per increase, then starts
	// the VPS with systemd as its first program.
	Systemd int64 `json:"systemd,omitempty"`
	// Rescue (decision 0037): its owner starts it in rescue mode. None of its
	// own programs start (no systemd, rc.local, cron, setup script or startup
	// command), so a VPS that a change broke can be reached and fixed. Its
	// container is made again when this changes.
	Rescue bool `json:"rescue,omitempty"`
	// Setup is a script its owner wants run once, as root: the first time
	// the VPS starts after it was set or changed, before its startup command.
	// The machine writes it into the disk as /etc/meshly/setup.sh.
	Setup string `json:"setup,omitempty"`
	// Metadata is what the VPS can read about itself, as
	// /run/meshly/metadata.json (read-only; made by the control plane).
	Metadata json.RawMessage `json:"metadata,omitempty"`
	// CopyNow (decision 0039) is set while a snapshot waits for a copy: the
	// machine sends one at once, not at its usual time, once per increase,
	// and says which request it answers (VPSCopy.Now).
	CopyNow int64 `json:"copy_now,omitempty"`
	// Net (decision 0044) is its place on Meshly's private network, reached
	// through a gateway over WireGuard; nil without one.
	Net *VPSNet `json:"net,omitempty"`
}

// VPSNet is how a VPS reaches Meshly's private network (decision 0044). Its
// machine gives it a tunnel interface, meshly0, holding Address, with a
// WireGuard key of this placement's own (reported as VPSReport.WGKey: the
// private key never leaves the machine), whose one peer is the gateway.
type VPSNet struct {
	Address    string `json:"address"`     // its fixed private address, e.g. 100.64.4.7
	Network    string `json:"network"`     // its network's range, e.g. 100.64.4.0/22: reached through the tunnel
	Gateway    string `json:"gateway"`     // the gateway's WireGuard endpoint, host:port
	GatewayKey string `json:"gateway_key"` // the gateway's WireGuard public key (base64)
	// Egress: all its traffic to the internet goes through the gateway, so
	// it leaves from a fixed address. With the tunnel down, it goes nowhere
	// (fail closed): never from the machine's own address.
	Egress bool `json:"egress,omitempty"`
	MTU    int  `json:"mtu,omitempty"` // the tunnel's; 0: NetMTU
}

// NetMTU is a VPS tunnel's MTU: below 1492 (PPPoE links) minus WireGuard's
// 60-80 bytes, with room to spare.
const NetMTU = 1380

// How a VPS's container is started (decision 0035), in its report.
const (
	BootSystemd = "systemd" // systemd is its first program: enabled services start by themselves
	BootBasic   = "basic"   // Meshly's own small init: rc.local, cron and the startup command
	BootRescue  = "rescue"  // nothing of its own starts (decision 0037)
)

// The state of a VPS's setup script (VPSReport.Setup, decision 0037).
const (
	SetupWaiting = "waiting" // set, not run yet: at its next start
	SetupRunning = "running"
	SetupDone    = "done"   // finished with exit code 0
	SetupFailed  = "failed" // finished with another code (VPSReport.SetupExit)
)

// Disk modes a VPS report gives (decision 0022).
const (
	DiskLog    = "log"    // every write is logged and sent within seconds
	DiskPhotos = "photos" // only photos are sent (no NBD here, or catching up)
)

// VPSPackPath is where an agent uploads (PUT) and downloads (GET) a VPS's
// packs; VPSCopiesPath where it records a copy (POST), VPSCopyPath what a
// restore needs (GET). Each takes ?generation=.
const (
	VPSPackPath   = "/agent/v1/vps/%s/packs/%s"
	VPSCopiesPath = "/agent/v1/vps/%s/copies"
	VPSCopyPath   = "/agent/v1/vps/%s/copy"
)

// The same for a sandbox volume's copies (decision 0067).
const (
	VolumePackPath   = "/agent/v1/volumes/%s/packs/%s"
	VolumeCopiesPath = "/agent/v1/volumes/%s/copies"
	VolumeCopyPath   = "/agent/v1/volumes/%s/copy"
)

// VPSCopy is a copy the agent records: what changed since copy Base, in packs
// it has uploaded. Unchanged says nothing changed: the copy still matches.
type VPSCopy struct {
	Generation int64 `json:"generation"`
	Seq        int64 `json:"seq"`
	Base       int64 `json:"base"`
	Unchanged  bool  `json:"unchanged,omitempty"`
	// Full: the copy is the whole disk, not changes (the first copy, or one
	// sent after the machine lost the copy it would build on): blocks it
	// doesn't name are zeros.
	Full  bool         `json:"full,omitempty"`
	Packs []VPSPackRef `json:"packs,omitempty"`
	Zeros []int64      `json:"zeros,omitempty"`
	// LogSeq is the newest write-log record the photo holds (decision
	// 0022): the disk was frozen once every record up to it was in the
	// image. 0 without a write log.
	LogSeq int64 `json:"log_seq,omitempty"`
	// LogReset: the machine's log starts over after LogSeq (it couldn't go
	// on: it overflowed, was damaged, or the computer restarted without a
	// clean stop, or there is no log). The hub forgets any record past it.
	// Such a copy is never sent as Unchanged.
	LogReset bool `json:"log_reset,omitempty"`
	// Now is the Spec.CopyNow this copy answers (decision 0039): its photo
	// was taken after the request, so a snapshot waiting for it can hold it.
	// Unchanged copies carry it too: the newest copy still matches the disk.
	Now int64 `json:"now,omitempty"`
}

// VPSLogPath is where an agent sends a batch of its write log (POST, with
// ?generation=&from=&to=), and VPSLogBatchPath where a restore reads one
// (GET, ?generation=).
const (
	VPSLogPath      = "/agent/v1/vps/%s/log"
	VPSLogBatchPath = "/agent/v1/vps/%s/log/%d"
)

// VPSLogAnswer answers a log batch: the hub's newest record afterwards. On
// 409 Error is "fenced", "base" (no copy to build on yet: send a photo
// first) or "gap" (the batch doesn't follow LogSeq: go on from there, or
// send a photo).
type VPSLogAnswer struct {
	LogSeq int64  `json:"log_seq"`
	Error  string `json:"error,omitempty"`
}

// VPSLogRef is one stored batch a restore applies, in order, after the copy.
type VPSLogRef struct {
	ID   int64 `json:"id"`
	From int64 `json:"from"`
	To   int64 `json:"to"`
}

// VPSPackRef is a pack and the blocks in it, in order (Pos, when set, is
// each block's place in the pack).
type VPSPackRef struct {
	Pack   int64   `json:"pack"`
	Blocks []int64 `json:"blocks"`
	Pos    []int32 `json:"pos,omitempty"`
}

// VPSCopyMap is a VPS's newest copy, for a restore: every block's newest pack.
type VPSCopyMap struct {
	Seq       int64        `json:"seq"`
	DiskMB    int          `json:"disk_mb"`
	BlockSize int          `json:"block_size"`
	Packs     []VPSPackRef `json:"packs"`
	// LogSeq is the newest log record the copy holds; Log the batches to
	// apply after it, in order (each may start before LogSeq: applying a
	// batch's newest bytes again is harmless). The restored disk is at the
	// last batch's To, or at LogSeq without batches.
	LogSeq int64       `json:"log_seq,omitempty"`
	Log    []VPSLogRef `json:"log,omitempty"`
}

// VPSCopyAnswer answers a copy: the control plane's newest copy afterwards.
// On 409 Error is "fenced" (another machine runs the VPS now) or "base" (the
// copy it builds on isn't the newest: send the whole disk, from CopySeq).
type VPSCopyAnswer struct {
	CopySeq int64  `json:"copy_seq"`
	PackID  int64  `json:"pack_id,omitempty"`
	Error   string `json:"error,omitempty"`
}

// VPSReport is what the agent sees of one VPS.
type VPSReport struct {
	ID         string `json:"id"`
	Generation int64  `json:"generation"`
	State      string `json:"state"`
	Error      string `json:"error,omitempty"`
	// HostKey is the VPS's SSH host key (an authorized_keys-style public key),
	// so meshly can pin it in known_hosts.
	HostKey string `json:"host_key,omitempty"`
	// Its disk (decision 0022): DiskMode is DiskLog or DiskPhotos; LagMS how
	// long the oldest saved write the hub doesn't have yet has waited;
	// BacklogBytes what waits to be sent; UploadBps how fast it has been
	// going; Throttled that its writes are being slowed to keep up.
	DiskMode     string `json:"disk_mode,omitempty"`
	LagMS        int64  `json:"lag_ms,omitempty"`
	BacklogBytes int64  `json:"backlog_bytes,omitempty"`
	UploadBps    int64  `json:"upload_bps,omitempty"`
	Throttled    bool   `json:"throttled,omitempty"`
	// Drained (decision 0024): its spec says Drain, it is stopped, and copy
	// DrainedSeq holds everything it saved.
	Drained    bool  `json:"drained,omitempty"`
	DrainedSeq int64 `json:"drained_seq,omitempty"`
	// Boot (decision 0035) is how its container was started: BootSystemd or
	// BootBasic. FailedUnits are the systemd services that failed since it
	// last started. Note says why it runs basic when it might not, such as
	// systemd failing to install; it doesn't stop the VPS.
	Boot        string   `json:"boot,omitempty"`
	FailedUnits []string `json:"failed_units,omitempty"`
	Note        string   `json:"note,omitempty"`
	// Doing is what its machine is doing to it right now, for its page:
	// DoingSystemd while systemd is installed (it is stopped meanwhile);
	// DoingRestore and how far, while its disk is restored from its copy.
	Doing string `json:"doing,omitempty"`
	// FailingSince (Unix ms) is when its machine's tries to make or start
	// it began to fail with nothing gained since (a restore that writes some
	// of its disk gains): 0 while they don't. The control plane moves a VPS
	// that fails long enough, when that loses nothing.
	FailingSince int64 `json:"failing_since,omitempty"`
	// Listening are the TCP ports programs in it listen on, while it runs
	// (decision 0036): what its owner may give a link.
	Listening []ListenPort `json:"listening,omitempty"`
	// Setup is the state of its setup script (Setup*: "" with none, or not
	// known yet), and SetupExit the code it finished with (decision 0037).
	Setup     string `json:"setup,omitempty"`
	SetupExit int    `json:"setup_exit,omitempty"`
	// WGKey is the WireGuard public key of this placement's tunnel (decision
	// 0044), made on its machine when it first needs one; NetError why its
	// tunnel isn't up ("" when it is, or it has none).
	WGKey    string `json:"wg_key,omitempty"`
	NetError string `json:"net_error,omitempty"`
}

// DoingSystemd: its machine is installing systemd into its disk (decision 0035).
const DoingSystemd = "installing systemd"

// DoingRestore begins Doing while its machine restores its disk from its
// newest copy; how far follows, as in "restoring its newest copy: 420 of
// 940 MB (45%)".
const DoingRestore = "restoring its newest copy"

// VPSPrefetch is a VPS moving to this machine in a planned move that copies
// first (decision 0054): while it runs on where it is, this machine restores
// its newest copy into a folder of its own, packs only, and catches up with
// the copies it sends meanwhile. The move stops it once this machine holds
// the newest; then only what changed since is fetched.
type VPSPrefetch struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Generation is its placement now, where it runs: the copies are read at it.
	Generation int64  `json:"generation"`
	CopyKey    string `json:"copy_key"`
	DiskMB     int    `json:"disk_mb"`
	CopySeq    int64  `json:"copy_seq"` // its newest copy
}

// VPSPrefetchReport is how far a machine is with a VPSPrefetch.
type VPSPrefetchReport struct {
	ID         string `json:"id"`
	Generation int64  `json:"generation"`
	Seq        int64  `json:"seq,omitempty"`   // the newest copy it holds in full
	Doing      string `json:"doing,omitempty"` // how far it is with the next
	Error      string `json:"error,omitempty"` // why its last try stopped
}

// The agent's tunnel (GET /agent/v1/tunnel, a WebSocket carrying yamux): the
// control plane opens one stream per terminal or SSH session. A stream starts
// with a TunnelOpen as one JSON line; the agent answers with one TunnelReply
// line, then the session's bytes follow.
const TunnelPath = "/agent/v1/tunnel"

const (
	TunnelPTY = "pty" // a terminal: framed (TermFrame*) data, resize and exit
	TunnelSSH = "ssh" // an SSH connection to the agent's SSH server for this VPS
	// TunnelLab is a connection to the guest agent in a lab session's machine
	// (pkg/labguest), carried byte for byte: the control plane speaks
	// the guest's protocol (exec, pty) through it.
	TunnelLab = "lab"
	// TunnelPort is a TCP connection to Port inside the VPS, on its own
	// loopback (decision 0036): a visitor of one of its links.
	TunnelPort = "port"
)

type TunnelOpen struct {
	Op   string `json:"op"`
	VPS  string `json:"vps"` // its id
	Cols int    `json:"cols,omitempty"`
	Rows int    `json:"rows,omitempty"`
	Who  string `json:"who,omitempty"` // the person, for the agent's log
	// Lab and Machine name a lab session and one of its machines (op "lab").
	Lab     string `json:"lab,omitempty"`
	Machine string `json:"machine,omitempty"`
	Port    int    `json:"port,omitempty"`
}

type TunnelReply struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// Terminal frames, on a pty stream and on the dashboard's terminal WebSocket:
// one type byte, then the payload. On the stream each frame is preceded by its
// length (4 bytes, big endian, type byte included).
const (
	TermData   byte = 0 // bytes typed, or printed
	TermResize byte = 1 // {"cols":N,"rows":N}
	TermExit   byte = 3 // the shell ended: {"code":N}
)

const (
	BuildBuilding = "building"
	BuildDone     = "done"
	BuildFailed   = "failed"
)

// BuildSpec is a build for a builder machine: turn an app's source at Commit
// into an image, and push it to Image in the control plane's registry.
type BuildSpec struct {
	ID       string            `json:"id"`
	Source   string            `json:"source"` // a .tar.gz of the repository at Commit
	Commit   string            `json:"commit"`
	Folder   string            `json:"folder,omitempty"` // the app's folder in the repository
	Image    string            `json:"image"`            // where to push
	Token    string            `json:"token"`            // the registry login for user "build", good while the build runs
	BuildCmd string            `json:"build_cmd,omitempty"`
	StartCmd string            `json:"start_cmd,omitempty"`
	Env      map[string]string `json:"env,omitempty"` // build-time variables: never secrets, they would stay in the image
}

// BuildReport is how one build is going.
type BuildReport struct {
	ID     string    `json:"id"`
	State  string    `json:"state"`            // building, done or failed
	Digest string    `json:"digest,omitempty"` // done: the image pushed
	SizeMB int       `json:"size_mb,omitempty"`
	Error  string    `json:"error,omitempty"`
	Lines  []LogLine `json:"lines,omitempty"` // its output since the last sync that got an answer
}

// LocalStatus is what the agent's local API tells the desktop app on the same machine.
type LocalStatus struct {
	MachineID     string          `json:"machine_id"`
	Name          string          `json:"name"`
	Paused        bool            `json:"paused"`
	LastSyncOK    int64           `json:"last_sync_ok"`
	LastError     string          `json:"last_error,omitempty"`
	RuntimeError  string          `json:"runtime_error,omitempty"`
	OfferCPUMilli int             `json:"offer_cpu_milli"`
	OfferMemMB    int             `json:"offer_mem_mb"`
	MaxCPUMilli   int             `json:"max_cpu_milli"` // the largest offer this machine allows
	MaxMemMB      int             `json:"max_mem_mb"`
	ReserveMemMB  int             `json:"reserve_mem_mb"`
	Host          HostReport      `json:"host"`
	Instances     []LocalInstance `json:"instances"`
	MeshlyCPUPct  float64         `json:"meshly_cpu_pct"` // all of Meshly's containers, share of the device
	MeshlyMemMB   int             `json:"meshly_mem_mb"`
	Labs          LocalLabs       `json:"labs"`
}

// LabsVM values (HostReport.LabsVM).
const (
	LabsVMKVM = "kvm"
	LabsVMPVM = "pvm"
)

// LocalLabs is whether this machine runs Edorax's lab sessions, as its owner
// sees it.
type LocalLabs struct {
	Share    bool   `json:"share"`              // the owner lets lab sessions run here
	Possible bool   `json:"possible"`           // this machine can run them: KVM and the lab tools
	Problem  string `json:"problem,omitempty"`  // why it can't
	NoTools  bool   `json:"no_tools,omitempty"` // the lab tools aren't installed: setting the machine up again installs them
	Waiting  string `json:"waiting,omitempty"`  // why no new lab session comes here now, though it can run them (the owner's disk)
	Running  int    `json:"running"`            // lab sessions switched on here now
	MemMB    int    `json:"mem_mb"`             // the memory their machines hold
	// Internet: the owner lets agent sandboxes here reach the internet
	// (meshly labs internet on); InternetProblem: why this machine can't.
	Internet        bool   `json:"internet,omitempty"`
	InternetProblem string `json:"internet_problem,omitempty"`
}

// LocalInstance is what runs here, as the laptop's owner sees it: sizes and
// usage, not whose it is.
type LocalInstance struct {
	ID       string  `json:"id"`
	Kind     string  `json:"kind"`
	State    string  `json:"state"`
	CPUMilli int     `json:"cpu_milli"`
	MemMB    int     `json:"mem_mb"`
	CPUPct   float64 `json:"cpu_pct"`
	MemUsed  int     `json:"mem_used_mb"`
}

type LocalLimits struct {
	CPUMilli int `json:"cpu_milli"`
	MemMB    int `json:"mem_mb"`
}

// InstanceSpec is one entry of a machine's desired state.
type InstanceSpec struct {
	ID       string   `json:"id"`
	Workload string   `json:"workload"`
	Kind     string   `json:"kind"`
	Image    string   `json:"image"`
	Cmd      []string `json:"cmd,omitempty"`
	Port     int      `json:"port,omitempty"`
	CPUMilli int      `json:"cpu_milli"`
	MemMB    int      `json:"mem_mb"`
	Attempt  int      `json:"attempt"`
	Endpoint string   `json:"endpoint,omitempty"`
	Owner    string   `json:"owner,omitempty"` // the consumer: their containers share one network
	// Role is primary (tunnel open) or standby (running warm, no tunnel).
	Role string            `json:"role,omitempty"`
	Env  map[string]string `json:"env,omitempty"` // passed to the container with --env-file
	// FollowLogs: someone is watching this app's logs, so send them every few seconds.
	FollowLogs bool `json:"follow_logs,omitempty"`
	// Health is how a service's copy is checked. Nil (control planes before
	// health checks): its port is checked once, before its tunnel opens.
	Health *HealthCheck `json:"health,omitempty"`
}

// SyncResponse always carries the machine's full desired state.
type SyncResponse struct {
	Version      int64          `json:"version"`
	Mode         string         `json:"mode"`
	Instances    []InstanceSpec `json:"instances"`
	PikoToken    string         `json:"piko_token"`
	PikoTokenExp int64          `json:"piko_token_exp"`
	// Registry is the control plane's image registry (host[:port]). Images there
	// are pulled with the login "machine" and this machine's token.
	Registry string `json:"registry,omitempty"`
	// Builds is what a builder machine should build now.
	Builds []BuildSpec `json:"builds,omitempty"`
	// VPS are the VPSs this machine keeps; VPSRemove the ones to remove for
	// good, disk included (each stays listed until it is reported removed).
	VPS       []VPSSpec `json:"vps,omitempty"`
	VPSRemove []string  `json:"vps_remove,omitempty"`
	// VPSPrefetch are VPSs moving here, to restore ahead of their move
	// (decision 0054). One no longer listed isn't fetched any more.
	VPSPrefetch []VPSPrefetch `json:"vps_prefetch,omitempty"`
	// Labs are the lab sessions this machine keeps (lab machines only). Like
	// instances, a session no longer listed is stopped and thrown away.
	Labs []LabSpec `json:"labs,omitempty"`
	// SandboxTemplates are the agent sandboxes' built-in templates (decision
	// 0046), for a machine trusted with sandboxes to make ahead of time, one
	// at a time, so a sandbox's first start needn't wait for them.
	SandboxTemplates []LabMachineSpec `json:"sandbox_templates,omitempty"`
	// LabPrefetch are the machines of the labs run lately, each machine's
	// downloads once (LabDownloadSpec, labprefetch.go), for a lab machine to
	// download before it takes lab sessions; the most used labs come first.
	LabPrefetch []LabMachineSpec `json:"lab_prefetch,omitempty"`
	// VolumesGone are sandbox volumes deleted lately (decision 0066) that
	// were kept on this machine: it removes their files, once no session it
	// runs has them. It never removes a volume's file that isn't listed.
	VolumesGone []string `json:"volumes_gone,omitempty"`
	// VolumeCopies are the sandbox volumes kept on this machine whose
	// copies it sends (decision 0067). A volume that moved to another
	// machine is in VolumesGone instead.
	VolumeCopies []VolumeCopy `json:"volume_copies,omitempty"`
}

type KeyRequest struct {
	Uses     int `json:"uses"`
	TTLHours int `json:"ttl_hours"`
}

type KeyResponse struct {
	Key       string `json:"key"`
	ExpiresAt int64  `json:"expires_at"`
}

type WorkloadRequest struct {
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	Image    string   `json:"image"`
	Port     int      `json:"port,omitempty"`
	Cmd      []string `json:"cmd,omitempty"`
	CPUMilli int      `json:"cpu_milli"`
	MemMB    int      `json:"mem_mb"`
	Replicas int      `json:"replicas"`
	Retries  int      `json:"retries"`
	Owner    string   `json:"owner"` // who asked for it, shown in the CLI
	// Mode is spot (one copy), standby (one copy plus a warm standby) or active
	// (Replicas copies all serving). Empty means spot.
	Mode string            `json:"mode,omitempty"`
	Env  map[string]string `json:"env,omitempty"`
	// Health is how a service is checked; nil means a TCP check of its port
	// with the defaults.
	Health *HealthCheck `json:"health,omitempty"`
}

// Deployment modes.
const (
	ModeSpot    = "spot"
	ModeStandby = "standby"
	ModeActive  = "active"
)

type MachineView struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Status       string     `json:"status"` // online, offline, unhealthy
	CPUMilli     int        `json:"cpu_milli"`
	MemMB        int        `json:"mem_mb"`
	FreeCPUMilli int        `json:"free_cpu_milli"` // what the assigner may still use
	FreeMemMB    int        `json:"free_mem_mb"`
	Host         HostReport `json:"host"`
	LastSeen     int64      `json:"last_seen"`
	Version      int64      `json:"version"`
	Provider     string     `json:"provider,omitempty"` // the owner's email
	Running      int        `json:"running"`            // active instances here
	RuntimeError string     `json:"runtime_error,omitempty"`
	Role         string     `json:"role,omitempty"` // "builder": builds apps' images, runs no apps
}

type InstanceView struct {
	ID       string `json:"id"`
	Machine  string `json:"machine"`
	Attempt  int    `json:"attempt"`
	State    string `json:"state"`
	ExitCode *int   `json:"exit_code,omitempty"`
	Output   string `json:"output,omitempty"`
	Error    string `json:"error,omitempty"`
	Updated  int64  `json:"updated"`
	Health   string `json:"health,omitempty"`
	Restarts int    `json:"restarts,omitempty"`
}

type WorkloadView struct {
	WorkloadRequest
	ID        string         `json:"id"`
	State     string         `json:"state"`
	URL       string         `json:"url,omitempty"` // services: the public address visitors use
	Instances []InstanceView `json:"instances"`
	// Warnings, only in the answer to creating it: what its owner should
	// check, such as a port the image doesn't say it listens on.
	Warnings []string `json:"warnings,omitempty"`
}

type RouteView struct {
	Endpoint string   `json:"endpoint"`
	Machines []string `json:"machines"`
	URL      string   `json:"url,omitempty"`
}

// Labs (contracts/labs-api.yaml): short-lived machines for a learning
// platform's learners, run as microVMs on machines with the labs role.

// RoleLabs is a machine that runs lab sessions and nothing else.
const RoleLabs = "labs"

// Lab session states, as an agent reports them.
const (
	LabPreparing = "preparing" // its template is being made, or its machines restored
	LabReady     = "ready"
	LabStopped   = "stopped" // switched off, disks kept
	LabFailed    = "failed"  // Error says why
)

// LabSpec is one lab session a machine keeps.
type LabSpec struct {
	ID string `json:"id"`
	// Generation goes up when the session is reset: fresh machines.
	Generation int64            `json:"generation"`
	Power      string           `json:"power"` // on, or off (stopped, disks kept)
	Machines   []LabMachineSpec `json:"machines"`
	// Sandbox: an agent sandbox (decision 0046), one machine restored from
	// its template's snapshot. Before it is ready, its guest agent sets the
	// clock and gets fresh randomness, a name and a machine id (labguest's init).
	Sandbox bool `json:"sandbox,omitempty"`
	// Internet: the websites a sandbox may reach through its machine's filter
	// (decision 0049); nil: none, the sandbox has no network. It may change
	// while the sandbox runs.
	Internet *LabInternet `json:"internet,omitempty"`
	// Paused: a sandbox that has been paused (decision 0061). Its machine
	// keeps its saved memory and disk in a folder of its own; switched on, it
	// resumes from them, and never starts afresh from its template: if they
	// are gone, it failed.
	Paused bool `json:"paused,omitempty"`
	// Secrets: a sandbox's API keys (decision 0063). Its programs see each as
	// its placeholder, in the variable Name; the machine's filter puts Value
	// in place of Placeholder in the calls it makes to Hosts over HTTPS. Only
	// in memory, never written down or logged.
	Secrets []LabSecret `json:"secrets,omitempty"`
	// Egress: a sandbox whose internet leaves from a gateway's fixed address
	// (decision 0064). Its machine's filter makes no connection of its own:
	// each goes through the gateway, and none at all while the gateway can't
	// be reached (or Gateway is empty: it has no way out yet).
	Egress *LabEgress `json:"egress,omitempty"`
	// TemplateOnly: a template's build (decision 0065). Its machine makes the
	// template of its one machine, as a session's first start would, says
	// ready (with the build's output in LabReport.Log) and starts nothing.
	TemplateOnly bool `json:"template_only,omitempty"`
	// Restart: a sandbox that starts again on another machine when its
	// machine goes offline (decision 0067). Its machine stops it once the
	// control plane hasn't answered for a while, before that happens, so it
	// never runs in two places.
	Restart bool `json:"restart,omitempty"`
	// Volumes: a sandbox's volumes (decision 0066), at most as many as its
	// machine's VolumeSlots: disks of the person's that outlive it, each a
	// file on this machine, in the spare disk of its Slot, mounted at Path.
	Volumes []LabVolume `json:"volumes,omitempty"`
}

// LabVolume is one of a sandbox's volumes (decision 0066).
type LabVolume struct {
	ID     string `json:"id"`      // its file's name on the machine (sv_...)
	Slot   int    `json:"slot"`    // the spare disk it takes: 1 or 2
	Path   string `json:"path"`    // where the sandbox has it: an absolute path
	SizeMB int    `json:"size_mb"` // its size, which never changes
	// New: no sandbox had it ready yet, so nothing is on it: its machine
	// makes it (an empty ext4 disk of SizeMB), in place of a file an
	// earlier start that failed may have left. A volume that isn't new and
	// whose file isn't on the machine fails the sandbox.
	New bool `json:"new,omitempty"`
	// Decision 0067: Generation is the volume's placement, which only this
	// machine has now (it goes up when the volume moves); its copies are
	// sent and read at it, sealed with CopyKey (32 bytes, base64; "": the
	// platform keeps no copies). Restore: the volume moved here from a
	// machine that is gone, so its machine makes its file from its newest
	// copy (CopySeq), in place of one an earlier placement left.
	Generation int64  `json:"generation,omitempty"`
	CopyKey    string `json:"copy_key,omitempty"`
	CopySeq    int64  `json:"copy_seq,omitempty"`
	Restore    bool   `json:"restore,omitempty"`
}

// VolumeCopy is a sandbox volume this machine keeps whose copies it sends
// (decision 0067): every minute or so that its file changed, the blocks that
// changed, sealed with CopyKey, as a VPS's disk (decision 0021), at
// Generation and on the copy CopySeq.
type VolumeCopy struct {
	ID         string `json:"id"`
	Generation int64  `json:"generation"`
	CopySeq    int64  `json:"copy_seq"`
	CopyKey    string `json:"copy_key"`
	SizeMB     int    `json:"size_mb"`
}

// LabVolumeSlotsMax is how many spare disks a sandbox's machine has for
// volumes, and so how many volumes a sandbox may have.
const LabVolumeSlotsMax = 2

// VolumeIDPrefix starts every sandbox volume's id (a VPS's never does): a
// copy request's id says which of the two it is about.
const VolumeIDPrefix = "sv_"

// SandboxRestartFence: a machine that hasn't heard from the control plane
// for this long stops its sandboxes that start again elsewhere
// (LabSpec.Restart, decision 0067). The control plane starts them again
// elsewhere only once it hasn't heard from the machine for longer (two
// minutes); a sync it holds open (10 s) makes the gap no smaller than
// half a minute: the old one has stopped before the new one starts.
const SandboxRestartFence = 75 * time.Second

// LabEgress is how a sandbox's filter reaches the internet through a gateway
// (decision 0064): over TLS to Gateway, whose certificate's key is Pin, it
// asks for each connection (CONNECT) with Token, which the gateway knows as
// this sandbox's. Address is the gateway's outgoing address, which websites
// see.
type LabEgress struct {
	Gateway string `json:"gateway"` // host:port of its proxy; "": none yet
	Pin     string `json:"pin"`     // base64 SHA-256 of its certificate's public key
	Token   string `json:"token"`
	Address string `json:"address,omitempty"`
}

// String keeps the token out of logs.
func (e LabEgress) String() string {
	if e.Gateway == "" {
		return "a gateway not ready yet"
	}
	return "the gateway at " + e.Gateway + " (" + e.Address + ")"
}

// LabSecret is one of a sandbox's API keys (decision 0063). Hosts are names
// as an internet allow list has them (example.com or *.example.com); the
// sandbox's list has them too.
type LabSecret struct {
	Name        string   `json:"name"`
	Placeholder string   `json:"placeholder"`
	Value       string   `json:"value"`
	Hosts       []string `json:"hosts"`
}

// String never shows a secret's value, so a spec logged by mistake keeps it.
func (s LabSecret) String() string {
	return s.Name + " (" + s.Placeholder + ") for " + strings.Join(s.Hosts, ", ")
}

// LabInternet is what a sandbox may reach on the internet: websites (TCP 80
// and 443) whose names match Allow. A name is example.com (that name only),
// *.example.com (any name under it, not itself), or * (any public website).
type LabInternet struct {
	Allow []string `json:"allow"`
}

// LabMachineSpec is one machine of a lab session, as the Labs API takes it.
type LabMachineSpec struct {
	Name     string   `json:"name"`
	Main     bool     `json:"main,omitempty"`
	Image    string   `json:"image"`
	Packages []string `json:"packages,omitempty"`
	Build    string   `json:"build,omitempty"`
	Setup    string   `json:"setup,omitempty"`
	Boot     string   `json:"boot,omitempty"`
	Shutdown string   `json:"shutdown,omitempty"`
	MemMB    int      `json:"mem_mb"`
	CPUs     float64  `json:"cpus"`
	VM       bool     `json:"vm,omitempty"`
	// Dockerfile: its disk is built from this Dockerfile (decision 0065), with
	// Files (path: content) beside it as the build's context, in place of
	// Image, Packages and Build. Image then names its last stage's base, for
	// the CPU types it can run on.
	Dockerfile string            `json:"dockerfile,omitempty"`
	Files      map[string]string `json:"files,omitempty"`
	// NIC: the machine has a network card, from its template's first boot
	// on, so a snapshot restored from it can be given the internet (agent
	// sandboxes, decision 0049). Unconnected, it reaches nothing.
	NIC bool `json:"nic,omitempty"`
	// VolumeSlots: the machine has this many spare disks from its template's
	// first boot on (decision 0066), small and empty, so that a copy
	// restored from it can have volumes in their place (LabSpec.Volumes). 0:
	// none (every other template keeps its key).
	VolumeSlots int `json:"volume_slots,omitempty"`
}

// LabReport is how a lab session is on its machine.
type LabReport struct {
	ID         string `json:"id"`
	Generation int64  `json:"generation"`
	State      string `json:"state"`
	// While preparing: the step (image, boot, setup), how far, and a word on it.
	Step    string `json:"step,omitempty"`
	Percent int    `json:"percent,omitempty"`
	Detail  string `json:"detail,omitempty"`
	Error   string `json:"error,omitempty"`
	// Blocked: a sandbox with the internet: the last websites its filter
	// turned away, newest last (at most 20).
	Blocked []string `json:"blocked,omitempty"`
	// PausedMB: a paused sandbox (decision 0061): what its saved memory takes
	// on this machine's disk, in MB, while it is stopped.
	PausedMB int `json:"paused_mb,omitempty"`
	// Woke: a paused sandbox just ready again: "memory" when it carried on
	// from its saved memory, "disk" when that could not be used and it booted
	// from its disk (its files are there; the programs it ran are not).
	Woke string `json:"woke,omitempty"`
	// Log: a template's build (LabSpec.TemplateOnly): the end of what its
	// Dockerfile's build wrote (at most LabBuildLogMax bytes), ready or failed.
	Log string `json:"log,omitempty"`
}

// LabBuildLogMax is how much of a template build's output its report keeps.
const LabBuildLogMax = 16 << 10
