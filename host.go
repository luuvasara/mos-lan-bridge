// What the server is: its links, MOS's network settings, and why the plugin
// would refuse or step aside.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Link is one entry of "ip -j -d addr show": the server's, or a container's.
type Link struct {
	Index    int    `json:"ifindex"`
	Name     string `json:"ifname"`
	PeerIdx  int    `json:"link_index"`
	Master   string `json:"master"`
	Address  string `json:"address"`
	LinkInfo struct {
		Kind      string `json:"info_kind"`
		SlaveData struct {
			Hairpin bool `json:"hairpin"`
		} `json:"info_slave_data"`
	} `json:"linkinfo"`
	Addrs []struct {
		Family string `json:"family"`
		Local  string `json:"local"`
		Prefix int    `json:"prefixlen"`
		Scope  string `json:"scope"`
	} `json:"addr_info"`
}

// guestKind reports whether the link can be the port of a container or a VM.
func (l Link) guestKind() bool { return l.LinkInfo.Kind == "veth" || l.LinkInfo.Kind == "tun" }

func (l Link) global4() (netip.Prefix, bool) {
	for _, a := range l.Addrs {
		if a.Family == "inet" && a.Scope == "global" {
			if ip, err := netip.ParseAddr(a.Local); err == nil {
				return netip.PrefixFrom(ip, a.Prefix), true
			}
		}
	}
	return netip.Prefix{}, false
}

func parseLinks(out string) (map[string]Link, error) {
	var list []Link
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return nil, fmt.Errorf("the list of network links cannot be read: %w", err)
	}
	m := map[string]Link{}
	for _, l := range list {
		m[l.Name] = l
	}
	return m, nil
}

func links() (map[string]Link, error) {
	out, err := command("ip", "-j", "-d", "addr", "show")
	if err != nil {
		return nil, err
	}
	return parseLinks(out)
}

func membersPath() string { return filepath.Join(configDir, "members.json") }

// br0Members are the cards MOS's network settings put into br0; none when br0
// is not an enabled bridge there. When the file cannot be read as a whole, the
// last good reading counts (rememberMembers keeps it).
func br0Members() ([]string, error) {
	var file *struct {
		Interfaces []struct {
			Name    string   `json:"name"`
			Type    string   `json:"type"`
			Status  string   `json:"status"`
			Members []string `json:"interfaces"`
		} `json:"interfaces"`
	}
	err := readJSON(networkPath, &file)
	var last []string
	lerr := readJSON(membersPath(), &last)
	if err != nil || file == nil || file.Interfaces == nil {
		if lerr == nil && len(last) > 0 {
			return last, nil
		}
		return nil, err
	}
	var members []string
	for _, i := range file.Interfaces {
		if i.Name == "br0" && i.Type == "bridge" && i.Status != "disabled" {
			members = i.Members
		}
	}
	return members, nil
}

// rememberMembers keeps the reading on the boot stick, when it changed.
func rememberMembers(members []string) error {
	var last []string
	if err := readJSON(membersPath(), &last); err == nil && slices.Equal(members, last) {
		return nil
	}
	return writeJSON(membersPath(), members)
}

// defaultRoute is the server's IPv4 way out: its router and the card.
func defaultRoute() (gateway, dev string, err error) {
	out, err := command("ip", "-j", "-4", "route", "show", "default")
	if err != nil {
		return "", "", err
	}
	var routes []struct {
		Gateway string `json:"gateway"`
		Dev     string `json:"dev"`
	}
	if err := json.Unmarshal([]byte(out), &routes); err != nil {
		return "", "", fmt.Errorf("the routes cannot be read: %w", err)
	}
	for _, r := range routes {
		if r.Gateway != "" {
			return r.Gateway, r.Dev, nil
		}
	}
	return "", "", nil
}

// ready says whether br0 stands with its card, and if not, what is missing.
func ready(all map[string]Link, members []string) (bool, string) {
	br, ok := all["br0"]
	switch {
	case !ok || br.LinkInfo.Kind != "bridge":
		return false, "there is no bridge br0"
	case len(members) == 0:
		return false, "MOS's network settings have no enabled bridge br0"
	}
	for _, m := range members {
		if all[m].Master != "br0" {
			return false, "br0 does not hold the network card " + m + " at the moment"
		}
	}
	return true, ""
}

// pin keeps br0's hardware address the card's. A bridge takes the lowest of its
// ports, so a container starting on br0 could change the server's address.
func pin(all map[string]Link, members []string) error {
	if len(members) != 1 {
		return nil
	}
	card, ok := all[members[0]]
	if !ok || all["br0"].Name == "" {
		return errors.New("br0 or its card is not there")
	}
	// 3: set on purpose, by MOS's settings or by us before.
	b, err := os.ReadFile(filepath.Join(sysNet, "br0", "addr_assign_type"))
	if err == nil && strings.TrimSpace(string(b)) == "3" {
		return nil
	}
	_, err = command("ip", "link", "set", "dev", "br0", "address", card.Address)
	return err
}

// aside says why this plugin does nothing on this MOS.
func aside() string {
	core := false
	if _, err := os.Stat(coreCheck); err == nil {
		core = true
	}
	for _, p := range []string{mosStart, dockerPath} {
		if b, err := os.ReadFile(p); err == nil && strings.Contains(string(b), "move_to_br0") {
			core = true
		}
	}
	if core {
		return "This MOS already does this by itself: on a server with br0 it makes the container network a bridge on br0 (setting docker_net.move_to_br0). The plugin steps aside and changes nothing. Use the Docker settings page of MOS, and uninstall LAN Bridge when you like."
	}
	return ""
}

const shimID = "docker-shim"

// shim says why the shim plugin stands in the way, "" when it does not.
func shim(all map[string]Link) string {
	var found []string
	_, err := os.Stat(filepath.Join(pluginsDir, shimID))
	if err == nil {
		found = append(found, "the plugin \"Docker Local Host Access\" (docker-shim) is installed")
	} else if !errors.Is(err, fs.ErrNotExist) {
		found = append(found, "it cannot be seen whether the docker-shim plugin is installed: "+err.Error())
	}
	for name := range all {
		if strings.HasPrefix(name, "shim-") {
			found = append(found, "its interface "+name+" is there")
		}
	}
	if len(found) == 0 {
		return ""
	}
	slices.Sort(found)
	return strings.ToUpper(found[0][:1]) + found[0][1:] + map[bool]string{true: ", and " + strings.Join(found[1:], ", ")}[len(found) > 1] +
		". Both plugins set up the server's way to its containers. With both at once the server can lose its connection to the network. Two ways out: uninstall it in MOS under Plugins (its job, server and containers reaching each other, is done by LAN Bridge), then restart the server if a shim interface stays; or keep it and uninstall LAN Bridge."
}

func dockerUsesNftables() bool {
	var mos struct {
		Options string `json:"docker_options"`
	}
	if readJSON(dockerPath, &mos) == nil && strings.Contains(strings.ReplaceAll(mos.Options, " ", "="), "firewall-backend=nftables") {
		return true
	}
	var d struct {
		Backend string `json:"firewall-backend"`
	}
	return readJSON(daemonPath, &d) == nil && d.Backend == "nftables"
}

// How to bridge the card, for a server that has no br0.
const bridgeSteps = "br0 is MOS's own bridge and the plugin does not make it by itself. To turn it on: 1. On the Docker page stop the containers that are on the network of your card (ex. eth0), and stop VMs that use the card directly (macvtap): a card in use cannot be put into a bridge. 2. Settings, Network Interfaces: set the Type of your card to \"bridged\", apply and confirm. The server's connection is away for a moment. 3. Save the Docker settings (or restart the server): MOS then makes the container network br0 and removes the one of the card, so set your containers' network to br0 on the Docker page. 4. Come back here."

// hostRefusals are the reasons of the server itself not to turn the network on.
func hostRefusals(all map[string]Link) (refusals []string, bridged bool) {
	members, err := br0Members()
	if err != nil {
		return []string{err.Error()}, false
	}
	if br, ok := all["br0"]; len(members) == 0 || !ok || br.LinkInfo.Kind != "bridge" {
		return []string{"The network card is not in a bridge br0. " + bridgeSteps}, false
	}
	add := func(format string, a ...any) { refusals = append(refusals, fmt.Sprintf(format, a...)) }
	if ok, why := ready(all, members); !ok {
		add("%s. Check the card under Settings, Network Interfaces.", strings.ToUpper(why[:1])+why[1:])
	}
	if len(members) > 1 {
		add("br0 holds more than one card (%s). This is untested with this plugin, so it does not turn on: traffic and hardware addresses of two cards in one bridge were never tried.", strings.Join(members, ", "))
	}
	for _, m := range members {
		switch kind := all[m].LinkInfo.Kind; {
		case kind == "vlan":
			add("br0 is built on a VLAN (%s). This is untested and was seen once to leave br0 down, so the plugin does not turn on.", m)
		case kind == "bond":
			add("br0 is built on a bond (%s). Bonds are untested with this plugin, so it does not turn on.", m)
		}
		if _, err := os.Stat(filepath.Join(sysNet, m, "wireless")); err == nil {
			add("%s is a WiFi card. A bridge does not work over ordinary WiFi; keep MOS's ipvlan network.", m)
		}
	}
	for name, l := range all {
		if slices.Contains(members, name) {
			continue
		}
		if _, err := os.Stat(filepath.Join(sysNet, name, "device")); err != nil {
			continue
		}
		if _, ok := l.global4(); ok || l.Master == "br0" {
			add("The server uses a second network card (%s). Two cards are untested with this plugin, so it does not turn on.", name)
		}
	}
	if s := shim(all); s != "" {
		add("%s", s)
	}
	if dockerUsesNftables() {
		add("Docker is set to its nftables firewall (firewall-backend=nftables). The bridge settings were only tested with Docker's default, iptables, so the plugin does not turn on.")
	}
	_, dev, err := defaultRoute()
	if err != nil {
		add("%s", err)
	} else if dev != "br0" {
		add("The server's way to the router (IPv4) is not on br0, so there is no network to give the containers. Give br0 an address and gateway, or DHCP, under Settings, Network Interfaces.")
	} else if _, ok := all["br0"].global4(); !ok {
		add("br0 has no IPv4 address.")
	}
	slices.Sort(refusals)
	return refusals, true
}
