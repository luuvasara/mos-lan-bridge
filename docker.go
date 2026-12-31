// The Docker Engine API over its socket. https://docs.docker.com/reference/api/engine/
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

var errNotFound = errors.New("not found")

func api(method, path string, in, out any) error {
	client := http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", dockerSock)
		},
	}}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, "http://docker"+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("Docker does not answer: %w", err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 32<<20))
	if err != nil {
		return err
	}
	if res.StatusCode >= 300 {
		var m struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(b, &m) != nil || m.Message == "" {
			m.Message = strings.TrimSpace(string(b))
		}
		if res.StatusCode == http.StatusNotFound {
			return fmt.Errorf("%s: %w", m.Message, errNotFound)
		}
		return errors.New(m.Message)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

type IPAMConfig struct {
	Subnet  string            `json:"Subnet,omitempty"`
	Gateway string            `json:"Gateway,omitempty"`
	IPRange string            `json:"IPRange,omitempty"`
	Aux     map[string]string `json:"AuxiliaryAddresses,omitempty"`
}

type Network struct {
	ID         string            `json:"Id"`
	Name       string            `json:"Name"`
	Driver     string            `json:"Driver"`
	EnableIPv6 bool              `json:"EnableIPv6"`
	Internal   bool              `json:"Internal"`
	Attachable bool              `json:"Attachable"`
	Options    map[string]string `json:"Options"`
	Labels     map[string]string `json:"Labels"`
	IPAM       struct {
		Config []IPAMConfig `json:"Config"`
	} `json:"IPAM"`
}

// onBr0 reports whether n is Docker's bridge driver on the server's br0.
func (n *Network) onBr0() bool {
	return n != nil && n.Driver == "bridge" && n.Options["com.docker.network.bridge.name"] == "br0"
}

// inspectNetwork returns nil when there is no such network.
func inspectNetwork(name string) (*Network, error) {
	var n Network
	err := api("GET", "/networks/"+url.PathEscape(name), nil, &n)
	if errors.Is(err, errNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// The API also finds a network by the start of its ID.
	if n.Name != name {
		return nil, nil
	}
	return &n, nil
}

// EndpointIPAM holds the addresses that were asked for, not those Docker chose.
type EndpointIPAM struct {
	IPv4 string   `json:"IPv4Address,omitempty"`
	IPv6 string   `json:"IPv6Address,omitempty"`
	LL   []string `json:"LinkLocalIPs,omitempty"`
}

// Attachment is one network of a container, as inspect gives it.
type Attachment struct {
	IPAM       *EndpointIPAM     `json:"IPAMConfig"`
	Links      []string          `json:"Links"`
	Aliases    []string          `json:"Aliases"`
	DriverOpts map[string]string `json:"DriverOpts"`
	Mac        string            `json:"MacAddress"`
	IP         string            `json:"IPAddress"`
	IPv6       string            `json:"GlobalIPv6Address"`
	GwPriority int               `json:"GwPriority"`
}

type Container struct {
	ID    string `json:"Id"`
	Name  string `json:"Name"`
	State struct {
		Status  string `json:"Status"`
		Running bool   `json:"Running"`
		Pid     int    `json:"Pid"`
	} `json:"State"`
	HostConfig struct {
		NetworkMode     string                     `json:"NetworkMode"`
		PortBindings    map[string]json.RawMessage `json:"PortBindings"`
		PublishAllPorts bool                       `json:"PublishAllPorts"`
	} `json:"HostConfig"`
	NetworkSettings struct {
		Networks map[string]*Attachment `json:"Networks"`
	} `json:"NetworkSettings"`
}

func (c Container) name() string { return strings.TrimPrefix(c.Name, "/") }

func (c Container) publishes() bool {
	return len(c.HostConfig.PortBindings) > 0 || c.HostConfig.PublishAllPorts
}

func inspectContainer(id string) (Container, error) {
	var c Container
	err := api("GET", "/containers/"+url.PathEscape(id)+"/json", nil, &c)
	return c, err
}

// containersOn returns every container of the network, stopped ones too.
func containersOn(network string) ([]Container, error) {
	var list []struct {
		ID string `json:"Id"`
	}
	filter, err := json.Marshal(map[string][]string{"network": {network}})
	if err != nil {
		return nil, err
	}
	if err := api("GET", "/containers/json?all=true&filters="+url.QueryEscape(string(filter)), nil, &list); err != nil {
		return nil, err
	}
	var out []Container
	for _, l := range list {
		c, err := inspectContainer(l.ID)
		if errors.Is(err, errNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if c.NetworkSettings.Networks[network] != nil {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b Container) int { return strings.Compare(a.name(), b.name()) })
	return out, nil
}

// Endpoint is what a container had on the network, enough to give it back.
type Endpoint struct {
	ID      string            `json:"id"`
	Name    string            `json:"name"`
	IPv4    string            `json:"ipv4,omitempty"`
	IPv6    string            `json:"ipv6,omitempty"`
	LL      []string          `json:"link_local,omitempty"`
	Links   []string          `json:"links,omitempty"`
	Aliases []string          `json:"aliases,omitempty"`
	Options map[string]string `json:"options,omitempty"`
	Mac     string            `json:"mac,omitempty"`
	Gw      int               `json:"gateway_priority,omitempty"`
	// Others are the networks it had beside this one.
	Others []string `json:"other_networks,omitempty"`
}

// moved reports whether c is off network and has got another one since e was
// noted: somebody put it elsewhere, so it is not given this one back.
func moved(c Container, e Endpoint, network string) bool {
	if c.NetworkSettings.Networks[network] != nil {
		return false
	}
	for name := range c.NetworkSettings.Networks {
		if !slices.Contains(e.Others, name) {
			return true
		}
	}
	return false
}

// endpoint reads what c has on the network. keepMac: the container has a
// hardware address of its own there (macvlan, bridge), so it can keep it.
func endpoint(c Container, network string, keepMac bool) Endpoint {
	a := c.NetworkSettings.Networks[network]
	e := Endpoint{ID: c.ID, Name: c.name(), Links: a.Links, Options: a.DriverOpts, Gw: a.GwPriority}
	if a.IPAM != nil {
		e.IPv4, e.IPv6, e.LL = a.IPAM.IPv4, a.IPAM.IPv6, a.IPAM.LL
	}
	for _, alias := range a.Aliases {
		// Older Docker adds the start of the container's ID by itself.
		if alias != c.ID[:min(12, len(c.ID))] {
			e.Aliases = append(e.Aliases, alias)
		}
	}
	if keepMac {
		e.Mac = a.Mac
	}
	for name := range c.NetworkSettings.Networks {
		if name != network {
			e.Others = append(e.Others, name)
		}
	}
	slices.Sort(e.Others)
	return e
}

func connect(network string, e Endpoint) error {
	cfg := map[string]any{"Links": e.Links, "Aliases": e.Aliases, "DriverOpts": e.Options, "GwPriority": e.Gw}
	if e.IPv4 != "" || e.IPv6 != "" || len(e.LL) > 0 {
		cfg["IPAMConfig"] = EndpointIPAM{e.IPv4, e.IPv6, e.LL}
	}
	if e.Mac != "" {
		cfg["MacAddress"] = e.Mac
	}
	return api("POST", "/networks/"+url.PathEscape(network)+"/connect", map[string]any{"Container": e.ID, "EndpointConfig": cfg}, nil)
}

func disconnect(network, id string) error {
	return api("POST", "/networks/"+url.PathEscape(network)+"/disconnect", map[string]any{"Container": id, "Force": false}, nil)
}

func removeNetwork(name string) error {
	return api("DELETE", "/networks/"+url.PathEscape(name), nil, nil)
}
