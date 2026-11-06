package cp

import (
	"log"
	"net/http"

	"fyp/internal/proto"
)

// Builds: an app's source code turned into the image its machines run.
//
// Builders are machines the platform admin trusts as much as the platform
// itself: what they build runs on every machine an app moves to, so a cheating
// builder could plant code in other people's apps. They run no apps, so no
// app can tamper with a build either.

const machineBuilder = "builder"

// handleSetMachineRole makes a machine a builder, or an ordinary machine again.
// The copies a new builder ran move elsewhere at once.
func (s *Server) handleSetMachineRole(w http.ResponseWriter, r *http.Request, u account) {
	var req struct {
		Role string `json:"role"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Role != "" && req.Role != machineBuilder {
		fail(w, 400, `role is "builder" or "" (runs apps)`)
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer tx.Rollback()
	id := r.PathValue("id")
	var org, role string
	if err := tx.QueryRow(`SELECT COALESCE(org_id, ''), role FROM machines WHERE id = ? AND status != 'removed' FOR UPDATE`, id).
		Scan(&org, &role); err != nil {
		fail(w, 404, "no such machine")
		return
	}
	if org != "" {
		fail(w, 400, "builders are community machines for now: an organization's servers cannot be one yet")
		return
	}
	if role != req.Role {
		now := nowMS()
		tx.Exec(`UPDATE machines SET role = ? WHERE id = ?`, req.Role, id)
		if req.Role == machineBuilder {
			if err := markLost(tx, id, proto.StateEvicted, now); err != nil {
				fail(w, 500, err.Error())
				return
			}
		}
		if bumpVersion(tx, id) != nil || tx.Commit() != nil {
			fail(w, 500, "could not change the machine")
			return
		}
		s.waits.wake(id)
		s.kickAssigner()
		log.Printf("web: admin %s set machine %s's role to %q", u.Email, id, req.Role)
	}
	writeJSON(w, 200, map[string]string{"id": id, "role": req.Role})
}
