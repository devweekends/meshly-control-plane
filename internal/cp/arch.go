package cp

import (
	"log"
	"strings"
	"time"
)

// CPU types. Machines were all x86 (linux/amd64) until Macs joined: on a Mac
// with an Apple chip the agent runs in an ARM Linux VM (linux/arm64). ARM Linux
// servers join too. Both can run only images that have a build for ARM. Each
// agent reports its CPU type
// (machines.arch, Go's names: amd64, arm64); agents from before that report
// nothing, and they all run on x86.
//
// What an image was built for is read from its registry when it is deployed
// (readImage) and kept in image_platforms. Every image a deploy accepts has an
// x86 build, so x86 machines take anything, as before. A machine of another
// CPU type takes an image only when its platforms, as read then, include that
// type: one whose registry could not be read stays on x86 machines.
//
// An image built here is read from our own registry when its build ends
// (noteBuiltPlatforms, builds.go). Builders are x86 servers; one that can run
// ARM programs (QEMU) builds each app for ARM too and pushes an index of both,
// so the app may run on Macs. If the ARM build fails, the app gets its x86
// build alone and stays on x86 machines.
//
// Lab images are read the same way when a lab session is created
// (labImageArches, labs.go), and kept here too. A session goes only to lab
// machines of a CPU type that every one of its images has a build for.

// x86 says whether m runs x86 images: amd64, or an agent too old to say.
func (m machineRow) x86() bool { return m.arch == "" || m.arch == "amd64" }

// runsOn says whether an image built for platforms (os/arch[/variant], e.g.
// linux/arm64/v8) runs on a Linux machine whose CPU type is arch.
func runsOn(platforms []string, arch string) bool {
	for _, p := range platforms {
		if p == "linux/"+arch || strings.HasPrefix(p, "linux/"+arch+"/") {
			return true
		}
	}
	return false
}

// notePlatforms keeps what image at digest was built for, for the scheduler.
func (s *Server) notePlatforms(image, digest string, platforms []string) {
	if digest == "" || len(platforms) == 0 {
		return
	}
	if _, err := s.db.Exec(`INSERT INTO image_platforms(image, digest, platforms, read_at) VALUES (?, ?, ?, ?)
ON CONFLICT (image, digest) DO UPDATE SET platforms = excluded.platforms, read_at = excluded.read_at`,
		image, digest, strings.Join(platforms, ","), nowMS()); err != nil {
		log.Printf("image platforms: %s: %v", image, err)
	}
}

// imagePlatforms is what image at digest was built for, or nothing when that
// was never read.
func imagePlatforms(q querier, image, digest string) []string {
	var p string
	if digest == "" || q.QueryRow(`SELECT platforms FROM image_platforms WHERE image = ? AND digest = ?`, image, digest).Scan(&p) != nil || p == "" {
		return nil
	}
	return strings.Split(p, ",")
}

// labArchList is the CPU types lab machines have: x86 servers and laptops,
// and ARM servers and the VM of a Mac.
var labArchList = []string{"amd64", "arm64"}

// archesFor is the lab CPU types (labArchList) an image built for platforms
// runs on. Registries spell CPU types as Go does (amd64, arm64); x86_64 and
// aarch64, which some images' configs say, count as those, as they do in the
// agent's own check of an image.
func archesFor(platforms []string) []string {
	goNames := strings.NewReplacer("linux/x86_64", "linux/amd64", "linux/aarch64", "linux/arm64")
	named := make([]string, len(platforms))
	for i, p := range platforms {
		named[i] = goNames.Replace(p)
	}
	var out []string
	for _, a := range labArchList {
		if runsOn(named, a) {
			out = append(out, a)
		}
	}
	return out
}

// platformsFresh is how long what an image's tag was built for is trusted
// without asking its registry again: a lab's image is read about once an
// hour, not at every session. A lab is never refused from it (labArches).
const platformsFresh = time.Hour

// recentPlatforms is what image, by name, was last read to be built for, if
// that was within platformsFresh of now; nothing otherwise.
func recentPlatforms(q querier, image string, now int64) []string {
	var p string
	if q.QueryRow(`SELECT platforms FROM image_platforms WHERE image = ? AND read_at > ? ORDER BY read_at DESC LIMIT 1`,
		image, now-platformsFresh.Milliseconds()).Scan(&p) != nil || p == "" {
		return nil
	}
	return strings.Split(p, ",")
}
