package cp

// Labs downloaded ahead (pkg/proto/labprefetch.go). A machine shared with
// labs downloads what the labs need before it takes lab sessions: the first
// start of a Kubernetes lab on a machine with a slow line took about ten
// minutes (2026-12-28), nearly all of it downloads. The list is the labs run
// in the last labPrefetchWindow, each lab's newest version, the most used
// first; machines of different labs with the same image, packages and build
// script are one download (proto.LabDownloadKey). Of Edorax's 117 labs, 183
// machines come to 37 downloads.
//
// A machine whose agent downloads ahead (it sends a report) takes lab
// sessions once it has tried each listed download (labs_ready), and a session
// goes first to a machine that holds its downloads (labMachineWithRoom). An
// agent too old to download ahead takes them as before, after the others.
// Agent sandboxes are left out: their templates are made ahead already
// (sandboxes.go).

import (
	"encoding/json"
	"fmt"
	"log"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

const (
	// labPrefetchWindow: the labs run in this time are downloaded ahead.
	labPrefetchWindow = 30 * 24 * time.Hour
	// labPrefetchMax is the most downloads a machine is given.
	labPrefetchMax = 200
	// labPrefetchFresh is how long the list is kept before it is read again.
	labPrefetchFresh = time.Minute
)

// labPrefetchItem is one download and the CPU types whose machines may get it
// (those its lab's images run on).
type labPrefetchItem struct {
	key    string
	spec   proto.LabMachineSpec
	arches []string
}

type labPrefetchCache struct {
	mu   sync.Mutex
	at   map[string]time.Time
	list map[string][]labPrefetchItem
}

// desiredLabPrefetch is what a lab machine downloads ahead: the labs it may
// run (an organization's own server, its organization's; a community
// machine, every organization's), for its CPU type.
func (s *Server) desiredLabPrefetch(machineID string) []proto.LabMachineSpec {
	var role, org, arch string
	var labs bool
	if err := s.db.QueryRow(`SELECT role, COALESCE(org_id, ''), labs, COALESCE(NULLIF(arch, ''), 'amd64') FROM machines WHERE id = ?`, machineID).
		Scan(&role, &org, &labs, &arch); err != nil || role != proto.RoleLabs || !labs {
		return nil
	}
	var out []proto.LabMachineSpec
	for _, it := range s.labPrefetchList(org) {
		if slices.Contains(it.arches, arch) {
			out = append(out, it.spec)
		}
	}
	return out
}

// labPrefetchList is the downloads of the labs run lately (org "": every
// organization's), the most used labs first, read at most once a minute.
func (s *Server) labPrefetchList(org string) []labPrefetchItem {
	c := &s.labPrefetch
	c.mu.Lock()
	defer c.mu.Unlock()
	if at, ok := c.at[org]; ok && time.Since(at) < labPrefetchFresh {
		return c.list[org]
	}
	since := nowMS() - labPrefetchWindow.Milliseconds()
	rows, err := s.db.Query(`SELECT spec, arches FROM (
  SELECT spec, arches, lab_slug,
    COUNT(*) OVER (PARTITION BY COALESCE(org_id, ''), lab_slug) AS n,
    ROW_NUMBER() OVER (PARTITION BY COALESCE(org_id, ''), lab_slug ORDER BY created_at DESC) AS r
  FROM lab_sessions WHERE kind = 'lab' AND created_at > ? AND (? = '' OR org_id = ?)) t
WHERE r = 1 ORDER BY n DESC, lab_slug`, since, org, org)
	if err != nil {
		log.Printf("labs: the labs to download ahead: %v", err)
		return c.list[org] // the last list, if any
	}
	defer rows.Close()
	var list []labPrefetchItem
	at := map[string]int{}
	for rows.Next() {
		var spec, arches string
		if rows.Scan(&spec, &arches) != nil {
			continue
		}
		var machines []proto.LabMachineSpec
		if json.Unmarshal([]byte(spec), &machines) != nil {
			continue
		}
		for _, m := range machines {
			d := proto.LabDownloadSpec(m)
			if strings.HasPrefix(d.Image, "file://") {
				continue // a machine's own image: nothing to download
			}
			key := proto.LabDownloadKey(d)
			if i, ok := at[key]; ok { // another lab's machine downloads the same
				for _, a := range strings.Split(arches, ",") {
					if !slices.Contains(list[i].arches, a) {
						list[i].arches = append(list[i].arches, a)
					}
				}
				continue
			}
			if len(list) >= labPrefetchMax {
				continue
			}
			at[key] = len(list)
			list = append(list, labPrefetchItem{key: key, spec: d, arches: strings.Split(arches, ",")})
		}
	}
	if c.at == nil {
		c.at, c.list = map[string]time.Time{}, map[string][]labPrefetchItem{}
	}
	c.at[org], c.list[org] = time.Now(), list
	return list
}

// labDownloads is a session's downloads, as a machine reports those it holds.
func labDownloads(machines []proto.LabMachineSpec) string {
	var keys []string
	for _, m := range machines {
		if k := proto.LabDownloadKey(proto.LabDownloadSpec(m)); !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return strings.Join(keys, ",")
}

var labDownloadKeyRE = regexp.MustCompile(`^[0-9a-f]{16}$`)

// labsFetch is a machine's last report as the Labs page shows it.
type labsFetch struct {
	Ready  bool                       `json:"ready"`
	Have   int                        `json:"have"`
	Total  int                        `json:"total"`
	Doing  string                     `json:"doing,omitempty"`
	Failed []proto.LabPrefetchFailure `json:"failed,omitempty"`
}

// recordLabsPrefetch keeps how far a machine is with the labs' downloads
// (nil: its agent doesn't download ahead), and logs when it gets there.
func recordLabsPrefetch(tx labRunner, machineID string, r *proto.LabsPrefetchReport) error {
	if r == nil {
		_, err := tx.Exec(`UPDATE machines SET labs_prefetch = false, labs_ready = false, labs_have = '', labs_fetch = '' WHERE id = ? AND labs_prefetch`, machineID)
		return err
	}
	var have []string
	for _, k := range r.Have {
		if labDownloadKeyRE.MatchString(k) && !slices.Contains(have, k) {
			have = append(have, k)
		}
	}
	sort.Strings(have)
	f := labsFetch{Ready: r.Ready, Have: len(have), Total: max(r.Total, len(have)), Doing: labClip(r.Doing, 200)}
	for _, x := range r.Failed {
		if len(f.Failed) == 20 {
			break
		}
		f.Failed = append(f.Failed, proto.LabPrefetchFailure{Key: labClip(x.Key, 16), Image: labClip(x.Image, 200), Error: labClip(x.Error, 300)})
	}
	b, _ := json.Marshal(f)
	rows, err := tx.Query(`UPDATE machines m SET labs_prefetch = true, labs_ready = ?, labs_have = ?, labs_fetch = ?
FROM (SELECT id, labs_ready FROM machines WHERE id = ?) old WHERE m.id = old.id
RETURNING old.labs_ready, COALESCE(m.org_id, ''), m.role`, r.Ready, strings.Join(have, ","), string(b), machineID)
	if err != nil {
		return err
	}
	var was bool
	var org, role string
	ok := rows.Next() && rows.Scan(&was, &org, &role) == nil
	rows.Close()
	if ok && r.Ready && !was && role == proto.RoleLabs {
		what := "Downloaded the labs: it takes lab sessions now"
		if f.Total > 0 {
			what = fmt.Sprintf("Downloaded the labs (%d of %d): it takes lab sessions now", f.Have, f.Total)
		}
		labEvent(tx, org, "", machineID, "machine", "info", what)
	}
	return nil
}
