package labguest

// Volumes (decision 0066). A sandbox's machine has spare disks from its
// template's first boot on: small empty files, the guest's vdb and vdc. A
// sandbox with a volume gets the volume's file in its spare disk's place
// (its machine has Firecracker open the new file, so the guest sees its
// size), and the mount op mounts it where the sandbox wants it. Before the
// machine stops, the unmount op writes out what is still only in memory.
//
// The guest never makes a volume's filesystem: its machine makes a new
// volume (an empty ext4 disk) before the sandbox starts, so an image
// without e2fsprogs gets volumes too.

import (
	"fmt"
	"net"
	"path"
	"strings"
	"time"
)

// OpMount mounts Request.Volumes; OpUnmount writes each out and unmounts it.
const (
	OpMount   = "mount"
	OpUnmount = "unmount"
)

// SandboxVolumes is in every guest agent that answers the mount and unmount
// ops; the host's agent looks for it in its guest agent's program
// (HasSandboxVolumes) before it gives sandboxes volumes.
const SandboxVolumes = "labguest/sandbox-volumes/v1"

// HasSandboxVolumes reports whether a guest agent's program answers the
// mount and unmount ops.
func HasSandboxVolumes(program []byte) bool {
	return strings.Contains(string(program), SandboxVolumes)
}

// VolumeMount is one volume a mount op mounts: the spare disk of Slot (1 is
// vdb), which holds SizeBytes once its machine has given it the volume's
// file, at Path, an absolute path.
type VolumeMount struct {
	Slot      int    `json:"slot"`
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
}

// volumeWait is how long a mount waits for a volume's disk to show its size.
const volumeWait = 15 * time.Second

// volumeDevice is a slot's disk's name: vdb for 1 (vda is the sandbox's own).
func volumeDevice(slot int) string { return "vd" + string(rune('a'+slot)) }

// checkVolumes says what is wrong with a mount or unmount's volumes, if
// anything (Reply.OK when nothing is).
func checkVolumes(vols []VolumeMount) Reply {
	if len(vols) > 8 {
		return Reply{Code: "invalid", Error: "at most 8 volumes"}
	}
	seen := map[string]bool{}
	for _, v := range vols {
		switch {
		case v.Slot < 1 || v.Slot > 8:
			return Reply{Code: "invalid", Error: fmt.Sprintf("a volume's slot is 1 to 8, not %d", v.Slot)}
		case !path.IsAbs(v.Path) || path.Clean(v.Path) != v.Path || v.Path == "/":
			return Reply{Code: "invalid", Error: fmt.Sprintf("a volume's path is an absolute path, not %q", v.Path)}
		case v.SizeBytes <= 0:
			return Reply{Code: "invalid", Error: "a volume has a size"}
		case seen[v.Path] || seen[volumeDevice(v.Slot)]:
			return Reply{Code: "invalid", Error: "two volumes in one place"}
		}
		seen[v.Path], seen[volumeDevice(v.Slot)] = true, true
	}
	return Reply{OK: true}
}

// Mount asks the guest agent to mount vols (OpMount), each where its Path
// says; one mounted there already is left as it is. A guest agent from
// before volumes answers "unknown op".
func Mount(conn net.Conn, vols []VolumeMount) error {
	return volumeOp(conn, OpMount, vols, time.Duration(len(vols))*volumeWait+10*time.Second)
}

// Unmount asks the guest agent to write vols out and unmount them
// (OpUnmount): a volume a program still uses is written out, and stays
// mounted.
func Unmount(conn net.Conn, vols []VolumeMount) error {
	return volumeOp(conn, OpUnmount, vols, 30*time.Second)
}

func volumeOp(conn net.Conn, op string, vols []VolumeMount, limit time.Duration) error {
	conn.SetDeadline(time.Now().Add(limit))
	defer conn.SetDeadline(time.Time{})
	r, err := startOp(conn, Request{Op: op, Volumes: vols}, 1<<16)
	if err != nil {
		return err
	}
	if !r.OK {
		return refused(r)
	}
	return nil
}
