// Package proto holds the JSON contract shared by the control plane, the agent and the CLI.
//
// Words used throughout:
//   - workload: what a user asked for (a service or a job)
//   - instance: one running copy (or one attempt) of a workload on one machine
//   - unit:     Atrium only, a fixed slice of a server (CPU + RAM) given to an owner;
//     an instance runs inside a unit and takes the unit's size. Meshly has no units.
package proto

// Product modes. One code base, one control plane per mode.
const (
	ModeMeshly = "meshly" // consumer laptops: live spare capacity, owner always comes first
	ModeAtrium = "atrium" // organization servers: capacity handed out as units
)

// Instance states. "assigned", "starting" and "running" are active: they hold
// capacity and appear in the machine's desired state.
const (
	StateAssigned = "assigned"
	StateStarting = "starting"
	StateRunning  = "running"
	StateExited   = "exited"  // a job finished (see exit code)
	StateFailed   = "failed"  // could not start, or a service kept crashing
	StateLost     = "lost"    // its machine went silent
	StateEvicted  = "evicted" // Meshly: removed because the owner needed the memory
	StateStopped  = "stopped" // removed by the user or its unit was revoked
)

// Workload kinds.
const (
	KindService = "service" // long-running, reachable through Piko
	KindJob     = "job"     // runs to completion, returns exit code and output
)

type EnrollRequest struct {
	Key      string `json:"key"`
	Name     string `json:"name"`
	CPUMilli int    `json:"cpu_milli"`
	MemMB    int    `json:"mem_mb"`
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
	Output   string `json:"output,omitempty"`
	Error    string `json:"error,omitempty"`
}

// HostReport comes from the agent's host reporter on every sync.
type HostReport struct {
	CPUBusyPct   float64 `json:"cpu_busy_pct"`   // whole machine, owner included
	MemTotalMB   int     `json:"mem_total_mb"`   // whole machine
	MemAvailMB   int     `json:"mem_avail_mb"`   // what the kernel says is available
	FreeCPUMilli int     `json:"free_cpu_milli"` // usable for new work after the owner's reserve
	FreeMemMB    int     `json:"free_mem_mb"`    // usable for new work after the owner's reserve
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
}

// LocalStatus is what the agent's local API tells the desktop app on the same machine.
type LocalStatus struct {
	MachineID     string          `json:"machine_id"`
	Name          string          `json:"name"`
	Mode          string          `json:"mode"`
	Paused        bool            `json:"paused"`
	LastSyncOK    int64           `json:"last_sync_ok"`
	LastError     string          `json:"last_error,omitempty"`
	OfferCPUMilli int             `json:"offer_cpu_milli"`
	OfferMemMB    int             `json:"offer_mem_mb"`
	ReserveMemMB  int             `json:"reserve_mem_mb"`
	Host          HostReport      `json:"host"`
	Instances     []LocalInstance `json:"instances"`
}

type LocalInstance struct {
	ID       string `json:"id"`
	Workload string `json:"workload"`
	Kind     string `json:"kind"`
	State    string `json:"state"`
	CPUMilli int    `json:"cpu_milli"`
	MemMB    int    `json:"mem_mb"`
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
	Unit     string   `json:"unit,omitempty"` // Atrium: the unit it runs in
}

// SyncResponse always carries the machine's full desired state.
type SyncResponse struct {
	Version      int64          `json:"version"`
	Mode         string         `json:"mode"`
	Instances    []InstanceSpec `json:"instances"`
	PikoToken    string         `json:"piko_token"`
	PikoTokenExp int64          `json:"piko_token_exp"`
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
	CPUMilli int      `json:"cpu_milli"` // Meshly: requested size. Atrium: ignored, the unit sets the size
	MemMB    int      `json:"mem_mb"`
	Replicas int      `json:"replicas"`
	Retries  int      `json:"retries"`
	Owner    string   `json:"owner"` // Atrium: whose units it may use
}

// UnitRequest creates units on a machine (Atrium). With Count > 0 the machine's
// whole offer is split into Count equal units.
type UnitRequest struct {
	Machine  string `json:"machine"` // id or name
	CPUMilli int    `json:"cpu_milli"`
	MemMB    int    `json:"mem_mb"`
	Count    int    `json:"count"`
	Owner    string `json:"owner"`
}

type UnitAssign struct {
	Owner string `json:"owner"`
}

type UnitView struct {
	ID       string `json:"id"`
	Machine  string `json:"machine"`
	CPUMilli int    `json:"cpu_milli"`
	MemMB    int    `json:"mem_mb"`
	Owner    string `json:"owner"`
	Workload string `json:"workload,omitempty"` // what runs in it now
}

type MachineView struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Status       string     `json:"status"`
	CPUMilli     int        `json:"cpu_milli"`
	MemMB        int        `json:"mem_mb"`
	FreeCPUMilli int        `json:"free_cpu_milli"` // what the assigner may still use
	FreeMemMB    int        `json:"free_mem_mb"`
	Host         HostReport `json:"host"`
	Units        int        `json:"units"`
	LastSeen     int64      `json:"last_seen"`
	Version      int64      `json:"version"`
}

type InstanceView struct {
	ID       string `json:"id"`
	Machine  string `json:"machine"`
	Unit     string `json:"unit,omitempty"`
	Attempt  int    `json:"attempt"`
	State    string `json:"state"`
	ExitCode *int   `json:"exit_code,omitempty"`
	Output   string `json:"output,omitempty"`
	Error    string `json:"error,omitempty"`
	Updated  int64  `json:"updated"`
}

type WorkloadView struct {
	WorkloadRequest
	ID        string         `json:"id"`
	State     string         `json:"state"`
	URL       string         `json:"url,omitempty"` // services: the public address visitors use
	Instances []InstanceView `json:"instances"`
}

type RouteView struct {
	Endpoint string   `json:"endpoint"`
	Machines []string `json:"machines"`
	URL      string   `json:"url,omitempty"`
}
