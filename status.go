// What the page shows, read from the system at the time of asking.
package main

import (
	"encoding/json"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"sync"
)

type Member struct {
	// Kind: container or vm.
	Kind string `json:"kind"`
	Name string `json:"name"`
	// Address is "" when the server does not know it.
	Address string `json:"address"`
	Fixed   bool   `json:"fixed"`
	Port    string `json:"port"`
	// State: answers, silent, off (not on br0), cut (MOS's network, by design),
	// unknown (no address seen) or stopped.
	State string `json:"state"`
}

type NetworkInfo struct {
	Driver  string `json:"driver"`
	Subnet  string `json:"subnet"`
	Gateway string `json:"gateway"`
	Range   string `json:"range"`
	OnBr0   bool   `json:"on_br0"`
}

type Status struct {
	Aside    string       `json:"aside"`
	On       bool         `json:"on"`
	Refusals []string     `json:"refusals"`
	Docker   string       `json:"docker_error"`
	Network  *NetworkInfo `json:"network"`
	Members  []Member     `json:"members"`
	Server   string       `json:"server_address"`
	// IPv6: br0 has a public address, which the router gave.
	IPv6    bool     `json:"ipv6"`
	Guard   bool     `json:"guard"`
	Busy    bool     `json:"busy"`
	Cut     bool     `json:"cut_off"`
	Change  *Journal `json:"last_change"`
	Last    *Repair  `json:"last_repair"`
	Repairs int      `json:"repairs"`
	Waiting string   `json:"waiting"`
	Errors  []string `json:"errors"`
	// Shim says why the shim plugin stands in the way of a network that is on.
	Shim string `json:"shim"`
}

// ping asks the address once.
func ping(address string) bool {
	_, err := command("ping", "-c", "1", "-W", "1", address)
	return err == nil
}

// neighbours maps hardware addresses to what the server has seen them use.
func neighbours() map[string]string {
	out, err := command("ip", "-j", "-4", "neigh", "show", "dev", "br0")
	m := map[string]string{}
	var list []struct {
		Dst string `json:"dst"`
		Mac string `json:"lladdr"`
	}
	if err != nil || json.Unmarshal([]byte(out), &list) != nil {
		return m
	}
	for _, n := range list {
		m[strings.ToLower(n.Mac)] = n.Dst
	}
	return m
}

func status() Status {
	s := Status{Aside: aside(), Refusals: []string{}, Members: []Member{}, Errors: []string{}}
	fail := func(err error) {
		if err != nil {
			s.Errors = append(s.Errors, err.Error())
		}
	}
	settings, err := readSettings()
	fail(err)
	s.On = settings.On
	state, err := readState()
	fail(err)
	s.Guard, s.Last, s.Repairs, s.Waiting = running(), state.Last, state.Repairs, state.Waiting
	if state.Error != "" {
		s.Errors = append(s.Errors, state.Error)
	}
	for _, id := range slices.Sorted(maps.Keys(state.Tries)) {
		s.Errors = append(s.Errors, state.Tries[id].Error)
	}
	s.Change, err = readJournal()
	fail(err)
	if s.Change != nil && (s.Change.Phase == "running" || s.Change.Phase == "failed") {
		s.Busy = locked("op.lock")
		s.Cut = !s.Busy && s.Change.Phase == "running"
	}
	all, err := links()
	if err != nil {
		fail(err)
		all = map[string]Link{}
	}
	br := all["br0"]
	if p, ok := br.global4(); ok {
		s.Server = p.Addr().String()
	}
	for _, a := range br.Addrs {
		s.IPv6 = s.IPv6 || a.Family == "inet6" && a.Scope == "global" && !strings.HasPrefix(a.Local, "fd") && !strings.HasPrefix(a.Local, "fc")
	}
	if s.Aside != "" {
		return s
	}
	r, _ := hostRefusals(all)
	s.Refusals = append(s.Refusals, r...)

	n, err := inspectNetwork("br0")
	if err != nil {
		s.Docker = err.Error()
	}
	s.On = effective(settings, n).On
	if s.On || n.onBr0() {
		s.Shim = shim(all)
	}
	if n != nil {
		s.Network = &NetworkInfo{Driver: n.Driver, OnBr0: n.onBr0()}
		if len(n.IPAM.Config) > 0 {
			c := n.IPAM.Config[0]
			s.Network.Subnet, s.Network.Gateway, s.Network.Range = c.Subnet, c.Gateway, c.IPRange
		}
		cons, err := containersOn("br0")
		fail(err)
		ports := map[string]string{}
		if n.onBr0() {
			var errs []error
			ports, errs = containerPorts(all, cons)
			for _, e := range errs {
				fail(e)
			}
		}
		for _, c := range cons {
			a := c.NetworkSettings.Networks["br0"]
			m := Member{Kind: "container", Name: c.name(), Address: a.IP}
			if a.IPAM != nil && a.IPAM.IPv4 != "" {
				m.Address, m.Fixed = a.IPAM.IPv4, true
			}
			for port, owner := range ports {
				if owner == "container "+m.Name {
					m.Port = port
				}
			}
			switch {
			case !c.State.Running:
				m.State = "stopped"
			case !n.onBr0():
				m.State = "cut"
			case m.Port == "" || all[m.Port].Master != "br0":
				m.State = "off"
			}
			s.Members = append(s.Members, m)
		}
		if p, ok := br.global4(); ok && n.onBr0() && len(n.IPAM.Config) > 0 {
			if subnet, err := netip.ParsePrefix(n.IPAM.Config[0].Subnet); err == nil && !subnet.Contains(p.Addr()) {
				s.Errors = append(s.Errors, "The server's address "+p.Addr().String()+" is not inside Docker's network "+subnet.String()+": your network changed since it was made. Use \"Way back\", save the Docker settings, then turn on again.")
			}
		}
	}
	// Containers noted as belonging to the plugin's network that are not on it.
	if n.onBr0() || s.On {
		var known Known
		fail(readJSON(knownPath(), &known))
		if !n.onBr0() {
			for _, e := range known.Endpoints {
				known.Pending = append(known.Pending, e.ID)
			}
		}
		var cons []Container
		var err error
		if n != nil {
			cons, err = containersOn("br0")
			fail(err)
		}
		waiting, err := pending(known, cons)
		if s.Docker == "" {
			fail(err)
		}
		for _, e := range waiting {
			s.Members = append(s.Members, Member{Kind: "container", Name: e.Name, Address: e.IPv4, Fixed: e.IPv4 != "", State: "off"})
		}
	}
	seen := neighbours()
	for _, v := range vmPorts() {
		m := Member{Kind: "vm", Name: v.VM, Port: v.Port, Address: seen[v.Mac]}
		switch {
		case all[v.Port].Master != "br0":
			m.State = "off"
		case m.Address == "":
			m.State = "unknown"
		}
		s.Members = append(s.Members, m)
	}
	var wg sync.WaitGroup
	for i := range s.Members {
		if m := &s.Members[i]; m.State == "" {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if ping(m.Address) {
					m.State = "answers"
				} else {
					m.State = "silent"
				}
			}()
		}
	}
	wg.Wait()
	slices.SortStableFunc(s.Members, func(a, b Member) int { return strings.Compare(a.Kind+a.Name, b.Kind+b.Name) })
	return s
}
