package proto

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// Labs downloaded ahead: a lab machine downloads what every lab needs before
// it takes lab sessions, so a learner's first start of a lab needn't wait
// minutes for images, packages and tools. The control plane lists the labs'
// machines (SyncResponse.LabPrefetch: the labs run in the last weeks, each
// machine's downloads once); the agent builds each one's image (its packages
// and build script, which is all that reaches the network: a lab's setup has
// none) and says which it holds (SyncRequest.LabsPrefetch). The control plane
// sends lab sessions only to a machine that has tried every download once,
// and first to one that holds the session's.

// LabDownloadSpec is what of a lab machine decides its downloads: its image,
// packages and build script, and whether it is a VM (whose image and packages
// the agent sets, with the container images Docker gets).
func LabDownloadSpec(m LabMachineSpec) LabMachineSpec {
	return LabMachineSpec{Name: "prefetch", Image: m.Image, Packages: m.Packages, Build: m.Build, VM: m.VM}
}

// LabDownloadKey names a lab machine's downloads: machines of different labs
// with the same image, packages and build script share it.
func LabDownloadKey(m LabMachineSpec) string {
	b, _ := json.Marshal(struct {
		Image    string   `json:"image"`
		Packages []string `json:"packages"`
		Build    string   `json:"build"`
		VM       bool     `json:"vm"`
	}{m.Image, m.Packages, m.Build, m.VM})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// LabsPrefetchReport is how far a lab machine is with the downloads the
// control plane listed. An agent that downloads ahead sends it on every sync,
// even with nothing listed; an older agent sends none.
type LabsPrefetchReport struct {
	// Ready: every listed download has been tried once since the agent
	// started (each is held or failed): the machine takes lab sessions.
	// Downloads listed later are made in the background.
	Ready bool `json:"ready"`
	// Have are the LabDownloadKey of the listed machines whose downloads this
	// machine holds.
	Have  []string `json:"have,omitempty"`
	Total int      `json:"total"`
	// Doing is what it downloads now, such as "ubuntu:24.04 with 3 packages".
	Doing string `json:"doing,omitempty"`
	// Failed are the downloads whose last try failed (it tries again later).
	Failed []LabPrefetchFailure `json:"failed,omitempty"`
}

// LabPrefetchFailure is a download whose last try failed.
type LabPrefetchFailure struct {
	Key   string `json:"key"`
	Image string `json:"image"`
	Error string `json:"error"`
}
