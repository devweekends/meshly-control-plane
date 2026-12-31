package cp

import (
	"database/sql"
	"sync"

	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Desired-state store: what should run on each machine, with a version number
// that goes up on every change. Every sync reply carries the whole list, each
// copy's secrets included as its cloud allows (secrets.go).

func bumpVersion(tx *sql.Tx, machineID string) error {
	_, err := tx.Exec(`UPDATE machines SET version = version + 1 WHERE id = ?`, machineID)
	return err
}

func (s *Server) desiredInstances(machineID string) ([]proto.InstanceSpec, error) {
	rows, err := s.db.Query(`
SELECT i.id, w.id, COALESCE(w.org_id, ''), w.name, w.kind, w.image, i.digest, w.cmd, w.env, w.port, w.cpu_milli, w.mem_mb, i.attempt,
  w.created_by, i.role, w.logs_until > ?, w.source != '', w.health
FROM instances i
JOIN workloads w ON w.id = i.workload_id
WHERE i.machine_id = ? AND i.state IN `+active+` ORDER BY i.created_at`, nowMS(), machineID)
	if err != nil {
		return nil, err
	}
	out := []proto.InstanceSpec{}
	var clouds [][2]string // each copy's workload and organization, for its secrets
	for rows.Next() {
		var sp proto.InstanceSpec
		var workload, org, image, digest, cmd, env, health string
		var fromSource bool
		if err := rows.Scan(&sp.ID, &workload, &org, &sp.Workload, &sp.Kind, &image, &digest, &cmd, &env, &sp.Port, &sp.CPUMilli, &sp.MemMB,
			&sp.Attempt, &sp.Owner, &sp.Role, &sp.FollowLogs, &fromSource, &health); err != nil {
			rows.Close()
			return nil, err
		}
		sp.Image = pinned(image, digest) // the copy's own build: during a redeploy, old and new differ
		sp.Cmd = decodeCmd(cmd)
		e := decodeEnv(env)
		if fromSource {
			e = sourceEnv(e, sp.Port) // added here, not saved: builds see only what the owner set
		}
		if len(e) > 0 {
			sp.Env = e
		}
		if sp.Kind == proto.KindService {
			sp.Endpoint = sp.Workload
			hc := decodeHealth(health) // apps from before health checks: the default TCP check
			sp.Health = &hc
		}
		out = append(out, sp)
		clouds = append(clouds, [2]string{workload, org})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Env = s.addSecrets(out[i].Env, clouds[i][0], clouds[i][1], out[i].ID)
	}
	return out, nil
}

func (s *Server) desired(machineID string) (proto.SyncResponse, error) {
	resp := proto.SyncResponse{Mode: proto.ModeMeshly}
	if err := s.db.QueryRow(`SELECT version FROM machines WHERE id = ?`, machineID).Scan(&resp.Version); err != nil {
		return resp, err
	}
	insts, err := s.desiredInstances(machineID)
	if err != nil {
		return resp, err
	}
	resp.Instances = insts
	if resp.VPS, resp.VPSRemove, err = s.desiredVPS(machineID); err != nil {
		return resp, err
	}
	resp.VPSPrefetch = s.prefetchFor(machineID) // VPSs moving here, fetched ahead (decision 0054)
	if resp.Labs, err = s.desiredLabs(machineID); err != nil {
		return resp, err
	}
	resp.SandboxTemplates = s.desiredSandboxTemplates(machineID) // made ahead (sandboxes.go)
	resp.LabPrefetch = s.desiredLabPrefetch(machineID)           // the labs' downloads, made ahead (labprefetch.go)
	resp.VolumesGone = s.volumesGone(machineID)
	resp.VolumeCopies = s.volumeCopies(machineID) // decision 0067                  // deleted volumes' files (sandboxvolumes.go)
	resp.PikoToken, resp.PikoTokenExp = s.pikoToken(endpointsOf(insts))
	if s.buildsOn() {
		resp.Registry = s.cfg.RegistryHost
		if resp.Builds, err = s.desiredBuilds(machineID); err != nil {
			return resp, err
		}
	}
	return resp, nil
}

// notifier wakes a machine's held sync request when its desired state changes.
type notifier struct {
	mu    sync.Mutex
	chans map[string]chan struct{}
}

func newNotifier() *notifier { return &notifier{chans: map[string]chan struct{}{}} }

func (n *notifier) wait(id string) <-chan struct{} {
	n.mu.Lock()
	defer n.mu.Unlock()
	ch, ok := n.chans[id]
	if !ok {
		ch = make(chan struct{})
		n.chans[id] = ch
	}
	return ch
}

func (n *notifier) wake(id string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if ch, ok := n.chans[id]; ok {
		close(ch)
		delete(n.chans, id)
	}
}
