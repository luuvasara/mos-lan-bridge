package main

import (
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

func turnOn(t *testing.T, rng string) {
	t.Helper()
	p, err := plan(opOn, rng)
	if err != nil || len(p.Refusals) > 0 {
		t.Fatal(err, p.Refusals)
	}
	if err := begin(opOn, p.Token, rng); err != nil {
		t.Fatal(err)
	}
}

func (f *fake) on(t *testing.T, con, network string) *Attachment {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	a := f.con(con).nets[network]
	if a == nil {
		t.Fatalf("%s is not on %s", con, network)
	}
	return a
}

func TestPlanChangesNothing(t *testing.T) {
	f := newFake(t)
	f.add("web", "br0", "192.168.1.50", true)
	p, err := plan(opOn, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Refusals) != 0 || p.Driver != "ipvlan" || p.Subnet != "192.168.1.0/24" || p.Example != "192.168.1.192/27" {
		t.Fatalf("%+v", p)
	}
	if len(p.Containers) != 1 || p.Containers[0] != (PlanContainer{"web", "192.168.1.50", true, "running"}) {
		t.Fatalf("%+v", p.Containers)
	}
	if len(f.calls) != 0 {
		t.Fatal(f.calls)
	}
}

func TestMoveAndBack(t *testing.T) {
	f := newFake(t)
	f.add("web", "br0", "192.168.1.50", true)
	f.add("sleeper", "br0", "", false)
	turnOn(t, "192.168.1.192/27")
	n := f.nets["br0"]
	if n.driver != "bridge" || n.options["com.docker.network.bridge.name"] != "br0" || n.options["com.docker.network.bridge.inhibit_ipv4"] != "true" ||
		n.options["com.docker.network.bridge.gateway_mode_ipv4"] != "nat-unprotected" || n.ipam[0].IPRange != "192.168.1.192/27" || n.ipam[0].Aux["server"] != "192.168.1.10" || n.v6 {
		t.Fatalf("%+v", n)
	}
	a := f.on(t, "web", "br0")
	if a.IPAM.IPv4 != "192.168.1.50" || !slices.Equal(a.Aliases, []string{"web-alias"}) || a.Mac == f.links["br0"].mac {
		t.Fatalf("%+v", a)
	}
	f.on(t, "sleeper", "br0")
	s, _ := readSettings()
	if !s.On || s.Origin == nil || s.Origin.Driver != "ipvlan" || s.Range != "192.168.1.192/27" {
		t.Fatalf("%+v", s)
	}
	j, _ := readJournal()
	if j.Phase != "done" || j.From.Driver != "ipvlan" || len(j.Endpoints) != 2 {
		t.Fatalf("%+v", j)
	}

	p, err := plan(opBack, "")
	if err != nil || len(p.Refusals) != 0 {
		t.Fatal(err, p.Refusals)
	}
	if err := begin(opBack, p.Token, ""); err != nil {
		t.Fatal(err)
	}
	n = f.nets["br0"]
	if n.driver != "ipvlan" || n.options["parent"] != "br0" || n.ipam[0].IPRange != "192.168.1.192/27" && n.ipam[0].IPRange != "" {
		t.Fatalf("%+v", n)
	}
	if a := f.on(t, "web", "br0"); a.IPAM.IPv4 != "192.168.1.50" {
		t.Fatalf("%+v", a)
	}
	f.on(t, "sleeper", "br0")
	if s, _ := readSettings(); s.On {
		t.Fatal("still on")
	}
}

// The way back is on disk before the first change, and a failure at any step
// ends on the network of before with every container on it.
func TestFailureTakesBack(t *testing.T) {
	for _, step := range []string{"disconnect br0 web", "rm br0", "create bridge br0", "connect br0 web", "connect br0 db"} {
		t.Run(step, func(t *testing.T) {
			f := newFake(t)
			f.add("web", "br0", "192.168.1.50", true)
			f.add("db", "br0", "", true)
			first := ""
			f.fail[step] = errors.New("no, says the test")
			old := startWorker
			startWorker = func(w *os.File) error {
				b, err := os.ReadFile(journalPath())
				if err != nil || len(f.calls) != 0 {
					t.Fatal("the way back was not written first", err, f.calls)
				}
				first = string(b)
				return old(w)
			}
			p, err := plan(opOn, "")
			if err != nil {
				t.Fatal(err)
			}
			err = begin(opOn, p.Token, "")
			if !slices.Contains(f.calls, step) {
				t.Fatal("control: the step was not reached", f.calls)
			}
			if !strings.Contains(first, `"ipvlan"`) || !strings.Contains(first, `"web"`) {
				t.Fatal("journal", first)
			}
			j, _ := readJournal()
			if j.Phase != "returned" && j.Phase != "failed" {
				t.Fatalf("%v %+v", err, j)
			}
			if err == nil || !strings.Contains(err.Error(), "says the test") {
				t.Fatal("reason missing:", err)
			}
			if s, _ := readSettings(); s.On {
				t.Fatal("on after a failure")
			}
			if j.Phase == "returned" {
				if f.nets["br0"].driver != "ipvlan" {
					t.Fatal("driver", f.nets["br0"].driver)
				}
				f.on(t, "web", "br0")
				f.on(t, "db", "br0")
			}
			if len(f.told) == 0 {
				t.Fatal("nobody was told")
			}
		})
	}
}

func TestCutOffIsTakenBack(t *testing.T) {
	f := newFake(t)
	f.add("web", "br0", "192.168.1.50", true)
	p, _ := plan(opOn, "")
	j, err := prepare(opOn, p.Token, "")
	if err != nil {
		t.Fatal(err)
	}
	// Power cut after the container was taken off and the network removed.
	f.detach(f.con("web"), "br0")
	delete(f.nets, "br0")
	recoverCutOff()
	if f.nets["br0"].driver != "ipvlan" {
		t.Fatal(f.nets["br0"])
	}
	f.on(t, "web", "br0")
	j, _ = readJournal()
	if j.Phase != "returned" {
		t.Fatal(j.Phase)
	}
}

func TestStaleTokenDoesNothing(t *testing.T) {
	f := newFake(t)
	f.add("web", "br0", "", true)
	p, _ := plan(opOn, "")
	f.add("new", "br0", "", true)
	if err := begin(opOn, p.Token, ""); err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatal(err)
	}
	if len(f.calls) != 0 {
		t.Fatal(f.calls)
	}
}

func TestRefusals(t *testing.T) {
	cases := []struct {
		name, want string
		set        func(t *testing.T, f *fake)
	}{
		{"shim plugin", "Two ways out", func(t *testing.T, f *fake) { write(t, pluginsDir+"/docker-shim/x", "") }},
		{"shim interface", "shim-br0", func(t *testing.T, f *fake) { f.link("shim-br0", fakeLink{kind: "ipvlan"}) }},
		{"no bridge", "Network Interfaces", func(t *testing.T, f *fake) {
			write(t, networkPath, `{"interfaces":[{"name":"eth0","type":"ethernet"}]}`)
		}},
		{"VLAN", "VLAN", func(t *testing.T, f *fake) { f.links["eth0"].kind = "vlan" }},
		{"bond", "bond", func(t *testing.T, f *fake) { f.links["eth0"].kind = "bond" }},
		{"two cards in br0", "more than one card", func(t *testing.T, f *fake) {
			write(t, networkPath, strings.Replace(netJSON, `["eth0"]`, `["eth0","eth1"]`, 1))
			f.link("eth1", fakeLink{master: "br0"})
		}},
		{"second card in use", "second network card (eth1)", func(t *testing.T, f *fake) {
			write(t, sysNet+"/eth1/device/x", "")
			f.link("eth1", fakeLink{address: "10.0.0.2/24"})
		}},
		{"published port", "publish ports: web", func(t *testing.T, f *fake) { f.con("web").publish = true }},
		{"IPv6 subnet", "IPv6 subnet", func(t *testing.T, f *fake) { f.nets["br0"].v6 = true }},
		{"nftables", "nftables", func(t *testing.T, f *fake) { write(t, daemonPath, `{"firewall-backend":"nftables"}`) }},
		{"not MOS's kind", "set up by hand", func(t *testing.T, f *fake) { f.nets["br0"].driver = "overlay" }},
		{"core file", "already does this", func(t *testing.T, f *fake) { write(t, coreCheck, "") }},
		{"core setting", "already does this", func(t *testing.T, f *fake) { write(t, mosStart, "jq .docker_net.move_to_br0") }},
		{"Docker off", "Switch Docker on", func(t *testing.T, f *fake) { f.down = true }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			f.add("web", "br0", "192.168.1.50", true)
			p, _ := plan(opOn, "")
			if len(p.Refusals) != 0 {
				t.Fatal("control:", p.Refusals)
			}
			c.set(t, f)
			p, err := plan(opOn, "")
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(p.Refusals, " "); !strings.Contains(got, c.want) {
				t.Fatal(got)
			}
			if err := begin(opOn, p.Token, ""); err == nil {
				t.Fatal("begun all the same")
			}
			if len(f.calls) != 0 {
				t.Fatal(f.calls)
			}
		})
	}
}

func TestRange(t *testing.T) {
	for r, ok := range map[string]bool{"": true, "192.168.1.192/27": true, "192.168.1.200/27": true, "192.168.2.0/27": false, "192.168.0.0/16": false, "x": false, "fd00::/64": false} {
		if _, err := checkRange(r, "192.168.1.0/24"); (err == nil) != ok {
			t.Error(r, err)
		}
	}
	if got := exampleRange("10.1.0.0/16"); got != "10.1.255.192/27" {
		t.Error(got)
	}
}

func TestGuardPutsPortsBack(t *testing.T) {
	f := newFake(t)
	f.add("web", "br0", "192.168.1.50", true)
	turnOn(t, "")
	f.link("vnet0", fakeLink{kind: "tun", master: "br0", mac: "fe:54:00:00:00:07"})
	f.vms["debian"] = [2]string{"vnet0", "52:54:00:00:00:07"}
	f.link("vethlxc", fakeLink{kind: "veth", master: "br0", hairpin: true})
	f.link("vethstray", fakeLink{kind: "veth"}) // never on br0: not ours
	f.link("tap-away", fakeLink{kind: "tun"})
	if err := pass("test"); err != nil {
		t.Fatal(err)
	}
	if n := len(f.told); n != 1 {
		t.Fatal("told", f.told)
	}
	f.rebuild()
	f.calls = nil
	if err := pass("test"); err != nil {
		t.Fatal(err)
	}
	for _, port := range []string{"vethweb", "vnet0", "vethlxc"} {
		if f.links[port].master != "br0" {
			t.Error(port, "is off br0")
		}
	}
	for _, port := range []string{"vethstray", "tap-away"} {
		if f.links[port].master != "" {
			t.Error(port, "was touched")
		}
	}
	state, _ := readState()
	if state.Repairs != 1 || len(state.Last.What) != 3 || !strings.Contains(state.Last.Cause, "restarts the network") {
		t.Fatalf("%+v", state.Last)
	}
	if !strings.Contains(strings.Join(f.told, " "), "VM debian (vnet0)") || !f.links["vethlxc"].hairpin {
		t.Fatal(f.told)
	}
	f.calls = nil
	if err := pass("test"); err != nil || len(f.calls) != 0 {
		t.Fatal("a second look changed something:", err, f.calls)
	}
}

func TestGuardPinsFirst(t *testing.T) {
	f := newFake(t)
	f.add("web", "br0", "", true)
	turnOn(t, "")
	write(t, sysNet+"/br0/addr_assign_type", "1\n")
	f.rebuild()
	f.calls = nil
	if err := pass("test"); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) < 2 || f.calls[0] != "ip link set dev br0 address aa:00:00:00:00:01" {
		t.Fatal(f.calls)
	}
}

func TestCutOffNetworkFileKeepsLastReading(t *testing.T) {
	for name, text := range map[string]string{"cut": netJSON[:30], "empty": "", "gone": "-"} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.add("web", "br0", "", true)
			turnOn(t, "")
			if err := pass("test"); err != nil {
				t.Fatal(err)
			}
			if text == "-" {
				os.Remove(networkPath)
			} else {
				write(t, networkPath, text)
			}
			f.rebuild()
			if err := pass("test"); err != nil {
				t.Fatal(err)
			}
			if f.links["vethweb"].master != "br0" {
				t.Fatal("not put back")
			}
		})
	}
}

func TestGuardMakesNetworkAgain(t *testing.T) {
	f := newFake(t)
	f.add("web", "br0", "192.168.1.50", true)
	turnOn(t, "192.168.1.192/27")
	if err := pass("test"); err != nil {
		t.Fatal(err)
	}
	// Something removes the network and makes one on the card.
	f.detach(f.con("web"), "br0")
	delete(f.nets, "br0")
	f.nets["eth0"] = &fakeNet{driver: "ipvlan", options: map[string]string{"parent": "eth0"}, ipam: []IPAMConfig{{Subnet: "192.168.1.0/24"}}}
	if err := pass("test"); err != nil {
		t.Fatal(err)
	}
	if f.nets["br0"] != nil {
		t.Fatal("made again at once; a save of Docker's settings takes a moment")
	}
	later(time.Minute)
	if err := pass("test"); err != nil {
		t.Fatal(err)
	}
	if f.nets["br0"] == nil || f.nets["br0"].ipam[0].IPRange != "192.168.1.192/27" || f.nets["eth0"] != nil {
		t.Fatal(f.nets)
	}
	if a := f.on(t, "web", "br0"); a.IPAM.IPv4 != "192.168.1.50" {
		t.Fatal(a)
	}
}

func TestGuardOffDoesNothing(t *testing.T) {
	f := newFake(t)
	f.link("vethx", fakeLink{kind: "veth", master: "br0"})
	if err := pass("test"); err != nil {
		t.Fatal(err)
	}
	later(time.Hour)
	if err := pass("test"); err != nil || len(f.calls) != 0 {
		t.Fatal(err, f.calls)
	}
}

func TestUninstall(t *testing.T) {
	f := newFake(t)
	f.add("web", "br0", "192.168.1.50", true)
	turnOn(t, "")
	if err := uninstall(); err != nil {
		t.Fatal(err)
	}
	if f.nets["br0"].driver != "ipvlan" {
		t.Fatal(f.nets["br0"].driver)
	}
	f.on(t, "web", "br0")
}

func TestUninstallSaysWhatIsLeft(t *testing.T) {
	f := newFake(t)
	f.add("web", "br0", "192.168.1.50", true)
	turnOn(t, "")
	f.down = true
	err := uninstall()
	if err == nil || !strings.Contains(err.Error(), "docker network rm br0") || !strings.Contains(f.told[len(f.told)-1], "docker network connect") {
		t.Fatal(err, f.told)
	}
}

func TestStatus(t *testing.T) {
	f := newFake(t)
	f.add("web", "br0", "192.168.1.50", true)
	f.add("sleeper", "br0", "", false)
	s := status()
	if s.Network.OnBr0 || s.Members[1].State != "cut" || s.Members[0].State != "stopped" || s.Server != "192.168.1.10" {
		t.Fatalf("%+v", s.Members)
	}
	turnOn(t, "")
	f.link("vnet0", fakeLink{kind: "tun", master: "br0"})
	f.vms["debian"] = [2]string{"vnet0", "52:54:00:00:00:07"}
	s = status()
	if !s.On || !s.Network.OnBr0 || len(s.Errors) != 0 || s.Members[1].State != "answers" || s.Members[1].Port != "vethweb" || s.Members[2] != (Member{Kind: "vm", Name: "debian", Address: "192.168.1.77", Port: "vnet0", State: "answers"}) {
		t.Fatalf("%+v %v", s.Members, s.Errors)
	}
}

// Docker would not carry a container over to the card's network, and would make
// a br0 of its own for a bridge network: without br0 nothing is changed.
func TestNoWayBackWithoutBr0(t *testing.T) {
	f := newFake(t)
	f.add("web", "br0", "192.168.1.50", true)
	turnOn(t, "")
	// The bridge was switched off in MOS's settings: the server is on eth0.
	write(t, networkPath, `{"interfaces":[{"name":"eth0","type":"ethernet"}]}`)
	f.links["eth0"].master, f.links["eth0"].address, f.routeOn = "", "192.168.1.10/24", "eth0"
	delete(f.links, "br0")
	p, err := plan(opBack, "")
	if err != nil || len(p.Refusals) != 1 || !strings.Contains(p.Refusals[0], "No way back") {
		t.Fatal(err, p.Refusals)
	}
	if err := begin(opBack, p.Token, ""); err == nil {
		t.Fatal("went back")
	}
	f.on(t, "web", "br0")
	if err := br0Stands(); err == nil {
		t.Fatal("a bridge network would be made without br0")
	}
	if err := uninstall(); err == nil || !strings.Contains(err.Error(), "docker network rm br0") {
		t.Fatal(err)
	}
}

// A guard that does not end when asked is ended; a process that is not this
// program is left alone, whatever number the file holds.
func TestStopDaemon(t *testing.T) {
	newFake(t)
	old := stopWait
	stopWait = 300 * time.Millisecond
	t.Cleanup(func() { stopWait = old })
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := runDir + "/guard.lock"
	stubborn := exec.Command("sh", "-c", `exec 9>>"$1"; flock 9; trap "" TERM; echo $$ >"$1"; exec sleep 60`, "sh", file)
	if err := stubborn.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { _ = stubborn.Wait(); close(ended) }()
	t.Cleanup(func() { _ = stubborn.Process.Kill(); <-ended })
	for i := 0; !running() || guardFile() == ""; i++ {
		if i > 200 {
			t.Fatal("the stand-in did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := stopDaemon(); err == nil || !running() {
		t.Fatal("ended a process that is not this program:", err)
	}
	isOurs = func(int) bool { return true }
	if err := stopDaemon(); err != nil || running() {
		t.Fatal(err)
	}
}

func guardFile() string {
	b, err := os.ReadFile(runDir + "/guard.lock")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// The real hand-over: the lock stays held from the question to the worker.
func TestCutOffIsShownAndTakenBackByTheNextChange(t *testing.T) {
	f := newFake(t)
	f.add("web", "br0", "192.168.1.50", true)
	p, _ := plan(opOn, "")
	if _, err := prepare(opOn, p.Token, ""); err != nil {
		t.Fatal(err)
	}
	if s := status(); !s.Cut || s.Busy {
		t.Fatal(s.Cut, s.Busy)
	}
	if err := begin(opOn, p.Token, ""); err == nil || !strings.Contains(err.Error(), "cut off") {
		t.Fatal(err)
	}
	if j, _ := readJournal(); j.Phase != "returned" {
		t.Fatal(j.Phase)
	}
}

func TestStatusWritesNothing(t *testing.T) {
	newFake(t)
	status()
	if _, err := plan(opOn, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(configDir); err == nil {
		t.Fatal("written:", configDir)
	}
}

// A look while the network is being removed sees only part of its containers.
func TestGuardRemembersContainersTakenOffJustBefore(t *testing.T) {
	f := newFake(t)
	f.add("web", "br0", "192.168.1.50", true)
	f.add("late", "br0", "", true)
	turnOn(t, "")
	look := func() {
		t.Helper()
		if err := pass("test"); err != nil {
			t.Fatal(err)
		}
	}
	look()
	f.detach(f.con("late"), "br0")
	look()
	f.detach(f.con("web"), "br0")
	delete(f.nets, "br0")
	look()
	later(time.Minute)
	look()
	f.on(t, "web", "br0")
	f.on(t, "late", "br0")

	// One that stays off is forgotten.
	look()
	f.detach(f.con("late"), "br0")
	look()
	later(2 * time.Minute)
	look()
	f.detach(f.con("web"), "br0")
	delete(f.nets, "br0")
	look()
	later(5 * time.Minute)
	look()
	f.on(t, "web", "br0")
	if f.con("late").nets["br0"] != nil {
		t.Fatal("a container taken off long ago came back")
	}
}

// The guard goes by the settings: a change cut off after they were written must
// take them back with the network.
func TestCutOffTakesTheSettingsBack(t *testing.T) {
	for _, op := range []string{opOn, opBack} {
		t.Run(op, func(t *testing.T) {
			f := newFake(t)
			f.add("web", "br0", "192.168.1.50", true)
			if op == opBack {
				turnOn(t, "")
			}
			before, err := readSettings()
			if err != nil {
				t.Fatal(err)
			}
			p, err := plan(op, "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := prepare(op, p.Token, ""); err != nil {
				t.Fatal(err)
			}
			// Cut off after the settings of after were written.
			if err := writeJSON(settingsPath(), Settings{On: op == opOn}); err != nil {
				t.Fatal(err)
			}
			recoverCutOff()
			after, err := readSettings()
			if err != nil || after.On != before.On || (after.Origin == nil) != (before.Origin == nil) {
				t.Fatalf("%v %+v, before %+v", err, after, before)
			}
		})
	}
}

// removedNetwork is a server that is on, after something removed Docker's network.
func removedNetwork(t *testing.T) *fake {
	t.Helper()
	f := newFake(t)
	f.add("web", "br0", "192.168.1.50", true)
	f.add("db", "br0", "", true)
	turnOn(t, "")
	if err := pass("test"); err != nil {
		t.Fatal(err)
	}
	f.detach(f.con("web"), "br0")
	f.detach(f.con("db"), "br0")
	delete(f.nets, "br0")
	if err := pass("test"); err != nil {
		t.Fatal(err)
	}
	later(time.Minute)
	return f
}

// A container that did not get the network made again is tried until it has it.
func TestGuardTriesAContainerAgain(t *testing.T) {
	f := removedNetwork(t)
	fails := func() {
		t.Helper()
		f.fail["connect br0 web"] = errors.New("not now")
		if err := pass("test"); err == nil || !strings.Contains(err.Error(), "not now") {
			t.Fatal("not tried:", err)
		}
	}
	fails()
	f.on(t, "db", "br0")
	later(2 * time.Minute)
	fails()
	later(time.Hour)
	fails()
	if s := status(); !slices.ContainsFunc(s.Members, func(m Member) bool { return m.Name == "web" && m.State == "off" }) {
		t.Fatalf("not shown: %+v", s.Members)
	}
	later(2 * time.Hour)
	if err := pass("test"); err != nil {
		t.Fatal(err)
	}
	if a := f.on(t, "web", "br0"); a.IPAM.IPv4 != "192.168.1.50" {
		t.Fatalf("%+v", a)
	}
	// Once it has it, taking it off is the user's choice again.
	if err := pass("test"); err != nil {
		t.Fatal(err)
	}
	f.detach(f.con("web"), "br0")
	f.calls = nil
	if err := pass("test"); err != nil || len(f.calls) != 0 {
		t.Fatal(err, f.calls)
	}
}

func TestWayBackTakesTheContainerThatWaits(t *testing.T) {
	f := removedNetwork(t)
	f.fail["connect br0 web"] = errors.New("not now")
	if err := pass("test"); err == nil {
		t.Fatal("control: it did not fail")
	}
	p, err := plan(opBack, "")
	if err != nil || len(p.Refusals) != 0 || len(p.Containers) != 2 {
		t.Fatal(err, p.Refusals, p.Containers)
	}
	if err := begin(opBack, p.Token, ""); err != nil {
		t.Fatal(err)
	}
	if f.nets["br0"].driver != "ipvlan" {
		t.Fatal(f.nets["br0"].driver)
	}
	f.on(t, "web", "br0")
}

// Each container has its own 30 seconds, also when another went earlier.
func TestGuardTimesEachContainer(t *testing.T) {
	f := newFake(t)
	f.add("web", "br0", "192.168.1.50", true)
	f.add("late", "br0", "", true)
	turnOn(t, "")
	look := func() {
		t.Helper()
		if err := pass("test"); err != nil {
			t.Fatal(err)
		}
	}
	look()
	f.detach(f.con("late"), "br0")
	look()
	later(25 * time.Second)
	f.detach(f.con("web"), "br0")
	look()
	later(31 * time.Second)
	look()
	delete(f.nets, "br0")
	look()
	later(2 * time.Minute)
	look()
	f.on(t, "web", "br0")
	if f.con("late").nets["br0"] != nil {
		t.Fatal("control: the one that left first is still remembered")
	}
}

// A port that is on br0 but not up, or without its hairpin, is not done.
func TestGuardFinishesAPort(t *testing.T) {
	for _, step := range []string{"up", "type"} {
		t.Run(step, func(t *testing.T) {
			f := newFake(t)
			f.add("web", "br0", "", true)
			turnOn(t, "")
			f.link("vethlxc", fakeLink{kind: "veth", master: "br0", hairpin: true})
			if err := pass("test"); err != nil {
				t.Fatal(err)
			}
			f.rebuild()
			call := "ip link set dev vethlxc " + step
			for range 2 {
				f.calls = nil
				f.fail[call] = errors.New("not now")
				if err := pass("test"); err == nil || !strings.Contains(err.Error(), "not now") {
					t.Fatal("not tried:", err, f.calls)
				}
			}
			state, _ := readState()
			if state.Repairs != 1 {
				t.Fatal("a retry that failed counts as a repair:", state.Repairs)
			}
			f.calls = nil
			if err := pass("test"); err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, call) }) || !f.links["vethlxc"].hairpin {
				t.Fatal(f.calls, f.links["vethlxc"].hairpin)
			}
			f.calls = nil
			if err := pass("test"); err != nil || len(f.calls) != 0 {
				t.Fatal("a healthy port was touched:", err, f.calls)
			}
		})
	}
}

func TestCheckNowTakesBackAgain(t *testing.T) {
	f := newFake(t)
	f.add("web", "br0", "192.168.1.50", true)
	f.fail["create bridge br0"] = errors.New("no")
	f.fail["create ipvlan br0"] = errors.New("nor this")
	p, _ := plan(opOn, "")
	if err := begin(opOn, p.Token, ""); err == nil {
		t.Fatal("control: the move did not fail")
	}
	if j, _ := readJournal(); j.Phase != "failed" || f.nets["br0"] != nil {
		t.Fatal("control:", j.Phase, f.nets["br0"])
	}
	if err := run([]string{"check"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	j, _ := readJournal()
	if j.Phase != "returned" || f.nets["br0"] == nil || f.nets["br0"].driver != "ipvlan" {
		t.Fatal(j.Phase, f.nets["br0"])
	}
	f.on(t, "web", "br0")
}

// Reserved addresses belong to other devices: both changes keep them.
func TestReservationsAndLabelsStay(t *testing.T) {
	f := newFake(t)
	f.add("web", "br0", "192.168.1.50", true)
	own := map[string]string{"printer": "192.168.1.20", "server": "192.168.1.30"}
	f.nets["br0"].ipam[0].Aux = maps.Clone(own)
	f.nets["br0"].labels = map[string]string{"mine": "yes"}
	turnOn(t, "")
	want := maps.Clone(own)
	want["lan-bridge-server"] = "192.168.1.10"
	if got := f.nets["br0"].ipam[0].Aux; !maps.Equal(got, want) {
		t.Fatal("on:", got)
	}
	p, _ := plan(opBack, "")
	if err := begin(opBack, p.Token, ""); err != nil {
		t.Fatal(err)
	}
	if got := f.nets["br0"].ipam[0].Aux; !maps.Equal(got, own) {
		t.Fatal("back:", got)
	}
	if got := f.nets["br0"].labels; got["mine"] != "yes" {
		t.Fatal("labels:", got)
	}
}

func TestAnotherGatewayAsksAgain(t *testing.T) {
	f := newFake(t)
	f.add("web", "br0", "192.168.1.50", true)
	p, _ := plan(opOn, "")
	f.nets["br0"].ipam[0].Gateway = "192.168.1.2"
	if err := begin(opOn, p.Token, ""); err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatal(err)
	}
	if len(f.calls) != 0 {
		t.Fatal(f.calls)
	}
}

func TestRangeOfABridgeIsNotChanged(t *testing.T) {
	f := newFake(t)
	f.add("web", "br0", "192.168.1.50", true)
	turnOn(t, "192.168.1.192/27")
	p, err := plan(opOn, "192.168.1.128/27")
	if err != nil || !strings.Contains(strings.Join(p.Refusals, " "), "range is not changed") {
		t.Fatal(err, p.Refusals)
	}
}

func TestExampleStaysInside(t *testing.T) {
	for subnet, want := range map[string]string{"192.168.1.0/27": "", "192.168.1.0/26": "", "192.168.1.0/25": "192.168.1.64/27", "192.168.1.0/24": "192.168.1.192/27"} {
		if got := exampleRange(subnet); got != want {
			t.Error(subnet, got)
		}
	}
}

func TestAliasOfTheUserStays(t *testing.T) {
	c := Container{ID: "db0123456789abcdef", Name: "/database"}
	c.NetworkSettings.Networks = map[string]*Attachment{"br0": {Aliases: []string{"db", "db0123456789", "www"}}}
	if got := endpoint(c, "br0", true).Aliases; !slices.Equal(got, []string{"db", "www"}) {
		t.Fatal(got)
	}
}
