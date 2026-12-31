package main

import (
	"encoding/json"
	"os"
	"testing"
)

// With LB_DATA=folder the program's answers on the stand-in server, with made-up
// names, are written there for the pictures of the page. Else it is skipped.
func TestData(t *testing.T) {
	dir := os.Getenv("LB_DATA")
	if dir == "" {
		t.Skip("only for the pictures")
	}
	dump := func(name string, v any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir+"/"+name+".json", b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f := newFake(t)
	f.add("reverse-proxy", "br0", "192.168.1.50", true)
	f.add("dns", "br0", "192.168.1.53", true)
	f.add("home-automation", "br0", "", true)
	f.add("backup", "br0", "", false)
	dump("before", status())
	p, err := plan(opOn, "")
	if err != nil {
		t.Fatal(err)
	}
	dump("plan-on", p)
	turnOn(t, "192.168.1.192/27")
	f.link("vnet0", fakeLink{kind: "tun", master: "br0"})
	f.vms["debian"] = [2]string{"vnet0", "52:54:00:00:00:07"}
	ensureDaemon = func() error { return nil }
	f.rebuild()
	if err := pass("the kernel's report of a change"); err != nil {
		t.Fatal(err)
	}
	on := status()
	on.Guard, on.IPv6 = true, true
	dump("on", on)
	p, err = plan(opBack, "")
	if err != nil {
		t.Fatal(err)
	}
	dump("plan-back", p)

	g := newFake(t)
	write(t, networkPath, `{"interfaces":[{"name":"eth0","type":"ethernet"}]}`)
	g.links["eth0"].master, g.routeOn = "", "eth0"
	delete(g.links, "br0")
	delete(g.nets, "br0")
	dump("nobridge", status())

	h := newFake(t)
	h.add("reverse-proxy", "br0", "192.168.1.50", true)
	h.fail["connect br0 reverse-proxy"] = os.ErrDeadlineExceeded
	p, err = plan(opOn, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := begin(opOn, p.Token, ""); err == nil {
		t.Fatal("control: the change did not fail")
	}
	dump("failed", status())

	// A change that could not be taken back, then a network made by hand.
	k := newFake(t)
	k.add("reverse-proxy", "br0", "192.168.1.50", true)
	k.add("dns", "br0", "192.168.1.53", true)
	k.fail["connect br0 reverse-proxy"], k.fail["create ipvlan"] = os.ErrDeadlineExceeded, os.ErrDeadlineExceeded
	p, err = plan(opOn, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := begin(opOn, p.Token, ""); err == nil {
		t.Fatal("control: the change did not fail")
	}
	delete(k.fail, "create ipvlan")
	k.nets["br0"] = &fakeNet{id: "user", driver: "macvlan", options: map[string]string{"parent": "br0"}, ipam: []IPAMConfig{{Subnet: "192.168.1.0/24", Gateway: "192.168.1.1"}}}
	k.attach(k.con("reverse-proxy"), "br0", &Attachment{IP: "192.168.1.50"})
	if ok, _ := autoRestore(); ok {
		t.Fatal("control: restored over it")
	}
	dump("stopped", status())
	p, err = plan(opKeep, "")
	if err != nil || len(p.Refusals) > 0 {
		t.Fatal(err, p.Refusals)
	}
	dump("plan-keep", p)
}
