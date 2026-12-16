// fyp is the command-line tool for Meshly's admins: enrollment keys, laptops,
// accounts, services, jobs and their results.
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

	"github.com/devweekends/meshly-control-plane/pkg/proto"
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

  key create [-uses 5] [-ttl 24]       create an enrollment key for laptops
  machines                             list laptops, their state and free capacity
  machine rm ID|NAME                   take a laptop out of the pool for good
  routes                               list public endpoints and the laptops serving them
  user admin EMAIL [-off]              let a person see every laptop and app (or stop it)

  deploy NAME -image IMG -port P [-cpu 500] [-mem 256] [-replicas 1] [-owner admin]
                                       run a service, reachable through Piko as endpoint NAME
  run NAME -image IMG [-cpu 500] [-mem 256] [-retries 2] [-owner admin] -- CMD ARGS...
                                       run a job to completion
  ls                                   list workloads and their instances
  result NAME                          show a job's attempts, exit code and output
  rm NAME                              remove a workload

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
	case "machine":
		err = machineCmd(args)
	case "user":
		err = userCmd(args)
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
	fmt.Fprintln(w, "ID\tNAME\tSTATUS\tPROVIDER\tCPU FREE/OFFER\tMEM FREE/OFFER\tHOST CPU BUSY\tHOST MEM AVAIL\tRUNNING\tLAST SYNC")
	for _, m := range ms {
		provider := m.Provider
		if provider == "" {
			provider = "-"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d/%d m\t%d/%d MB\t%.0f%%\t%d MB\t%d\t%s\n", m.ID, m.Name, m.Status, provider,
			m.FreeCPUMilli, m.CPUMilli, m.FreeMemMB, m.MemMB, m.Host.CPUBusyPct, m.Host.MemAvailMB, m.Running, ago(m.LastSeen))
	}
	return w.Flush()
}

func machineCmd(args []string) error {
	if len(args) != 2 || args[0] != "rm" {
		return fmt.Errorf("usage: fyp machine rm ID|NAME")
	}
	var out map[string]string
	if err := call("DELETE", "/v1/machines/"+args[1], nil, &out); err != nil {
		return err
	}
	fmt.Printf("%s removed from the pool: its token no longer works and its work moves elsewhere\n", out["removed"])
	return nil
}

func userCmd(args []string) error {
	if len(args) < 2 || args[0] != "admin" {
		return fmt.Errorf("usage: fyp user admin EMAIL [-off]")
	}
	fs := flag.NewFlagSet("user admin", flag.ExitOnError)
	off := fs.Bool("off", false, "take admin rights away")
	fs.Parse(args[2:])
	admin := !*off
	if err := call("POST", "/v1/users/admin", map[string]any{"email": args[1], "admin": admin}, nil); err != nil {
		return err
	}
	if admin {
		fmt.Printf("%s is now an admin: they see every laptop and app on the web app\n", args[1])
	} else {
		fmt.Printf("%s is no longer an admin\n", args[1])
	}
	return nil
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
	cpu := fs.Int("cpu", 500, "millicores (1000 = one core)")
	mem := fs.Int("mem", 256, "MB")
	replicas := fs.Int("replicas", 1, "copies on different laptops (services)")
	retries := fs.Int("retries", 2, "re-runs if its laptop is lost (jobs)")
	owner := fs.String("owner", "admin", "who asked for it, shown in listings")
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
	for _, w := range v.Warnings {
		fmt.Printf("warning: %s\n", w)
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
			is = append(is, fmt.Sprintf("%s: %s #%d", i.Machine, i.State, i.Attempt))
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
