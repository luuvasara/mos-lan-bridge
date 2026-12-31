// What a change would do, worked out before anything changes. The page asks its
// question from this, and the token makes sure the answer fits what was shown.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
)

const (
	opOn   = "on"
	opBack = "back"
	// opKeep closes a change that was stopped at a network somebody set up.
	opKeep = "keep"
)

// NetSpec is enough to make a Docker network again.
type NetSpec struct {
	Name       string            `json:"name"`
	Driver     string            `json:"driver"`
	Options    map[string]string `json:"options"`
	Labels     map[string]string `json:"labels,omitempty"`
	Internal   bool              `json:"internal,omitempty"`
	Attachable bool              `json:"attachable,omitempty"`
	IPAM       IPAMConfig        `json:"ipam"`
}

func specOf(n *Network) *NetSpec {
	s := &NetSpec{Name: n.Name, Driver: n.Driver, Options: n.Options, Labels: n.Labels, Internal: n.Internal, Attachable: n.Attachable}
	if len(n.IPAM.Config) > 0 {
		s.IPAM = n.IPAM.Config[0]
	}
	return s
}

// br0Spec is Docker's bridge driver on the server's own br0.
// https://docs.docker.com/engine/network/drivers/bridge/
func br0Spec(ipam IPAMConfig) NetSpec {
	return NetSpec{Name: "br0", Driver: "bridge", IPAM: ipam, Options: map[string]string{
		"com.docker.network.bridge.name": "br0",
		// The address of br0 is the server's; Docker must not set one.
		"com.docker.network.bridge.inhibit_ipv4":         "true",
		"com.docker.network.bridge.enable_ip_masquerade": "false",
		// Docker's default ("nat") cuts its other networks off from the LAN.
		"com.docker.network.bridge.gateway_mode_ipv4": "nat-unprotected",
	}, Labels: map[string]string{"lan-bridge": "1"}}
}

func createNetwork(s NetSpec) error {
	return api("POST", "/networks/create", map[string]any{
		"Name": s.Name, "Driver": s.Driver, "Options": s.Options, "Labels": s.Labels,
		"Internal": s.Internal, "Attachable": s.Attachable, "EnableIPv6": false,
		"IPAM": map[string]any{"Config": []IPAMConfig{s.IPAM}},
	}, nil)
}

type PlanContainer struct {
	Name string `json:"name"`
	// Address is the one it has or asks for; "" when it gets one at each start.
	Address string `json:"address"`
	Fixed   bool   `json:"fixed"`
	State   string `json:"state"`
}

type Plan struct {
	Op         string          `json:"op"`
	Token      string          `json:"token"`
	Refusals   []string        `json:"refusals"`
	Notes      []string        `json:"notes"`
	Containers []PlanContainer `json:"containers"`
	Subnet     string          `json:"subnet"`
	Gateway    string          `json:"gateway"`
	Range      string          `json:"range"`
	// Example is a part of the subnet to keep for containers.
	Example string   `json:"example_range"`
	Driver  string   `json:"from_driver"`
	from    *NetSpec // nil when there is no network now
	to      NetSpec
	eps     []Endpoint
}

// exampleRange is the last part of the subnet but one, ex. .192/27 in a /24; ""
// for a network too small or too large for such an example.
func exampleRange(subnet string) string {
	p, err := netip.ParsePrefix(subnet)
	if err != nil || !p.Addr().Is4() || p.Bits() > 25 || p.Bits() < 16 {
		return ""
	}
	a := p.Masked().Addr().As4()
	v := uint32(a[0])<<24 | uint32(a[1])<<16 | uint32(a[2])<<8 | uint32(a[3])
	v += 1<<(32-p.Bits()) - 64
	return netip.PrefixFrom(netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}), 27).String()
}

func checkRange(r, subnet string) (string, error) {
	if r == "" {
		return "", nil
	}
	ex := exampleRange(subnet)
	bad := func() error {
		if ex != "" {
			return fmt.Errorf("the range %q is not a part of your network %s. Write it as address/length, ex. %s", r, subnet, ex)
		}
		return fmt.Errorf("the range %q is not a part of your network %s. Write it as address/length, inside that network", r, subnet)
	}
	p, err := netip.ParsePrefix(r)
	if err != nil || !p.Addr().Is4() {
		return "", bad()
	}
	s, err := netip.ParsePrefix(subnet)
	if err != nil || p.Bits() < s.Bits() || p.Bits() > 30 || !s.Contains(p.Addr()) {
		return "", bad()
	}
	return p.Masked().String(), nil
}

// lanIPAM is the home network on dev: from MOS's Docker settings when they name
// one, else from the server's own address and router.
func lanIPAM(all map[string]Link, dev string) (IPAMConfig, error) {
	var mos struct {
		Net struct {
			Config []IPAMConfig `json:"config"`
		} `json:"docker_net"`
	}
	// MOS writes subnet and gateway in small letters; Go matches them all the same.
	if err := readJSON(dockerPath, &mos); err != nil {
		return IPAMConfig{}, err
	}
	if c := mos.Net.Config; len(c) == 1 && c[0].Subnet != "" && !strings.Contains(c[0].Subnet, ":") {
		return IPAMConfig{Subnet: c[0].Subnet, Gateway: c[0].Gateway, IPRange: c[0].IPRange}, nil
	} else if len(c) > 1 || len(c) == 1 && strings.Contains(c[0].Subnet, ":") {
		return IPAMConfig{}, errors.New("MOS's Docker settings hold an IPv6 subnet or more than one subnet, which the network on br0 cannot have: with an IPv6 subnet Docker would put the router's address on br0")
	}
	gw, _, err := defaultRoute()
	if err != nil {
		return IPAMConfig{}, err
	}
	p, ok := all[dev].global4()
	if !ok || gw == "" {
		return IPAMConfig{}, fmt.Errorf("no IPv4 address or router found on %s", dev)
	}
	return IPAMConfig{Subnet: p.Masked().String(), Gateway: gw}, nil
}

func planContainers(cons []Container, network string) (out []PlanContainer, publishing []string) {
	out = []PlanContainer{}
	for _, c := range cons {
		a := c.NetworkSettings.Networks[network]
		p := PlanContainer{Name: c.name(), State: c.State.Status, Address: a.IP}
		if a.IPAM != nil && a.IPAM.IPv4 != "" {
			p.Address, p.Fixed = a.IPAM.IPv4, true
		}
		out = append(out, p)
		if c.publishes() {
			publishing = append(publishing, c.name())
		}
	}
	return out, publishing
}

func endpoints(cons []Container, network, driver string) []Endpoint {
	var eps []Endpoint
	for _, c := range cons {
		// On ipvlan every container has the server's hardware address.
		eps = append(eps, endpoint(c, network, driver != "ipvlan"))
	}
	return eps
}

func token(p Plan) string {
	h := sha256.New()
	fmt.Fprintf(h, "%q %q %q %q %q", p.Op, p.Range, p.Subnet, p.Gateway, p.Driver)
	// The network to be made, as a whole. Maps are written in order.
	_ = json.NewEncoder(h).Encode(p.to)
	for _, e := range p.eps {
		fmt.Fprintf(h, " %q %q %q", e.ID, e.Name, e.IPv4)
	}
	return hex.EncodeToString(h.Sum(nil)[:12])
}

func plan(op, rng string) (Plan, error) {
	p := Plan{Op: op, Refusals: []string{}, Notes: []string{}, Containers: []PlanContainer{}}
	if why := aside(); why != "" {
		p.Refusals = []string{why}
		return p, nil
	}
	if op == opKeep {
		err := p.keep()
		return p, err
	}
	all, err := links()
	if err != nil {
		return p, err
	}
	s, err := readSettings()
	if err != nil {
		return p, err
	}
	refuse := func(format string, a ...any) { p.Refusals = append(p.Refusals, fmt.Sprintf(format, a...)) }
	if j, err := readJournal(); err != nil {
		return p, err
	} else if j != nil && j.Phase == "failed" {
		why := j.restoreFirst()
		refuse("%s.", strings.ToUpper(why[:1])+why[1:])
		return p, nil
	}
	if op == opOn {
		r, bridged := hostRefusals(all)
		p.Refusals = append(p.Refusals, r...)
		if !bridged {
			return p, nil
		}
	}
	cur, err := inspectNetwork("br0")
	if err != nil {
		refuse("%s. Switch Docker on under Settings, Docker.", err)
		return p, nil
	}
	var cons []Container
	if cur != nil {
		p.Driver = cur.Driver
		p.from = specOf(cur)
		if cons, err = containersOn("br0"); err != nil {
			return p, err
		}
		if cur.EnableIPv6 || len(cur.IPAM.Config) != 1 {
			refuse("Docker's network br0 has an IPv6 subnet or more than one subnet. A bridge network on br0 cannot have them: Docker would put the router's address on br0 and the server would lose its network. Take the IPv6 subnet out of the Docker settings, remove the containers and the network, then try again.")
		}
	}
	list, publishing := planContainers(cons, "br0")
	p.Containers = list
	p.eps = endpoints(cons, "br0", p.Driver)
	s = effective(s, cur)
	// Containers the plugin's network had and that are not on br0 go along: those
	// the guard still has to give it, and all of them while it is not there.
	if cur.onBr0() || s.On {
		var known Known
		if err := readJSON(knownPath(), &known); err != nil {
			return p, err
		}
		if !cur.onBr0() {
			for _, e := range known.Endpoints {
				known.Pending = append(known.Pending, e.ID)
			}
		}
		waiting, err := pending(known, cons)
		if err != nil {
			return p, err
		}
		if len(waiting) > 0 {
			p.Notes = append(p.Notes, "Not on br0 at the moment and listed from the plugin's record: "+names(waiting)+". Going on puts them on the network too. If you took one off on purpose, cancel and give it its other network first.")
		}
		for _, e := range waiting {
			p.eps = append(p.eps, e)
			p.Containers = append(p.Containers, PlanContainer{Name: e.Name, Address: e.IPv4, Fixed: e.IPv4 != "", State: "not on the network"})
		}
	}
	switch op {
	case opOn:
		switch {
		case cur == nil || cur.onBr0():
		case cur.Driver == "ipvlan" || cur.Driver == "macvlan":
		default:
			refuse("Docker's network br0 is of the kind %q, which MOS does not make. The plugin does not replace a network somebody set up by hand. Remove it (docker network rm br0) if you do not need it.", cur.Driver)
		}
		if cur != nil && p.from != nil {
			p.Subnet, p.Gateway, p.Range = p.from.IPAM.Subnet, p.from.IPAM.Gateway, p.from.IPAM.IPRange
		} else {
			if names, err := otherLAN(all); err != nil {
				return p, err
			} else if names != "" {
				refuse("Containers are still on MOS's network %s, the one of the card without the bridge. Save the Docker settings so that MOS makes the network br0 (it removes the old one, so set those containers to br0 afterwards), or remove them first.", names)
			}
			ipam, err := lanIPAM(all, "br0")
			if err != nil {
				refuse("%s", err)
				return p, nil
			}
			p.Subnet, p.Gateway, p.Range = ipam.Subnet, ipam.Gateway, ipam.IPRange
		}
		if p.Range == "" && s.On {
			// The range given at the first turning on.
			p.Range = s.Range
		}
		p.Example = exampleRange(p.Subnet)
		if rng != "" {
			if cur != nil && cur.onBr0() {
				refuse("The network is on br0 already, so its range is not changed. Use the way back first.")
			}
			r, err := checkRange(rng, p.Subnet)
			if err != nil {
				refuse("%s", err)
			}
			p.Range = r
		}
		if len(publishing) > 0 {
			refuse("These containers publish ports: %s. On MOS's network now that does nothing, on br0 it would take the port on the server too. Remove the ports in each container's settings on the Docker page (it is reached on its own address anyway), then try again.", strings.Join(publishing, ", "))
		}
		ipam := IPAMConfig{Subnet: p.Subnet, Gateway: p.Gateway, IPRange: p.Range}
		if p.from != nil {
			ipam.Aux = maps.Clone(p.from.IPAM.Aux)
		}
		// Docker must never give a container the server's own address.
		if server, ok := all["br0"].global4(); ok {
			for _, e := range p.eps {
				if e.IPv4 == server.Addr().String() {
					refuse("The container %s is set to %s, which is the server's own address. Give it another one in its settings on the Docker page.", e.Name, e.IPv4)
				}
			}
		}
		ipam.Aux = reserveServer(ipam.Aux, all, p.eps)
		p.to = br0Spec(ipam)
		if cur != nil && cur.onBr0() {
			p.to = *p.from
		}
		for _, c := range p.Containers {
			if c.Fixed && c.State != "running" {
				p.Notes = append(p.Notes, fmt.Sprintf("%s is not running and has the fixed address %s. Docker keeps it for nobody until it starts, so keep it out of Docker's range.", c.Name, c.Address))
			}
		}
		if len(p.Containers) > 0 && (cur == nil || !cur.onBr0()) {
			p.Notes = append(p.Notes, "Each container loses the network for a moment while it is moved; none is restarted. Docker is not restarted.",
				"On br0 each container has a hardware address of its own. Rules in your router that name the server's address for them have to be changed.")
		}
	case opBack:
		if cur != nil && !cur.onBr0() && !s.On {
			refuse("Docker's network br0 is not a bridge on br0, so there is nothing to take back.")
		}
		if cur == nil && !s.On {
			refuse("The plugin has not turned anything on.")
		}
		if err := p.wayBack(all, s); err != nil {
			refuse("%s", err)
		}
		if len(p.Containers) > 0 {
			p.Notes = append(p.Notes, "Each container loses the network for a moment while it is moved; none is restarted. Docker is not restarted.",
				"Afterwards the server and the containers no longer reach each other: that is how MOS's "+p.to.Driver+" network works.")
		}
	}
	p.Token = token(p)
	return p, nil
}

// keep fills the question before the person's own network is kept: the
// containers of the change that was stopped, and where each is now.
func (p *Plan) keep() error {
	j, err := readJournal()
	if err != nil {
		return err
	}
	if j == nil || j.Phase != "failed" || !j.Stopped {
		p.Refusals = []string{"\"Keep my network\" is only for a change that failed and was stopped because somebody has set up Docker's network br0 since. There is none."}
		return nil
	}
	cur, err := inspectNetwork("br0")
	if err != nil {
		p.Refusals = []string{err.Error() + ". Switch Docker on under Settings, Docker."}
		return nil
	}
	if cur == nil {
		p.Refusals = []string{"There is no Docker network br0 now, so there is none to keep. Make yours first, or press \"Try to restore\"."}
		return nil
	}
	p.from, p.to, p.Driver = specOf(cur), *specOf(cur), cur.Driver
	p.Subnet, p.Gateway, p.Range = p.to.IPAM.Subnet, p.to.IPAM.Gateway, p.to.IPAM.IPRange
	cons, err := containersOn("br0")
	if err != nil {
		return err
	}
	p.eps = endpoints(cons, "br0", cur.Driver)
	p.eps = append(p.eps, without(j.Endpoints, p.eps)...)
	var off []string
	for _, e := range p.eps {
		c, err := inspectContainer(e.ID)
		if errors.Is(err, errNotFound) {
			continue
		} else if err != nil {
			return err
		}
		row := PlanContainer{Name: c.name(), State: "on br0"}
		if a := c.NetworkSettings.Networks["br0"]; a != nil {
			row.Address = a.IP
			if a.IPAM != nil && a.IPAM.IPv4 != "" {
				row.Address, row.Fixed = a.IPAM.IPv4, true
			}
		} else {
			row.Address, row.Fixed, row.State = e.IPv4, e.IPv4 != "", "not on br0"
			off = append(off, row.Name)
		}
		p.Containers = append(p.Containers, row)
	}
	p.Notes = append(p.Notes, "Its guard stops, so nothing is put back after MOS restarts the network. The record of the failed change is closed, so it can no longer be taken back from here.")
	if len(off) > 0 {
		p.Notes = append(p.Notes, "Not on br0 now, and left so: "+strings.Join(off, ", ")+". Give them a network on the Docker page.")
	}
	p.Token = token(*p)
	return nil
}

// The names of the plugin's own reservation of the server's address.
var serverKeys = []string{"server", "lan-bridge-server"}

// reserve adds the server's address to the reserved ones, replacing none.
func reserve(aux map[string]string, address string) map[string]string {
	if slices.Contains(slices.Collect(maps.Values(aux)), address) {
		return aux
	}
	if aux == nil {
		aux = map[string]string{}
	}
	key := serverKeys[0]
	if _, ok := aux[key]; ok {
		key = serverKeys[1]
	}
	aux[key] = address
	return aux
}

// reserveServer reserves br0's present address in place of the one the plugin
// reserved before, unless a container is set to it.
func reserveServer(aux map[string]string, all map[string]Link, eps []Endpoint) map[string]string {
	server, ok := all["br0"].global4()
	if !ok {
		return aux
	}
	address := server.Addr().String()
	if slices.ContainsFunc(eps, func(e Endpoint) bool { return e.IPv4 == address }) {
		return aux
	}
	return reserve(aux, address)
}

// ourSpec reports whether s is the plugin's own network.
func ourSpec(s NetSpec) bool { return s.Driver == "bridge" && s.Labels["lan-bridge"] == "1" }

// otherLAN names MOS's networks on br0's cards that still have containers.
func otherLAN(all map[string]Link) (string, error) {
	members, err := br0Members()
	if err != nil {
		return "", err
	}
	var names []string
	for _, m := range members {
		n, err := inspectNetwork(m)
		if err != nil {
			return "", err
		}
		if n == nil || n.Driver != "ipvlan" && n.Driver != "macvlan" {
			continue
		}
		cons, err := containersOn(m)
		if err != nil {
			return "", err
		}
		if len(cons) > 0 {
			names = append(names, m)
		}
	}
	return strings.Join(names, ", "), nil
}

// wayBack is MOS's own network again, on br0. It needs br0 as MOS made it:
// Docker does not move a container from a network to one of another name once
// the first is gone, and makes a br0 of its own for a bridge network without one.
func (p *Plan) wayBack(all map[string]Link, s Settings) error {
	// MOS's network is back already: the containers go onto it as it is.
	if p.from != nil && p.from.Driver != "bridge" {
		p.to, p.Subnet, p.Gateway, p.Range = *p.from, p.from.IPAM.Subnet, p.from.IPAM.Gateway, p.from.IPAM.IPRange
		return nil
	}
	members, err := br0Members()
	if err != nil {
		return err
	}
	if ok, why := ready(all, members); !ok {
		return fmt.Errorf("No way back at the moment: %s. Set your card's Type to \"bridged\" again (Settings, Network Interfaces), or wait if MOS is just restarting the network, then use \"Way back\". To stay without the bridge: remove the containers on br0 on the Docker page and add them again with the network of your card", why)
	}
	const dev = "br0"
	var mos struct {
		Net struct {
			Mode string `json:"mode"`
		} `json:"docker_net"`
	}
	if err := readJSON(dockerPath, &mos); err != nil {
		return err
	}
	driver := mos.Net.Mode
	to := NetSpec{Name: dev}
	if o := s.Origin; o != nil {
		driver = o.Driver
		to.Internal, to.Attachable, to.IPAM = o.Internal, o.Attachable, o.IPAM
		to.Labels = maps.Clone(o.Labels)
		to.Options = map[string]string{}
		for k, v := range o.Options {
			to.Options[k] = v
		}
	}
	if driver != "macvlan" {
		driver = "ipvlan"
	}
	to.Driver = driver
	if to.Options == nil {
		to.Options = map[string]string{}
	}
	to.Options["parent"] = dev
	// The network as it is now counts, not as it was at the start.
	if p.from != nil {
		c := p.from.IPAM
		aux := maps.Clone(c.Aux)
		// The reservation the plugin added goes; one that was there before stays.
		for _, k := range serverKeys {
			if v, ok := aux[k]; ok && (s.Origin == nil || s.Origin.IPAM.Aux[k] != v) {
				delete(aux, k)
			}
		}
		to.IPAM = IPAMConfig{Subnet: c.Subnet, Gateway: c.Gateway, IPRange: c.IPRange, Aux: aux}
	}
	if to.IPAM.Subnet == "" {
		if to.IPAM, err = lanIPAM(all, dev); err != nil {
			return err
		}
	}
	p.to, p.Subnet, p.Gateway, p.Range = to, to.IPAM.Subnet, to.IPAM.Gateway, to.IPAM.IPRange
	return nil
}
