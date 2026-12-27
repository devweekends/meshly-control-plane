package cp

import (
	"context"
	"strings"
	"testing"
)

// A Mac's agent runs in an ARM Linux VM: it may take an app only when the
// app's image is known to have an ARM build, and never a VPS, whose disk is an
// x86 system. x86 machines take what they always took.
func TestARMMachinesTakeOnlyImagesBuiltForThem(t *testing.T) {
	s, _ := newTestServer(t)
	now := nowMS()
	online := func(id, arch string) {
		t.Helper()
		if _, err := s.db.Exec(`INSERT INTO machines(id, name, token_hash, cpu_milli, mem_mb, host_free_cpu, host_free_mem,
  status, last_seen, synced_at, created_at, arch, vps_store, vps_room_mb)
VALUES (?, ?, 'x', 4000, 4096, 4000, 4096, 'online', ?, ?, ?, ?, TRUE, 100000)`, id, id, now, now, now, arch); err != nil {
			t.Fatal(err)
		}
	}
	setStatusTo := func(id, status string) {
		t.Helper()
		if _, err := s.db.Exec(`UPDATE machines SET status = ? WHERE id = ?`, status, id); err != nil {
			t.Fatal(err)
		}
	}
	const image, digest = "docker.io/library/web:1", "sha256:0123"
	w := workloadRow{id: "w-1", name: "web", image: image, digest: digest, cpu: 500, mem: 256, mode: "spot"}
	picks := func() string {
		t.Helper()
		tx, err := s.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		c, ok := s.pick(tx, w, communityStrategy{}, nowMS())
		if !ok {
			return ""
		}
		return c.ID
	}

	online("m-mac", "arm64")
	if got := picks(); got != "" {
		t.Fatalf("an image never read went to the Mac (%s)", got)
	}
	// A deploy reads the image: x86 only.
	s.imageInfoOf = func(ctx context.Context, image, digest string) (imageInfo, error) {
		return imageInfo{Platforms: []string{"linux/amd64"}, Amd64: true}, nil
	}
	if _, err := s.readImage(context.Background(), "test", image, digest); err != nil {
		t.Fatal(err)
	}
	if got := picks(); got != "" {
		t.Fatalf("an x86-only image went to the Mac (%s)", got)
	}
	// The tag was pushed again with an ARM build too.
	s.imageInfoOf = func(ctx context.Context, image, digest string) (imageInfo, error) {
		return imageInfo{Platforms: []string{"linux/amd64", "linux/arm64/v8"}, Amd64: true}, nil
	}
	if _, err := s.readImage(context.Background(), "test", image, digest); err != nil {
		t.Fatal(err)
	}
	if got := picks(); got != "m-mac" {
		t.Fatalf("an image with an ARM build: got %q, want the Mac", got)
	}
	// Another build of it, never read, stays off the Mac again.
	w.digest = "sha256:4567"
	if got := picks(); got != "" {
		t.Fatalf("a build never read went to the Mac (%s)", got)
	}

	// x86 machines, including agents too old to say, take any image.
	setStatusTo("m-mac", "offline")
	online("m-old", "")
	if got := picks(); got != "m-old" {
		t.Fatalf("an agent that doesn't say its CPU: got %q, want it", got)
	}
	setStatusTo("m-old", "offline")
	online("m-x86", "amd64")
	if got := picks(); got != "m-x86" {
		t.Fatalf("an x86 machine: got %q, want it", got)
	}

	// VPSs: x86 machines only.
	setStatusTo("m-mac", "online")
	fit, err := vpsTargets(s.db, vpsPlace{id: "v-1", cpu: 500, mem: 256, disk: 1024}, "", nowMS())
	if err != nil {
		t.Fatal(err)
	}
	if len(fit) != 1 || fit[0].ID != "m-x86" {
		var ids []string
		for _, f := range fit {
			ids = append(ids, f.ID)
		}
		t.Fatalf("VPS targets: %v, want only the x86 machine", ids)
	}
}

// A machine that joined but has not checked in yet has not said its CPU type:
// it gets no app until it does, so an ARM one is never taken for x86.
func TestNoAppBeforeTheFirstCheckIn(t *testing.T) {
	s, _ := newTestServer(t)
	now := nowMS()
	if _, err := s.db.Exec(`INSERT INTO machines(id, name, token_hash, cpu_milli, mem_mb, host_free_cpu, host_free_mem,
  status, last_seen, created_at) VALUES ('m-new', 'new', 'x', 4000, 4096, 4000, 4096, 'online', ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}
	w := workloadRow{id: "w-1", name: "web", image: "docker.io/library/web:1", digest: "sha256:0123", cpu: 500, mem: 256, mode: "spot"}
	picks := func() string {
		t.Helper()
		tx, err := s.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		c, _ := s.pick(tx, w, communityStrategy{}, nowMS())
		return c.ID
	}
	checkIn := func(arch string) {
		t.Helper()
		if _, err := s.db.Exec(`UPDATE machines SET synced_at = ?, arch = ? WHERE id = 'm-new'`, nowMS(), arch); err != nil {
			t.Fatal(err)
		}
	}
	if got := picks(); got != "" {
		t.Fatalf("an app went to %s before it checked in", got)
	}
	checkIn("arm64")
	if got := picks(); got != "" {
		t.Fatalf("an app with no known ARM build went to the ARM machine %s", got)
	}
	checkIn("amd64")
	if got := picks(); got != "m-new" {
		t.Fatalf("after an x86 machine checked in: got %q, want it", got)
	}
}

func TestRunsOn(t *testing.T) {
	for _, c := range []struct {
		platforms []string
		arch      string
		want      bool
	}{
		{[]string{"linux/amd64", "linux/arm64/v8"}, "arm64", true},
		{[]string{"linux/arm64"}, "arm64", true},
		{[]string{"linux/amd64"}, "arm64", false},
		{[]string{"linux/arm/v7"}, "arm64", false},
		{[]string{"windows/arm64"}, "arm64", false},
		{nil, "arm64", false},
	} {
		if got := runsOn(c.platforms, c.arch); got != c.want {
			t.Errorf("runsOn(%v, %s) = %v", c.platforms, c.arch, got)
		}
	}
}

// A lab image's CPU types are the lab machines' (amd64, arm64) it has a
// build for, in labArchList's order; others count for nothing.
func TestArchesFor(t *testing.T) {
	for _, c := range []struct {
		platforms []string
		want      string
	}{
		{[]string{"linux/amd64", "linux/arm64/v8"}, "amd64,arm64"},
		{[]string{"linux/arm64/v8", "linux/amd64", "unknown/unknown"}, "amd64,arm64"},
		{[]string{"linux/amd64"}, "amd64"},
		{[]string{"linux/arm64"}, "arm64"},
		{[]string{"linux/x86_64"}, "amd64"},
		{[]string{"linux/aarch64", "linux/x86_64"}, "amd64,arm64"},
		{[]string{"linux/arm/v7", "linux/s390x", "windows/amd64", "darwin/arm64"}, ""},
		{nil, ""},
	} {
		if got := strings.Join(archesFor(c.platforms), ","); got != c.want {
			t.Errorf("archesFor(%v) = %q, want %q", c.platforms, got, c.want)
		}
	}
}
