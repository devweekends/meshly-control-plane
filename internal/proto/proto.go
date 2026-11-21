// Package proto holds the JSON contract shared by the control plane, the agent,
// the desktop app and the CLI.
//
// Words used throughout:
//   - workload: what a consumer asked for (a service with a URL, or a job)
//   - instance: one running copy (or one attempt) of a workload on one machine
//   - device:   the whole computer as its own OS sees it (Windows on a laptop),
//     as opposed to the WSL virtual machine the agent runs in
package proto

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
	At         int64   `json:"at"` // when it was measured (ms)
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
}

// Sample is one metrics reading. Instance "" is the whole device, "*" is all of
// Meshly's containers together, anything else one instance.
type Sample struct {
	At         int64   `json:"at"`
	Instance   string  `json:"instance"`
	CPUPct     float64 `json:"cpu_pct"`   // share of the whole device's CPU, 0 to 100
	CPUMilli   int     `json:"cpu_milli"` // CPU in use, 1000 = one core
	MemMB      int     `json:"mem_mb"`    // memory in use
	MemTotalMB int     `json:"mem_total_mb,omitempty"`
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
}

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
