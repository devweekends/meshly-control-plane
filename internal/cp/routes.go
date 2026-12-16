package cp

import (
	"net/http"
	"sort"
	"strings"

	"github.com/devweekends/meshly-control-plane/internal/jwt"
	"github.com/devweekends/meshly-control-plane/pkg/proto"
)

// Route table: which public endpoint name is served by which machines. Piko
// routes by these names; the control plane decides who may serve them by putting
// them in each agent's Piko token.

func endpointsOf(insts []proto.InstanceSpec) []string {
	var eps []string
	for _, i := range insts {
		if i.Endpoint != "" {
			eps = append(eps, i.Endpoint)
		}
	}
	return eps
}

// appURL is the public address of an endpoint. Piko takes the endpoint from the
// first part of the host name, so a wildcard DNS name such as *.apps.example.com
// pointing at Piko's proxy port gives every service its own address.
func (s *Server) appURL(endpoint string) string {
	return strings.ReplaceAll(s.cfg.AppURL, "{name}", endpoint)
}

// pikoToken signs the agent's tunnel token: it may serve only these endpoints.
func (s *Server) pikoToken(endpoints []string) (string, int64) {
	return jwt.PikoToken([]byte(s.cfg.PikoSecret), endpoints, s.cfg.TokenTTL)
}

func (s *Server) handleRoutes(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(`SELECT w.name, m.name FROM instances i
JOIN workloads w ON w.id = i.workload_id JOIN machines m ON m.id = i.machine_id
WHERE w.kind = 'service' AND i.state = 'running' ORDER BY w.name`)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	defer rows.Close()
	by := map[string][]string{}
	for rows.Next() {
		var ep, m string
		rows.Scan(&ep, &m)
		by[ep] = append(by[ep], m)
	}
	out := []proto.RouteView{}
	for ep, ms := range by {
		out = append(out, proto.RouteView{Endpoint: ep, Machines: ms, URL: s.appURL(ep)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Endpoint < out[j].Endpoint })
	writeJSON(w, 200, out)
}
