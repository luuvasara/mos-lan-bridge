// A stand-in server: Docker's API on a unix socket and the programs the plugin
// calls, keeping one picture of the links.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeLink struct {
	index, peer       int
	kind, master, mac string
	address           string // IPv4 with length
	up, hairpin       bool
}

type fakeNet struct {
	id, driver string
	options    map[string]string
	ipam       []IPAMConfig
	v6         bool
	labels     map[string]string
}

type fakeCon struct {
	id, name string
	running  bool
	publish  bool
	nets     map[string]*Attachment
	port     string
}

type fake struct {
	mu      sync.Mutex
	t       *testing.T
	links   map[string]*fakeLink
	nets    map[string]*fakeNet
	cons    []*fakeCon
	vms     map[string][2]string // VM name: tap, mac
	calls   []string             // every change asked of Docker or the system
	told    []string
	fail    map[string]error // by the start of a call, once
	down    bool
	gateway string
	routeOn string
	next    int
}

func (f *fake) link(name string, l fakeLink) *fakeLink {
	f.next++
	l.index, l.up = f.next, true
	f.links[name] = &l
	return &l
}

func (f *fake) change(call string) error {
	f.calls = append(f.calls, call)
	for k, err := range f.fail {
		if strings.HasPrefix(call, k) {
			delete(f.fail, k) // once: taking back uses the same calls
			return err
		}
	}
	return nil
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

const netJSON = `{"interfaces":[{"name":"br0","type":"bridge","status":"enabled","interfaces":["eth0"]}]}`

// newFake is a MOS server with br0 on eth0 and MOS's ipvlan network br0.
func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{t: t, links: map[string]*fakeLink{}, nets: map[string]*fakeNet{}, vms: map[string][2]string{}, fail: map[string]error{}, gateway: "192.168.1.1", routeOn: "br0", next: 1}
	f.link("eth0", fakeLink{master: "br0", mac: "aa:00:00:00:00:01"})
	f.link("br0", fakeLink{kind: "bridge", mac: "aa:00:00:00:00:01", address: "192.168.1.10/24"})
	f.nets["br0"] = &fakeNet{id: "n-old", driver: "ipvlan", options: map[string]string{"parent": "br0"}, ipam: []IPAMConfig{{Subnet: "192.168.1.0/24", Gateway: "192.168.1.1"}}}

	dir := t.TempDir()
	short, err := os.MkdirTemp("", "lb") // a socket path has to be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	configDir, runDir, pluginsDir = dir+"/plugins/lan-bridge", dir+"/run", dir+"/plugins"
	networkPath, dockerPath, daemonPath = dir+"/network.json", dir+"/docker.json", dir+"/daemon.json"
	dockerSock, sysNet = short+"/s", dir+"/sys"
	coreCheck, mosStart, notifier = dir+"/mos-bridge-check", dir+"/mos-start", "notify"
	write(t, networkPath, netJSON)
	write(t, dockerPath, `{"enabled":true,"docker_net":{"mode":"ipvlan","config":[]}}`)
	write(t, sysNet+"/br0/addr_assign_type", "3\n")

	l, err := net.Listen("unix", dockerSock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: f.handler()}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })

	old, worker, ensure, wait, clock, ours := command, startWorker, ensureDaemon, patience, now, isOurs
	command = f.run
	startWorker = func(f *os.File) error { f.Close(); return work() }
	ensureDaemon = func() error { return nil }
	t.Cleanup(func() {
		command, startWorker, ensureDaemon, patience, now, isOurs = old, worker, ensure, wait, clock, ours
		retryAt, retryWait = time.Time{}, 0
	})
	return f
}

// add puts a container on a network. ip "" leaves the address to Docker.
func (f *fake) add(name, network, ip string, running bool) *fakeCon {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := &fakeCon{id: "id-" + name + "-000000000000", name: name, running: running, nets: map[string]*Attachment{}}
	f.cons = append(f.cons, c)
	a := &Attachment{Aliases: []string{name + "-alias"}}
	if ip != "" {
		a.IPAM = &EndpointIPAM{IPv4: ip}
	}
	f.attach(c, network, a)
	return c
}

func (f *fake) attach(c *fakeCon, network string, a *Attachment) {
	c.nets[network] = a
	if !c.running {
		return
	}
	n := f.nets[network]
	a.IP = "192.168.1." + strconv.Itoa(100+len(f.cons))
	if a.IPAM != nil && a.IPAM.IPv4 != "" {
		a.IP = a.IPAM.IPv4
	}
	if n.driver == "ipvlan" {
		a.Mac = f.links[n.options["parent"]].mac
		return
	}
	if a.Mac == "" {
		a.Mac = fmt.Sprintf("02:00:00:00:00:%02x", f.next)
	}
	if n.driver == "bridge" {
		c.port = "veth" + c.name
		master := "br0"
		f.link(c.port, fakeLink{kind: "veth", master: master, mac: fmt.Sprintf("06:00:00:00:00:%02x", f.next)})
	}
}

func (f *fake) detach(c *fakeCon, network string) {
	delete(c.nets, network)
	delete(f.links, c.port)
	c.port = ""
}

func (f *fake) con(id string) *fakeCon {
	for _, c := range f.cons {
		if c.id == id || c.name == id {
			return c
		}
	}
	return nil
}

func (f *fake) handler() http.Handler {
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, code int, v any) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	no := func(w http.ResponseWriter, code int, msg string) { reply(w, code, map[string]string{"message": msg}) }
	lockd := func(h func(w http.ResponseWriter, r *http.Request)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.down {
				no(w, 500, "Docker is stopped")
				return
			}
			h(w, r)
		}
	}
	mux.HandleFunc("GET /networks/{name}", lockd(func(w http.ResponseWriter, r *http.Request) {
		n := f.nets[r.PathValue("name")]
		if n == nil {
			no(w, 404, "network not found")
			return
		}
		out := Network{ID: n.id, Name: r.PathValue("name"), Driver: n.driver, Options: n.options, EnableIPv6: n.v6, Labels: n.labels}
		out.IPAM.Config = n.ipam
		reply(w, 200, out)
	}))
	mux.HandleFunc("GET /containers/json", lockd(func(w http.ResponseWriter, r *http.Request) {
		var filter map[string][]string
		if err := json.Unmarshal([]byte(r.URL.Query().Get("filters")), &filter); err != nil || r.URL.Query().Get("all") != "true" {
			no(w, 400, "bad filter")
			return
		}
		out := []map[string]string{}
		for _, c := range f.cons {
			if c.nets[filter["network"][0]] != nil {
				out = append(out, map[string]string{"Id": c.id})
			}
		}
		reply(w, 200, out)
	}))
	mux.HandleFunc("GET /containers/{id}/json", lockd(func(w http.ResponseWriter, r *http.Request) {
		c := f.con(r.PathValue("id"))
		if c == nil {
			no(w, 404, "no such container")
			return
		}
		var out Container
		out.ID, out.Name = c.id, "/"+c.name
		out.State.Running, out.State.Status = c.running, map[bool]string{true: "running", false: "exited"}[c.running]
		if c.running {
			out.State.Pid = 1000 + slices.Index(f.cons, c)
		}
		if c.publish {
			out.HostConfig.PortBindings = map[string]json.RawMessage{"80/tcp": []byte(`[]`)}
		}
		out.NetworkSettings.Networks = c.nets
		reply(w, 200, out)
	}))
	mux.HandleFunc("POST /networks/create", lockd(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Name, Driver string
			Options      map[string]string
			Labels       map[string]string
			EnableIPv6   bool
			IPAM         struct{ Config []IPAMConfig }
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			no(w, 400, err.Error())
			return
		}
		if err := f.change("create " + in.Driver + " " + in.Name); err != nil {
			no(w, 500, err.Error())
			return
		}
		for name, n := range f.nets {
			if name == in.Name || n.ipam[0].Subnet == in.IPAM.Config[0].Subnet {
				no(w, 403, "Pool overlaps with other one on this address space")
				return
			}
		}
		f.next++
		f.nets[in.Name] = &fakeNet{id: "n" + strconv.Itoa(f.next), driver: in.Driver, options: in.Options, ipam: in.IPAM.Config, v6: in.EnableIPv6, labels: in.Labels}
		reply(w, 201, map[string]string{"Id": f.nets[in.Name].id})
	}))
	mux.HandleFunc("DELETE /networks/{name}", lockd(func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if err := f.change("rm " + name); err != nil {
			no(w, 500, err.Error())
			return
		}
		for _, c := range f.cons {
			if c.running && c.nets[name] != nil {
				no(w, 403, "network has active endpoints")
				return
			}
		}
		delete(f.nets, name)
		w.WriteHeader(204)
	}))
	mux.HandleFunc("POST /networks/{name}/{what}", lockd(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Container      string
			EndpointConfig struct {
				IPAMConfig *EndpointIPAM
				Aliases    []string
				Links      []string
				MacAddress string
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			no(w, 400, err.Error())
			return
		}
		name, what, c := r.PathValue("name"), r.PathValue("what"), f.con(in.Container)
		if c == nil || f.nets[name] == nil {
			no(w, 404, "not found")
			return
		}
		if err := f.change(what + " " + name + " " + c.name); err != nil {
			no(w, 500, err.Error())
			return
		}
		if what == "disconnect" {
			f.detach(c, name)
		} else {
			e := in.EndpointConfig
			f.attach(c, name, &Attachment{IPAM: e.IPAMConfig, Aliases: e.Aliases, Links: e.Links, Mac: e.MacAddress})
		}
		w.WriteHeader(200)
	}))
	return mux
}

func (f *fake) linkJSON(names []string) string {
	out := []map[string]any{}
	for _, name := range names {
		l := f.links[name]
		m := map[string]any{"ifindex": l.index, "ifname": name, "address": l.mac, "master": l.master}
		if l.peer != 0 {
			m["link_index"] = l.peer
		}
		info := map[string]any{"info_kind": l.kind}
		if l.hairpin {
			info["info_slave_data"] = map[string]any{"hairpin": true}
		}
		m["linkinfo"] = info
		if l.address != "" {
			ip, length, _ := strings.Cut(l.address, "/")
			n, _ := strconv.Atoi(length)
			m["addr_info"] = []map[string]any{{"family": "inet", "local": ip, "prefixlen": n, "scope": "global"}}
		}
		out = append(out, m)
	}
	b, _ := json.Marshal(out)
	return string(b)
}

func (f *fake) run(name string, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	line := name + " " + strings.Join(args, " ")
	names := []string{}
	for n := range f.links {
		names = append(names, n)
	}
	slices.Sort(names)
	switch {
	case line == "ip -j -d addr show":
		return f.linkJSON(names), nil
	case line == "ip -j -4 route show default":
		return `[{"dst":"default","gateway":"` + f.gateway + `","dev":"` + f.routeOn + `"}]`, nil
	case strings.HasPrefix(line, "ip -j -4 neigh"):
		return `[{"dst":"192.168.1.77","lladdr":"52:54:00:00:00:07"}]`, nil
	case name == "nsenter":
		pid, _ := strconv.Atoi(args[1])
		c := f.cons[pid-1000]
		a := c.nets["br0"]
		if c.port == "" || a == nil {
			return "[]", nil
		}
		return fmt.Sprintf(`[{"ifindex":2,"ifname":"eth0","link_index":%d,"address":%q}]`, f.links[c.port].index, a.Mac), nil
	case name == "virsh":
		if args[2] == "list" {
			var vms []string
			for vm := range f.vms {
				vms = append(vms, vm)
			}
			slices.Sort(vms)
			return strings.Join(vms, "\n") + "\n\n", nil
		}
		v := f.vms[args[3]]
		return " Interface   Type     Source   Model    MAC\n-----\n " + v[0] + "   bridge   br0   virtio   " + v[1] + "\n", nil
	case name == "ping", name == "logger":
		return "", nil
	case name == "notify":
		f.told = append(f.told, args[3])
		return "", nil
	case strings.HasPrefix(line, "ip link set dev "):
		if err := f.change(line); err != nil {
			return "", err
		}
		l := f.links[args[3]]
		if l == nil {
			return "", errors.New("Cannot find device")
		}
		switch args[4] {
		case "master":
			l.master = args[5]
		case "address":
			l.mac = args[5]
		case "up":
			l.up = true
		case "type":
			l.hairpin = true
		}
		return "", nil
	}
	f.t.Errorf("unexpected command: %s", line)
	return "", errors.New("unexpected")
}

// rebuild is what MOS does when its network is restarted: br0 is deleted and
// made again with its card only.
func (f *fake) rebuild() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, l := range f.links {
		if l.master == "br0" {
			l.master, l.hairpin = "", false
		}
	}
	delete(f.links, "br0")
	f.link("br0", fakeLink{kind: "bridge", mac: "aa:00:00:00:00:01", address: "192.168.1.10/24"})
	f.links["eth0"].master = "br0"
}

// later moves the guard's clock on.
func later(d time.Duration) { now = func() time.Time { return time.Now().Add(d) } }
