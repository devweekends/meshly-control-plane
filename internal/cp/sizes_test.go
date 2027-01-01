package cp

import "testing"

// The sizes as the landing page gives them, and what a control plane with
// other sizes left behind: everything keeps its CPU, memory and price, under
// the name of the size it has.
func TestSizes(t *testing.T) {
	s, base := newTestServer(t)
	admin := newWeb(t, base)
	signup(t, admin, "admin@example.com", roleConsumer, "")
	for name, want := range map[string][3]int{"small": {2, 500, 512}, "medium": {4, 1000, 1024}, "large": {8, 2000, 2048}} {
		got := sizesView()[name].(map[string]int)
		if got["units"] != want[0] || got["cpu_milli"] != want[1] || got["mem_mb"] != want[2] {
			t.Fatalf("%s: %v, want %v", name, got, want)
		}
	}

	// A quarter of a core and 256 MB was small, half a core and 512 MB medium,
	// 1 core and 1 GB large.
	for name, was := range map[string][4]any{"a": {"small", 250, 256, 1}, "b": {"medium", 500, 512, 2}, "c": {"large", 1000, 1024, 4}, "d": {"custom", 500, 512, 2}} {
		if code := admin.do("POST", "/api/v1/jobs", map[string]any{"name": name, "image": "docker.io/library/alpine"}, nil); code != 200 {
			t.Fatalf("job %s: %d", name, code)
		}
		if _, err := s.db.Exec(`UPDATE jobs SET size = ?, cpu_milli = ?, mem_mb = ?, units = ? WHERE name = ?`, was[0], was[1], was[2], was[3], name); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 { // every start does it again
		if err := renameSizes(s.db); err != nil {
			t.Fatal(err)
		}
	}
	// Saved again with one thing changed: the same size, at the same price.
	for name, want := range map[string]struct {
		size       string
		mem, units int
	}{"a": {"custom", 256, 1}, "b": {"small", 512, 2}, "c": {"medium", 1024, 4}, "d": {"custom", 512, 2}} {
		for _, body := range []map[string]any{nil, {"retries": 1}} {
			if body != nil {
				if code := admin.do("PUT", "/api/v1/jobs/"+name, body, nil); code != 200 {
					t.Fatalf("saving job %s: %d", name, code)
				}
			}
			var size string
			var mem, units int
			s.db.QueryRow(`SELECT size, mem_mb, units FROM jobs WHERE name = ?`, name).Scan(&size, &mem, &units)
			if size != want.size || mem != want.mem || units != want.units {
				t.Fatalf("job %s (saved: %v): %s, %d MB, %d units, want %+v", name, body != nil, size, mem, units, want)
			}
		}
	}
}
