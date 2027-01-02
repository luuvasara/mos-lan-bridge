// The guard: keeps the ports of containers and VMs on br0 after MOS rebuilds it,
// and the Docker network in place. It touches no port it does not know.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type Port struct {
	Index int `json:"index"`
	// Bridge is the number br0 had when the port was last seen on it.
	Bridge  int    `json:"bridge"`
	Owner   string `json:"owner"`
	Hairpin bool   `json:"hairpin"`
	// Unfinished: put on br0, but bringing it up or its hairpin failed.
	Unfinished bool `json:"unfinished,omitempty"`
}

type Repair struct {
	Time  time.Time `json:"time"`
	Cause string    `json:"cause"`
	What  []string  `json:"what"`
}

// State lives in /run: it is gone after a restart, as the ports are.
type State struct {
	Ports   map[string]Port `json:"ports"`
	Bridge  int             `json:"bridge"`
	Last    *Repair         `json:"last_repair"`
	Repairs int             `json:"repairs"`
	Waiting string          `json:"waiting"`
	// MissingSince: the network is not as it should be since then.
	MissingSince time.Time `json:"missing_since"`
	// Missing: since when each container, still remembered, is off the network.
	Missing map[string]time.Time `json:"missing"`
	Error   string               `json:"error"`
	// Tries are the containers that did not get the network at the last try.
	Tries map[string]Try `json:"tries,omitempty"`
	// Shim: the alert about the shim plugin has been sent.
	Shim bool `json:"shim_told"`
}

// Try is a container that did not get the network.
type Try struct {
	Count int       `json:"count"`
	Next  time.Time `json:"next"`
	// Kind is the kind of fault that was told.
	Kind  string `json:"kind"`
	Error string `json:"error"`
}

// The waits between the tries for one container; the last one repeats.
var pauses = []time.Duration{5 * time.Second, 15 * time.Second, time.Minute, 5 * time.Minute}

// faultKind sorts Docker's message: its text holds numbers that differ each time.
func faultKind(msg string) string {
	for _, k := range []struct{ has, kind string }{
		{"already in use", "address taken"},
		{"already allocated", "address taken"},
		{"no available", "no free address"},
		{"no configured subnet", "address outside the network"},
		{"port is already allocated", "port taken"},
		{"Docker does not answer", "no answer"},
	} {
		if strings.Contains(msg, k.has) {
			return k.kind
		}
	}
	return "other"
}

// retry gives each waiting container the network when its time has come.
func retry(state *State, waiting []Endpoint) error {
	tries := map[string]Try{}
	var errs []error
	for _, e := range waiting {
		t := state.Tries[e.ID]
		if now().Before(t.Next) {
			tries[e.ID] = t
			continue
		}
		err := attach("br0", "bridge", []Endpoint{e})
		if err == nil {
			continue
		}
		errs = append(errs, err)
		if kind := faultKind(err.Error()); kind != t.Kind {
			tell(err.Error()+" It is tried again, at longer intervals.", "warning")
			t.Kind = kind
		}
		t.Next = now().Add(pauses[min(t.Count, len(pauses)-1)])
		t.Count++
		t.Error = err.Error()
		tries[e.ID] = t
	}
	state.Tries = tries
	return errors.Join(errs...)
}

// Known is the network as last seen whole, on the boot stick: what to give back
// when something removed it.
type Known struct {
	Spec      NetSpec    `json:"spec"`
	Endpoints []Endpoint `json:"endpoints"`
	// Pending are the containers still to be given the network after the guard
	// made it again. They are tried until they have it or are removed.
	Pending []string `json:"pending,omitempty"`
}

func statePath() string { return filepath.Join(runDir, "state.json") }
func knownPath() string { return filepath.Join(configDir, "known.json") }

func readState() (State, error) {
	var s State
	err := readJSON(statePath(), &s)
	if s.Ports == nil {
		s.Ports = map[string]Port{}
	}
	return s, err
}

// forgetAfter is how long a container has to be off the network before it is
// forgotten. A network that is being removed loses its containers one by one,
// and a look in between must not take what is left for the whole.
const forgetAfter = 30 * time.Second

// patience is how long the network has to be wrong before it is made again: a
// start of Docker or a save of its settings makes it wrong for a moment.
var patience = 8 * time.Second

var now = time.Now

// asked is what made a look when a person asked for it.
const asked = "asked for on the page or in a terminal"

// pass is one look of the guard. seen says what made it look.
func pass(seen string) error {
	f, err := lock("op.lock", false)
	if err != nil {
		// A change is running; it takes care of the network itself.
		return errChanging
	}
	defer f.Close()
	return passLocked(seen)
}

// errChanging: no look, as a change holds the lock.
var errChanging = errors.New("a change is running")

// unseen is why a look could not be made at all: nothing was checked or put
// back, and nothing further down says so.
type unseen struct{ error }

// noteLook says once that the guard cannot look, once more when the reason
// changes, and once when it can again. last is the reason said before.
func noteLook(last string, err error) string {
	var u unseen
	switch {
	case errors.Is(err, errChanging):
	case errors.As(err, &u):
		if u.Error() != last {
			tell("The guard cannot look at br0, so ports are not put back after a network restart: "+u.Error()+
				". Check that the boot stick can be read and the server's network is up; the guard keeps trying.", "warning")
		}
		return u.Error()
	case last != "":
		tell("The guard can look at br0 again and puts ports back after a network restart.", "normal")
		return ""
	}
	return last
}

// passLocked is pass for a caller that holds op.lock.
func passLocked(seen string) error {
	if aside() != "" {
		return nil
	}
	s, err := adopt()
	if err != nil {
		return unseen{err}
	}
	if !s.On {
		return nil
	}
	state, err := readState()
	if err != nil {
		// A broken record only costs what was known before.
		fmt.Fprintln(os.Stderr, err)
	}
	all, err := links()
	if err != nil {
		return unseen{err}
	}
	members, err := br0Members()
	if err != nil {
		return unseen{err}
	}
	ok, why := ready(all, members)
	if ok {
		if err := rememberMembers(members); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}
	state.Waiting = why
	msg := ""
	if ok {
		// Before anything else: a bridge takes the lowest of its ports' addresses.
		if err = pin(all, members); err != nil {
			err = fmt.Errorf("br0's hardware address could not be kept, so the guard changed nothing: %w", err)
		} else {
			blocked := shim(all)
			if blocked != "" && !state.Shim {
				tell(blocked, "alert")
			}
			state.Shim = blocked != ""
			if seen == asked {
				// Asked for: every waiting container is tried now.
				for id, t := range state.Tries {
					t.Next = time.Time{}
					state.Tries[id] = t
				}
			}
			perr := keepPorts(&state, all, members, seen)
			// The containers that are waited for are told of one by one.
			waited, nerr := keepNetwork(&state, s, seen, blocked != "")
			err = errors.Join(perr, nerr)
			if err != nil {
				msg = err.Error()
			}
			if msg != "" && msg != state.Error {
				tell(msg, "warning")
			}
			state.Error = msg
			return errors.Join(err, waited, writeJSON(statePath(), state))
		}
		if err != nil {
			msg = err.Error()
		}
	}
	if msg != "" && msg != state.Error {
		tell(msg, "warning")
	}
	state.Error = msg
	return errors.Join(err, writeJSON(statePath(), state))
}

// containerPorts finds the server's end of the veth of each running container.
func containerPorts(all map[string]Link, cons []Container) (map[string]string, []error) {
	out := map[string]string{}
	var errs []error
	for _, c := range cons {
		if !c.State.Running || c.State.Pid == 0 {
			continue
		}
		inside, err := linksOf(c.State.Pid)
		if err != nil {
			errs = append(errs, fmt.Errorf("container %s: %w", c.name(), err))
			continue
		}
		mac := c.NetworkSettings.Networks["br0"].Mac
		for _, in := range inside {
			if in.Address != mac || in.PeerIdx == 0 {
				continue
			}
			for name, l := range all {
				if l.Index == in.PeerIdx && l.LinkInfo.Kind == "veth" {
					out[name] = "container " + c.name()
				}
			}
		}
	}
	return out, errs
}

func linksOf(pid int) (map[string]Link, error) {
	out, err := command("nsenter", "-t", strconv.Itoa(pid), "-n", "ip", "-j", "addr", "show")
	if err != nil {
		return nil, err
	}
	return parseLinks(out)
}

// VMPort is a network card of a running virtual machine on br0, as libvirt says.
type VMPort struct {
	VM, Port, Mac string
}

// vmPorts is empty without libvirt.
func vmPorts() []VMPort {
	out, err := command("virsh", "-c", "qemu:///system", "list", "--name")
	if err != nil {
		// VMs are switched off; ports seen before are still remembered.
		return nil
	}
	var ports []VMPort
	for _, vm := range strings.Split(out, "\n") {
		if vm = strings.TrimSpace(vm); vm == "" {
			continue
		}
		list, err := command("virsh", "-c", "qemu:///system", "domiflist", vm)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(list, "\n") {
			// Interface Type Source Model MAC
			if f := strings.Fields(line); len(f) == 5 && f[1] == "bridge" && f[2] == "br0" {
				ports = append(ports, VMPort{vm, f[0], strings.ToLower(f[4])})
			}
		}
	}
	return ports
}

func keepPorts(state *State, all map[string]Link, members []string, seen string) error {
	br := all["br0"]
	rebuilt := state.Bridge != 0 && state.Bridge != br.Index
	var errs []error
	// The ports the plugin knows to belong on br0.
	want := map[string]string{}
	n, err := inspectNetwork("br0")
	if err == nil && n.onBr0() {
		cons, err := containersOn("br0")
		if err != nil {
			errs = append(errs, err)
		}
		ports, perr := containerPorts(all, cons)
		errs = append(errs, perr...)
		want = ports
	}
	for _, v := range vmPorts() {
		want[v.Port] = "VM " + v.VM
	}
	for name, p := range state.Ports {
		if l, ok := all[name]; !ok || l.Index != p.Index {
			delete(state.Ports, name)
		} else if (p.Unfinished || p.Bridge != br.Index) && want[name] == "" {
			// Seen on the br0 of before, ex. of an LXC container.
			want[name] = p.Owner
		}
	}
	var back []string
	wanted := make([]string, 0, len(want))
	for name := range want {
		wanted = append(wanted, name)
	}
	slices.Sort(wanted)
	for _, name := range wanted {
		l, ok := all[name]
		if !ok || !l.guestKind() {
			continue
		}
		old := state.Ports[name]
		off := l.Master == ""
		if !off && !(l.Master == "br0" && old.Unfinished) {
			continue
		}
		if off {
			if _, err := command("ip", "link", "set", "dev", name, "master", "br0"); err != nil {
				errs = append(errs, fmt.Errorf("%s of %s is not back on br0: %w", name, want[name], err))
				continue
			}
		}
		unfinished := false
		if _, err := command("ip", "link", "set", "dev", name, "up"); err != nil {
			errs = append(errs, fmt.Errorf("%s of %s is on br0 but not up: %w", name, want[name], err))
			unfinished = true
		}
		if old.Hairpin {
			if _, err := command("ip", "link", "set", "dev", name, "type", "bridge_slave", "hairpin", "on"); err != nil {
				errs = append(errs, fmt.Errorf("%s of %s is on br0 without its hairpin setting: %w", name, want[name], err))
				unfinished = true
			}
		}
		state.Ports[name] = Port{Index: l.Index, Bridge: br.Index, Owner: want[name], Hairpin: old.Hairpin, Unfinished: unfinished}
		// A retry that fails again is no new repair.
		if off || !unfinished {
			back = append(back, want[name]+" ("+name+")")
		}
	}
	if len(back) > 0 {
		if all, err = links(); err != nil {
			return errors.Join(append(errs, err)...)
		}
		cause := "a port was found off br0"
		if rebuilt {
			cause = "br0 was made again, as when MOS restarts the network"
		}
		state.Last = &Repair{now(), cause + " (noticed by " + seen + ")", back}
		state.Repairs++
		tell("Put back on br0, because "+cause+": "+strings.Join(back, ", "), "normal")
	}
	for name, l := range all {
		if l.Master != "br0" || !l.guestKind() || slices.Contains(members, name) {
			continue
		}
		owner := want[name]
		if owner == "" {
			owner = state.Ports[name].Owner
		}
		if owner == "" {
			owner = "another guest, port " + name
		}
		p := Port{Index: l.Index, Bridge: br.Index, Owner: owner, Hairpin: l.LinkInfo.SlaveData.Hairpin}
		if old := state.Ports[name]; old.Unfinished && old.Index == l.Index {
			// What it was to have, not what it has now.
			p.Hairpin, p.Unfinished = old.Hairpin, true
		}
		state.Ports[name] = p
	}
	state.Bridge = br.Index
	return errors.Join(errs...)
}

// keepNetwork: with blocked, the network is not made while it is not there.
// waited holds the faults of containers that are still to get it.
func keepNetwork(state *State, s Settings, seen string, blocked bool) (waited, err error) {
	n, err := inspectNetwork("br0")
	if err != nil {
		// Docker is stopped or starting. Nothing to keep until it answers.
		state.MissingSince = time.Time{}
		return nil, nil
	}
	var known Known
	if err := readJSON(knownPath(), &known); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	if n.onBr0() {
		state.MissingSince = time.Time{}
		cons, err := containersOn("br0")
		if err != nil {
			return nil, err
		}
		var pendErr error
		var waiting []Endpoint
		if len(known.Pending) > 0 {
			if waiting, err = pending(known, cons); err != nil {
				return nil, err
			}
		}
		pendErr = retry(state, waiting)
		if len(waiting) > 0 {
			if cons, err = containersOn("br0"); err != nil {
				return pendErr, err
			}
		}
		is := Known{Spec: *specOf(n), Endpoints: endpoints(cons, "br0", "bridge")}
		for _, e := range without(waiting, is.Endpoints) {
			is.Pending = append(is.Pending, e.ID)
			is.Endpoints = append(is.Endpoints, e)
		}
		missing := map[string]time.Time{}
		for _, e := range without(known.Endpoints, is.Endpoints) {
			since, ok := state.Missing[e.ID]
			if !ok {
				since = now()
			}
			if now().Sub(since) < forgetAfter {
				is.Endpoints = append(is.Endpoints, e)
				missing[e.ID] = since
			}
		}
		state.Missing = missing
		slices.SortFunc(is.Endpoints, func(a, b Endpoint) int { return strings.Compare(a.ID, b.ID) })
		// Written only when it changed: it is on the boot stick.
		if same(is, known) {
			return pendErr, nil
		}
		return pendErr, writeJSON(knownPath(), is)
	}
	if state.MissingSince.IsZero() {
		state.MissingSince = now()
	}
	if now().Sub(state.MissingSince) < patience || blocked || unfinished() {
		// The record of an unfinished change says what belongs where.
		return nil, nil
	}
	if n != nil {
		cons, err := containersOn("br0")
		if err != nil {
			return nil, err
		}
		if len(cons) > 0 {
			return nil, fmt.Errorf("Docker's network br0 is %s again and has containers, so it is left as it is. The server and these containers do not reach each other. Open LAN Bridge and move them", n.Driver)
		}
	}
	if err := removeEmptyLAN(); err != nil {
		return nil, err
	}
	spec := known.Spec
	if spec.Name == "" || !ourSpec(spec) {
		all, err := links()
		if err != nil {
			return nil, err
		}
		ipam, err := lanIPAM(all, "br0")
		if err != nil {
			return nil, err
		}
		ipam.IPRange = s.Range
		spec = br0Spec(ipam)
	}

	if n != nil {
		if err := removeNetwork("br0"); err != nil {
			return nil, fmt.Errorf("MOS's empty network br0 could not be replaced: %w", err)
		}
	}
	all, err := links()
	if err != nil {
		return nil, err
	}
	// The server's address may have changed since the network was noted.
	aux := maps.Clone(spec.IPAM.Aux)
	// The plugin's own entry is the second name when a first one was taken.
	if _, ok := aux[serverKeys[1]]; ok {
		delete(aux, serverKeys[1])
	} else {
		delete(aux, serverKeys[0])
	}
	spec.IPAM.Aux = reserveServer(aux, all, known.Endpoints)
	// Written before the network is made: a container that does not get it, also
	// when the guard is stopped in between, is tried again.
	if len(known.Endpoints) > 0 {
		known.Spec, known.Pending = spec, nil
		for _, e := range known.Endpoints {
			known.Pending = append(known.Pending, e.ID)
		}
		if err := writeJSON(knownPath(), known); err != nil {
			return nil, fmt.Errorf("the containers to give the network could not be noted, so it was not made again: %w", err)
		}
	}
	if err := createNetwork(spec); err != nil {
		return nil, fmt.Errorf("the network br0 is gone and could not be made again: %w", err)
	}
	state.MissingSince, state.Missing, state.Tries = time.Time{}, nil, nil
	// Those that somebody has put elsewhere in the meantime are left out.
	want, err := pending(Known{Endpoints: known.Endpoints, Pending: known.Pending}, nil)
	if err != nil {
		return nil, err
	}
	pendErr := retry(state, want)
	cons, lerr := containersOn("br0")
	what := []string{"the network br0"}
	for _, c := range cons {
		what = append(what, "container "+c.name())
	}
	cause := "Docker's network br0 was removed or replaced"
	state.Last = &Repair{now(), cause + " (noticed by " + seen + ")", what}
	state.Repairs++
	tell(cause+"; made again as a bridge on br0 with "+strconv.Itoa(len(cons))+" of "+strconv.Itoa(len(want))+" containers.", "warning")
	return pendErr, lerr
}

// pending gives the containers still to be given the network: those noted that
// exist and are not among cons.
func pending(known Known, cons []Container) ([]Endpoint, error) {
	var out []Endpoint
	for _, e := range known.Endpoints {
		if !slices.Contains(known.Pending, e.ID) || slices.ContainsFunc(cons, func(c Container) bool { return c.ID == e.ID }) {
			continue
		}
		if c, err := inspectContainer(e.ID); errors.Is(err, errNotFound) {
			continue
		} else if err != nil {
			return nil, err
		} else if moved(c, e, "br0") {
			continue
		}
		out = append(out, e)
	}
	return out, nil
}

// forgetPending drops the note once a change has put the containers where the
// user asked for them.
func forgetPending() {
	var known Known
	err := readJSON(knownPath(), &known)
	if err == nil && len(known.Pending) > 0 {
		known.Pending = nil
		err = writeJSON(knownPath(), known)
	}
	if err != nil {
		logLine("the containers noted for another try could not be cleared: " + err.Error())
	}
}

// without gives those of a whose container is not in b.
func without(a, b []Endpoint) []Endpoint {
	var out []Endpoint
	for _, e := range a {
		if !slices.ContainsFunc(b, func(o Endpoint) bool { return o.ID == e.ID }) {
			out = append(out, e)
		}
	}
	return out
}

func same(a, b any) bool {
	x, err := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err == nil && err2 == nil && bytes.Equal(x, y)
}

// boot runs before MOS starts Docker.
func boot() error {
	s, err := readSettings()
	if err != nil || !s.On || aside() != "" {
		return err
	}
	all, err := links()
	if err != nil {
		return err
	}
	members, err := br0Members()
	if err != nil {
		return err
	}
	if ok, why := ready(all, members); !ok {
		fmt.Println("br0 is not kept yet: " + why)
		return nil
	}
	return pin(all, members)
}

// start makes sure the guard runs when there is something to keep.
func start() error {
	if why := aside(); why != "" {
		fmt.Println(why)
		return stopDaemon()
	}
	s, err := adopt()
	if err != nil {
		return err
	}
	if !s.On && !unfinished() {
		return nil
	}
	return ensureDaemon()
}

// recoverCutOff takes back a change that a power cut or a stop ended half way.
// It tries once until the server is started again: when the record of it cannot
// be written, it would otherwise start over at each look.
func recoverCutOff() {
	j, err := readJournal()
	if err != nil || j == nil || j.Phase != "running" {
		return
	}
	f, err := lock("op.lock", false)
	if err != nil {
		return
	}
	defer f.Close()
	tried := filepath.Join(runDir, "tried-"+strconv.FormatInt(j.Time.UnixNano(), 10))
	if _, err := os.Stat(tried); err == nil {
		return
	}
	// Docker has to answer; until then the journal waits.
	if _, err := inspectNetwork(j.To.Name); err != nil {
		return
	}
	if err := os.WriteFile(tried, nil, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return
	}
	// The error is in the journal, logged and notified.
	_ = restore(j)
}

func running() bool { return locked("guard.lock") }

var ensureDaemon = func() error {
	if running() {
		return nil
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(self, "daemon")
	// Its own session and no open output: MOS waits for the output of what it
	// calls to end, and the guard does not end.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Dir = "/"
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("the guard did not start, so ports are not put back after a network restart: %w", err)
	}
	for range 100 {
		if running() {
			return cmd.Process.Release()
		}
		time.Sleep(20 * time.Millisecond)
	}
	return errors.New("the guard ended at once, so ports are not put back after a network restart; see the system log")
}

// stopWait is longer than one command may run (20 seconds).
var stopWait = 30 * time.Second

// guardPID is the guard's process, 0 when its number is not written yet or the
// process of that number is not this program.
func guardPID() int {
	b, err := os.ReadFile(filepath.Join(runDir, "guard.lock"))
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid < 2 || !isOurs(pid) {
		return 0
	}
	return pid
}

// isOurs compares the program of the process with this one by name: after an
// update the file is a new one, and the old one reads "(deleted)".
var isOurs = func(pid int) bool {
	self, err := os.Executable()
	exe, err2 := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
	return err == nil && err2 == nil && filepath.Base(strings.TrimSuffix(exe, " (deleted)")) == filepath.Base(self)
}

// stopDaemon asks the guard to end, and ends it when it does not within stopWait.
func stopDaemon() error {
	f, err := lock("guard.lock", false)
	if err == nil {
		f.Close()
		return nil
	}
	if !errors.Is(err, syscall.EWOULDBLOCK) {
		return err
	}
	// The number is written a moment after the lock is taken.
	pid := guardPID()
	for i := 0; pid == 0 && i < 100 && running(); i++ {
		time.Sleep(20 * time.Millisecond)
		pid = guardPID()
	}
	if !running() {
		return nil
	}
	if pid == 0 {
		return errors.New("the guard's process cannot be made out, so it was not stopped")
	}
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		if err := syscall.Kill(pid, sig); err != nil && err != syscall.ESRCH {
			return fmt.Errorf("the guard (process %d) could not be stopped: %w", pid, err)
		}
		for end := time.Now().Add(stopWait); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if !running() {
				return nil
			}
		}
	}
	return fmt.Errorf("the guard (process %d) did not end", pid)
}

// linkChanges reports every change of a network link the kernel tells of.
func linkChanges() (<-chan struct{}, error) {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, syscall.NETLINK_ROUTE)
	if err != nil {
		return nil, err
	}
	// Group 1: RTNLGRP_LINK.
	if err := syscall.Bind(fd, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK, Groups: 1}); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	c := make(chan struct{}, 1)
	go func() {
		buf := make([]byte, 64<<10)
		for {
			// ENOBUFS says that messages were lost: a change all the same.
			if _, _, err := syscall.Recvfrom(fd, buf, 0); err != nil && err != syscall.ENOBUFS && err != syscall.EINTR {
				logLine("changes of the network are no longer reported, the guard looks every 5 seconds: " + err.Error())
				syscall.Close(fd)
				return
			}
			select {
			case c <- struct{}{}:
			default:
			}
		}
	}()
	return c, nil
}

// settle waits until the links have been quiet for a moment, ex. while MOS
// restarts the network, but never longer than 3 seconds.
func settle(events <-chan struct{}) {
	limit := time.After(3 * time.Second)
	for {
		select {
		case <-events:
		case <-time.After(300 * time.Millisecond):
			return
		case <-limit:
			return
		}
	}
}

func daemon() error {
	// Whoever asks whether a guard runs holds the lock for a moment.
	f, err := lock("guard.lock", false)
	for i := 0; err != nil && i < 50; i++ {
		time.Sleep(20 * time.Millisecond)
		f, err = lock("guard.lock", false)
	}
	if err != nil {
		return fmt.Errorf("a guard is running already: %w", err)
	}
	defer f.Close()
	if err := f.Truncate(0); err != nil {
		return err
	}
	if _, err := f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0); err != nil {
		return err
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	events, err := linkChanges()
	if err != nil {
		logLine("changes of the network are not reported, the guard looks every 5 seconds: " + err.Error())
	}
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	seen := "the start of the guard"
	blind := ""
	for {
		recoverCutOff()
		restored, err := autoRestore()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
		if restored {
			// Back where it was; with nothing turned on there is nothing to guard.
			if s, err := readSettings(); err == nil && !s.On {
				return nil
			}
		}
		err = pass(seen)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
		blind = noteLook(blind, err)
		seen = "the kernel's report of a change"
		select {
		case <-stop:
			return nil
		case <-events:
			settle(events)
		case <-tick.C:
			seen = "the check every 5 seconds"
		}
	}
}

// uninstall takes the containers back to MOS's own network. A failure says what
// is left and what to do.
func uninstall() error {
	if err := stopDaemon(); err != nil {
		// Go on: what is left behind matters more, and the lock below keeps a pass out.
		logLine(err.Error())
	}
	if aside() != "" {
		return nil
	}
	f, err := lock("op.lock", true)
	if err != nil {
		return err
	}
	defer f.Close()
	left := func(why string) error {
		msg := "LAN Bridge is removed, but the containers could not all be moved back to MOS's network: " + why + " " + byHand()
		tell(msg, "alert")
		return errors.New(msg)
	}
	if j, err := readJournal(); err != nil {
		return left(err.Error())
	} else if j != nil && (j.Phase == "running" || j.Phase == "failed") {
		if err := restore(j); err != nil {
			return left(err.Error())
		}
	}
	s, err := adopt()
	if err != nil {
		return left(err.Error())
	}
	if !s.On {
		return nil
	}
	p, err := plan(opBack, "")
	if err != nil {
		return left(err.Error())
	}
	if len(p.Refusals) > 0 {
		return left(strings.Join(p.Refusals, " "))
	}
	j, err := prepare(opBack, p.Token, "")
	if err != nil {
		return left(err.Error())
	}
	if err := carryOut(j); err != nil {
		return left(j.Error)
	}
	return nil
}

// byHand gives the steps that finish a way back without the plugin, whose
// records MOS deletes with it.
func byHand() string {
	var eps []Endpoint
	add := func(more []Endpoint) { eps = append(eps, without(more, eps)...) }
	if j, err := readJournal(); err == nil && j != nil {
		add(j.Endpoints)
	}
	n, nerr := inspectNetwork("br0")
	if nerr == nil && n != nil {
		if cons, err := containersOn("br0"); err == nil {
			add(endpoints(cons, "br0", n.Driver))
		}
	}
	var known Known
	if err := readJSON(knownPath(), &known); err == nil {
		add(known.Endpoints)
	}
	var off, on []string
	for _, e := range eps {
		off = append(off, "docker network disconnect br0 "+e.Name)
		at := ""
		if e.IPv4 != "" {
			at = "--ip " + e.IPv4 + " "
		}
		on = append(on, "docker network connect "+at+"br0 "+e.Name)
	}
	if len(on) == 0 {
		on = []string{"add your containers to br0 on the Docker page"}
	}
	now := "Docker's network br0 cannot be looked at now."
	switch {
	case nerr == nil && n == nil:
		now = "There is no Docker network br0 now."
	case nerr == nil:
		now = "Docker's network br0 is now a " + n.Driver + " network."
	}
	remove := ""
	if nerr != nil || n != nil && n.Driver == "bridge" {
		if len(off) > 0 {
			remove = strings.Join(off, "; ") + " (an error for one that is not on it does no harm); "
		}
		remove += "docker network rm br0; "
	}
	save := ""
	if remove != "" || n == nil {
		save = "save the Docker settings in MOS, which makes its network br0 again; then "
	}
	return now + " Finish by hand, in a terminal with Docker running: " + remove + save + strings.Join(on, "; ") + ". Nothing keeps a bridge on br0 without the plugin: when MOS restarts the network, containers on it lose theirs."
}
