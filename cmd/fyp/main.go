// fyp is the command-line tool for admins and members: enrollment keys,
// machines, units (Atrium), services, jobs and their results.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"fyp/internal/proto"
)

var (
	cpURL = envOr("FYP_CP", "http://localhost:8080")
	token = envOr("FYP_ADMIN_TOKEN", fileOr("/var/lib/fyp/admin-token", "dev-admin-token"))
)

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

// fileOr reads the token up.sh wrote, so local scripts work without exporting it.
func fileOr(path, d string) string {
	if b, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(b))) > 0 {
		return strings.TrimSpace(string(b))
	}
	return d
}

const usage = `usage: fyp <command> [flags]

  key create [-uses 5] [-ttl 24]       create an enrollment key for machines
  machines                             list machines, their state and free capacity
  routes                               list public endpoints and the machines serving them

  deploy NAME -image IMG -port P [-cpu 500] [-mem 256] [-replicas 1] [-owner admin]
                                       run a service, reachable through Piko as endpoint NAME
  run NAME -image IMG [-cpu 500] [-mem 256] [-retries 2] [-owner admin] -- CMD ARGS...
                                       run a job to completion
  ls                                   list workloads and their instances
  result NAME                          show a job's attempts, exit code and output
  rm NAME                              remove a workload

  Atrium only (servers are cut into units; Meshly has no units):
  unit split MACHINE -count N [-owner O]      cut what is left of a machine into N equal units
  unit create MACHINE -cpu M -mem MB [-owner O]
  units                                       list units, owners and what runs in them
  unit assign UNIT -owner O                   give a unit to an owner
  unit revoke UNIT                            take it back: what runs in it stops

environment: FYP_CP (default http://localhost:8080), FYP_ADMIN_TOKEN`

func main() {
	if len(os.Args) < 2 {
		fmt.Println(usage)
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	var err error
	switch cmd {
	case "key":
		err = keyCmd(args)
	case "machines":
		err = machinesCmd()
	case "routes":
		err = routesCmd()
	case "deploy":
		err = workloadCmd(proto.KindService, args)
	case "run":
		err = workloadCmd(proto.KindJob, args)
	case "ls":
		err = lsCmd()
	case "result":
		err = resultCmd(args)
	case "rm":
		err = rmCmd(args)
	case "unit":
		err = unitCmd(args)
	case "units":
		err = unitsCmd()
	default:
		fmt.Println(usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func call(method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, cpURL+path, body)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		var e map[string]string
		json.NewDecoder(resp.Body).Decode(&e)
		return fmt.Errorf("%s", e["error"])
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

func table() *tabwriter.Writer { return tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0) }

func keyCmd(args []string) error {
	if len(args) == 0 || args[0] != "create" {
		return fmt.Errorf("usage: fyp key create [-uses 5] [-ttl 24]")
	}
	fs := flag.NewFlagSet("key create", flag.ExitOnError)
	uses := fs.Int("uses", 5, "how many machines may enroll with it")
	ttl := fs.Int("ttl", 24, "hours until it expires")
	fs.Parse(args[1:])
	var k proto.KeyResponse
	if err := call("POST", "/v1/keys", proto.KeyRequest{Uses: *uses, TTLHours: *ttl}, &k); err != nil {
		return err
	}
	fmt.Println(k.Key)
	return nil
}

func ago(ms int64) string {
	return time.Since(time.UnixMilli(ms)).Round(time.Second).String() + " ago"
}

func machinesCmd() error {
	var ms []proto.MachineView
	if err := call("GET", "/v1/machines", nil, &ms); err != nil {
		return err
	}
	w := table()
	fmt.Fprintln(w, "ID\tNAME\tSTATUS\tCPU FREE/OFFER\tMEM FREE/OFFER\tHOST CPU BUSY\tHOST MEM AVAIL\tUNITS\tLAST SYNC")
	for _, m := range ms {
		fmt.Fprintf(w, "%s\t%s\t%s\t%d/%d m\t%d/%d MB\t%.0f%%\t%d MB\t%d\t%s\n", m.ID, m.Name, m.Status,
			m.FreeCPUMilli, m.CPUMilli, m.FreeMemMB, m.MemMB, m.Host.CPUBusyPct, m.Host.MemAvailMB, m.Units, ago(m.LastSeen))
	}
	return w.Flush()
}

func routesCmd() error {
	var rs []proto.RouteView
	if err := call("GET", "/v1/routes", nil, &rs); err != nil {
		return err
	}
	w := table()
	fmt.Fprintln(w, "ENDPOINT\tSERVED BY\tOPEN")
	for _, r := range rs {
		fmt.Fprintf(w, "%s\t%s\t%s\n", r.Endpoint, strings.Join(r.Machines, ", "), r.URL)
	}
	return w.Flush()
}

func workloadCmd(kind string, args []string) error {
	verb := map[string]string{proto.KindService: "deploy", proto.KindJob: "run"}[kind]
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return fmt.Errorf("give the workload a name first, e.g. fyp %s hello -image ...", verb)
	}
	name := args[0]
	fs := flag.NewFlagSet(verb, flag.ExitOnError)
	image := fs.String("image", "", "container image")
	port := fs.Int("port", 0, "container port to expose (services)")
	cpu := fs.Int("cpu", 500, "millicores (Meshly; in Atrium the unit sets the size)")
	mem := fs.Int("mem", 256, "MB (Meshly; in Atrium the unit sets the size)")
	replicas := fs.Int("replicas", 1, "copies on different machines (services)")
	retries := fs.Int("retries", 2, "re-runs if its machine is lost (jobs)")
	owner := fs.String("owner", "admin", "whose units it may use (Atrium)")
	fs.Parse(args[1:])
	req := proto.WorkloadRequest{Name: name, Kind: kind, Image: *image, Port: *port, Cmd: fs.Args(),
		CPUMilli: *cpu, MemMB: *mem, Replicas: *replicas, Retries: *retries, Owner: *owner}
	var v proto.WorkloadView
	if err := call("POST", "/v1/workloads", req, &v); err != nil {
		return err
	}
	if kind == proto.KindService {
		fmt.Printf("service %s created (%d cop%s)\n", name, v.Replicas, map[bool]string{true: "y", false: "ies"}[v.Replicas == 1])
		fmt.Printf("open:  %s\n", v.URL)
		if strings.Contains(v.URL, ".localhost:") {
			fmt.Printf("or:    curl -H 'x-piko-endpoint: %s' http://localhost:8000/\n", name)
		}
	} else {
		fmt.Printf("job %s queued (retries: %d). Check it with: fyp result %s\n", name, v.Retries, name)
	}
	return nil
}

func lsCmd() error {
	var ws []proto.WorkloadView
	if err := call("GET", "/v1/workloads", nil, &ws); err != nil {
		return err
	}
	w := table()
	fmt.Fprintln(w, "NAME\tKIND\tSTATE\tOWNER\tIMAGE\tINSTANCES (machine: state #attempt)")
	for _, v := range ws {
		var is []string
		for _, i := range v.Instances {
			s := fmt.Sprintf("%s: %s #%d", i.Machine, i.State, i.Attempt)
			if i.Unit != "" {
				s += " in " + i.Unit
			}
			is = append(is, s)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", v.Name, v.Kind, v.State, v.Owner, v.Image, strings.Join(is, ", "))
	}
	return w.Flush()
}

func resultCmd(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: fyp result NAME")
	}
	var v proto.WorkloadView
	if err := call("GET", "/v1/workloads/"+args[0], nil, &v); err != nil {
		return err
	}
	fmt.Printf("%s (%s): %s\n", v.Name, v.Kind, v.State)
	for _, i := range v.Instances {
		code := "-"
		if i.ExitCode != nil {
			code = fmt.Sprint(*i.ExitCode)
		}
		fmt.Printf("  attempt %d on %s: %s, exit code %s\n", i.Attempt, i.Machine, i.State, code)
		if i.Error != "" {
			fmt.Printf("    note: %s\n", i.Error)
		}
		if i.Output != "" {
			fmt.Println("    output:")
			for _, l := range strings.Split(i.Output, "\n") {
				fmt.Println("      " + l)
			}
		}
	}
	return nil
}

func rmCmd(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: fyp rm NAME")
	}
	if err := call("DELETE", "/v1/workloads/"+args[0], nil, nil); err != nil {
		return err
	}
	fmt.Println("removed", args[0])
	return nil
}

func unitCmd(args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: fyp unit split|create MACHINE ... | fyp unit assign|revoke UNIT ...")
	}
	sub, target := args[0], args[1]
	fs := flag.NewFlagSet("unit "+sub, flag.ExitOnError)
	count := fs.Int("count", 0, "split into this many equal units")
	cpu := fs.Int("cpu", 0, "millicores per unit")
	mem := fs.Int("mem", 0, "MB per unit")
	owner := fs.String("owner", "", "owner of the unit(s)")
	fs.Parse(args[2:])
	switch sub {
	case "split", "create":
		req := proto.UnitRequest{Machine: target, Owner: *owner, CPUMilli: *cpu, MemMB: *mem}
		if sub == "split" {
			if *count <= 0 {
				return fmt.Errorf("split needs -count N")
			}
			req.Count = *count
		}
		var us []proto.UnitView
		if err := call("POST", "/v1/units", req, &us); err != nil {
			return err
		}
		for _, u := range us {
			fmt.Printf("%s: %d mCPU, %d MB, owner %q\n", u.ID, u.CPUMilli, u.MemMB, u.Owner)
		}
	case "assign":
		if err := call("POST", "/v1/units/"+target+"/assign", proto.UnitAssign{Owner: *owner}, nil); err != nil {
			return err
		}
		fmt.Printf("%s now belongs to %s\n", target, *owner)
	case "revoke":
		if err := call("POST", "/v1/units/"+target+"/revoke", nil, nil); err != nil {
			return err
		}
		fmt.Printf("%s revoked: whatever ran in it is stopped\n", target)
	default:
		return fmt.Errorf("unknown unit command %q", sub)
	}
	return nil
}

func unitsCmd() error {
	var us []proto.UnitView
	if err := call("GET", "/v1/units", nil, &us); err != nil {
		return err
	}
	w := table()
	fmt.Fprintln(w, "UNIT\tMACHINE\tSIZE\tOWNER\tRUNNING")
	for _, u := range us {
		fmt.Fprintf(w, "%s\t%s\t%d mCPU, %d MB\t%s\t%s\n", u.ID, u.Machine, u.CPUMilli, u.MemMB, u.Owner, u.Workload)
	}
	return w.Flush()
}
