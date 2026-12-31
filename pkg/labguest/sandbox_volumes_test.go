package labguest

import (
	"bufio"
	"encoding/json"
	"net"
	"strings"
	"testing"
)

func TestCheckVolumes(t *testing.T) {
	ok := []VolumeMount{{Slot: 1, Path: "/data", SizeBytes: 1 << 30}, {Slot: 2, Path: "/home/user/cache", SizeBytes: 5 << 30}}
	if r := checkVolumes(ok); !r.OK {
		t.Fatalf("good volumes refused: %s", r.Error)
	}
	for name, vols := range map[string][]VolumeMount{
		"no slot":       {{Path: "/data", SizeBytes: 1}},
		"slot too big":  {{Slot: 9, Path: "/data", SizeBytes: 1}},
		"relative":      {{Slot: 1, Path: "data", SizeBytes: 1}},
		"not clean":     {{Slot: 1, Path: "/data/../etc", SizeBytes: 1}},
		"root":          {{Slot: 1, Path: "/", SizeBytes: 1}},
		"no size":       {{Slot: 1, Path: "/data"}},
		"same path":     {{Slot: 1, Path: "/data", SizeBytes: 1}, {Slot: 2, Path: "/data", SizeBytes: 1}},
		"same disk":     {{Slot: 1, Path: "/a", SizeBytes: 1}, {Slot: 1, Path: "/b", SizeBytes: 1}},
		"trailing dash": {{Slot: 1, Path: "/data/", SizeBytes: 1}},
	} {
		if r := checkVolumes(vols); r.OK || r.Code != "invalid" {
			t.Errorf("%s: got %+v", name, r)
		}
	}
	if volumeDevice(1) != "vdb" || volumeDevice(2) != "vdc" {
		t.Fatalf("devices %s %s", volumeDevice(1), volumeDevice(2))
	}
}

func TestPongSaysItMountsVolumes(t *testing.T) {
	if p := pong(); p.Vol != SandboxVolumes {
		t.Fatalf("pong %+v", p)
	}
	if !HasSandboxVolumes([]byte("...\x00"+SandboxVolumes+"\x00...")) || HasSandboxVolumes([]byte("labguest/sandbox-ops/v1")) {
		t.Fatal("HasSandboxVolumes")
	}
}

// The host's side sends the volumes as the guest takes them, and a refusal
// comes back as a *ReplyError.
func TestMountSendsTheVolumes(t *testing.T) {
	host, guest := net.Pipe()
	got := make(chan Request, 1)
	go func() {
		line, _ := bufio.NewReader(guest).ReadBytes('\n')
		var req Request
		json.Unmarshal(line, &req)
		got <- req
		writeJSON(guest, Reply{Code: "failed", Error: "mounting the volume at /data: invalid argument"})
		guest.Close()
	}()
	err := Mount(host, []VolumeMount{{Slot: 1, Path: "/data", SizeBytes: 1 << 30}})
	req := <-got
	if req.Op != OpMount || len(req.Volumes) != 1 || req.Volumes[0].Path != "/data" || req.Volumes[0].SizeBytes != 1<<30 {
		t.Fatalf("request %+v", req)
	}
	var re *ReplyError
	if err == nil || !strings.Contains(err.Error(), "invalid argument") {
		t.Fatalf("got %v", err)
	} else if !asReplyError(err, &re) || re.Reply.Code != "failed" {
		t.Fatalf("not a reply error: %v", err)
	}
}

func asReplyError(err error, re **ReplyError) bool {
	r, ok := err.(*ReplyError)
	*re = r
	return ok
}
