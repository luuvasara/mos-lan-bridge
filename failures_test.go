// Failure paths, each as a test.
package main

import (
	"errors"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// vanish is something removing Docker's network with its containers on it.
func (f *fake) vanish() {
	for _, c := range f.cons {
		f.detach(c, "br0")
	}
	delete(f.nets, "br0")
}

func two(t *testing.T) *fake {
	t.Helper()
	f := newFake(t)
	f.add("web", "br0", "192.168.1.50", true)
	f.add("db", "br0", "192.168.1.51", true)
	return f
}

func looks(t *testing.T) {
	t.Helper()
	if err := pass("test"); err != nil {
		t.Fatal(err)
	}
}

func onAll(t *testing.T, f *fake, names ...string) {
	t.Helper()
	for _, n := range names {
		f.on(t, n, "br0")
	}
}

func TestNoticeNamesOnlyWhatGotTheNetwork(t *testing.T) {
	f := two(t)
	turnOn(t, "")
	looks(t)
	f.vanish()
	looks(t)
	later(time.Minute)
	f.fail["connect br0 db"] = errors.New("boom")
	if err := pass("test"); err == nil {
		t.Fatal("control: it did not fail")
	}
	state, _ := readState()
	if slices.Contains(state.Last.What, "container db") || !slices.Contains(state.Last.What, "container web") {
		t.Fatal(state.Last.What)
	}
	if !strings.Contains(strings.Join(f.told, " "), "1 of 2 containers") {
		t.Fatal(f.told)
	}
}

// A change that could not be taken back keeps its record until it is restored.
func TestFailedChangeIsKeptAndRestored(t *testing.T) {
	f := two(t)
	f.fail["connect br0 web"] = errors.New("boom1")
	f.fail["create ipvlan"] = errors.New("boom2")
	p, _ := plan(opOn, "")
	if err := begin(opOn, p.Token, ""); err == nil {
		t.Fatal("control: the move did not fail")
	}
	s := status()
	if s.Change.Phase != "failed" || s.On || s.Busy {
		t.Fatalf("%+v", s.Change)
	}
	p, _ = plan(opOn, "")
	if !strings.Contains(strings.Join(p.Refusals, " "), "Try to restore") {
		t.Fatal(p.Refusals)
	}
	if err := begin(opOn, p.Token, ""); err == nil {
		t.Fatal("a new change was taken")
	}
	// A try that fails the same way is not told again.
	told := len(f.told)
	f.fail["create ipvlan"] = errors.New("boom2")
	if ok, err := autoRestore(); ok || err == nil {
		t.Fatal("control: the try did not fail", err)
	}
	if ok, err := autoRestore(); ok || err != nil {
		t.Fatal("tried again at once", ok, err)
	}
	if j, _ := os.ReadFile(journalPath()); len(f.told) != told || !strings.Contains(string(j), `"db"`) {
		t.Fatal(f.told, string(j))
	}
	later(time.Hour)
	if ok, err := autoRestore(); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if f.nets["br0"].driver != "ipvlan" {
		t.Fatal(f.nets["br0"])
	}
	onAll(t, f, "web", "db")
}

func TestUninstallRestoresFirst(t *testing.T) {
	f := two(t)
	f.fail["connect br0 web"] = errors.New("boom1")
	f.fail["create ipvlan"] = errors.New("boom2")
	p, _ := plan(opOn, "")
	_ = begin(opOn, p.Token, "")
	if err := uninstall(); err != nil {
		t.Fatal(err)
	}
	onAll(t, f, "web", "db")
}

// Killed while the notification is sent: the change is done and noted so.
func TestCutDuringNotification(t *testing.T) {
	for _, op := range []string{opOn, opBack} {
		t.Run(op, func(t *testing.T) {
			f := newFake(t)
			f.add("web", "br0", "192.168.1.50", true)
			if op == opBack {
				turnOn(t, "")
			}
			old := command
			command = func(name string, args ...string) (string, error) {
				if name == "notify" {
					panic("killed")
				}
				return old(name, args...)
			}
			p, _ := plan(op, "")
			func() {
				defer func() { _ = recover() }()
				_ = begin(op, p.Token, "")
			}()
			command = old
			recoverCutOff()
			j, _ := readJournal()
			s, _ := readSettings()
			if j.Phase != "done" || s.On != (op == opOn) || (f.nets["br0"].driver == "bridge") != (op == opOn) {
				t.Fatal(j.Phase, s.On, f.nets["br0"].driver)
			}
		})
	}
}

// Nothing can be written any more: one notification, not one at each look.
func TestNoWritesIsToldOnce(t *testing.T) {
	f := newFake(t)
	f.add("web", "br0", "192.168.1.50", true)
	p, _ := plan(opOn, "")
	if _, err := prepare(opOn, p.Token, ""); err != nil {
		t.Fatal(err)
	}
	old := createTemp
	t.Cleanup(func() { createTemp = old })
	n := 0
	createTemp = func(dir, pattern string) (*os.File, error) {
		n++
		return nil, &os.PathError{Op: "open", Path: dir + "/" + pattern + strconv.Itoa(n), Err: syscall.EROFS}
	}
	f.told = nil
	first := writeJSON(settingsPath(), 1)
	second := writeJSON(settingsPath(), 1)
	for range 3 {
		recoverCutOff()
	}
	if first == nil || first.Error() != second.Error() {
		t.Fatal("the same fault reads differently:", first, second)
	}
	if len(f.told) != 1 {
		t.Fatal(f.told)
	}
}

func TestShimInstalledLater(t *testing.T) {
	f := newFake(t)
	f.add("web", "br0", "192.168.1.50", true)
	turnOn(t, "")
	looks(t)
	write(t, pluginsDir+"/docker-shim/template.json", "{}")
	f.told = nil
	looks(t)
	looks(t)
	if len(f.told) != 1 || !strings.Contains(f.told[0], "Two ways out") {
		t.Fatal(f.told)
	}
	if s := status(); !strings.Contains(s.Shim, "Two ways out") {
		t.Fatal(s.Shim)
	}
	f.vanish()
	looks(t)
	later(time.Minute)
	looks(t)
	if f.nets["br0"] != nil {
		t.Fatal("made again beside the shim")
	}
}

func TestServersAddressIsRefused(t *testing.T) {
	f := newFake(t)
	f.add("web", "br0", "192.168.1.10", true)
	p, _ := plan(opOn, "")
	if !strings.Contains(strings.Join(p.Refusals, " "), "server's own address") {
		t.Fatal(p.Refusals)
	}
}

func TestWayBackWhileTheNetworkIsGone(t *testing.T) {
	for name, do := range map[string]func() error{
		"way back": func() error {
			p, err := plan(opBack, "")
			if err != nil {
				return err
			}
			return begin(opBack, p.Token, "")
		},
		"uninstall": uninstall,
	} {
		t.Run(name, func(t *testing.T) {
			f := two(t)
			turnOn(t, "")
			looks(t)
			f.vanish()
			if err := do(); err != nil {
				t.Fatal(err)
			}
			if f.nets["br0"] == nil || f.nets["br0"].driver != "ipvlan" {
				t.Fatal(f.nets["br0"])
			}
			onAll(t, f, "web", "db")
		})
	}
}

// MOS's own network is back with one new container: moving takes the others too.
func TestMOSNetworkBackWithContainers(t *testing.T) {
	for _, op := range []string{opOn, opBack} {
		t.Run(op, func(t *testing.T) {
			f := two(t)
			turnOn(t, "192.168.1.192/27")
			looks(t)
			f.vanish()
			f.nets["br0"] = &fakeNet{id: "x", driver: "ipvlan", options: map[string]string{"parent": "br0"}, ipam: []IPAMConfig{{Subnet: "192.168.1.0/24", Gateway: "192.168.1.1"}}}
			f.add("new", "br0", "", true)
			looks(t)
			later(time.Minute)
			if err := pass("test"); err == nil {
				t.Fatal("control: nothing said")
			}
			p, err := plan(op, "")
			if err != nil || len(p.Refusals) != 0 || len(p.Containers) != 3 {
				t.Fatal(err, p.Refusals, p.Containers)
			}
			if err := begin(op, p.Token, ""); err != nil {
				t.Fatal(err)
			}
			onAll(t, f, "web", "db", "new")
			s, _ := readSettings()
			if s.On != (op == opOn) || op == opOn && f.nets["br0"].ipam[0].IPRange != "192.168.1.192/27" {
				t.Fatal(s, f.nets["br0"])
			}
		})
	}
}

// MOS copies a settings.json of the plugin's source over one of that name at an
// install, and the record may be lost: the network's label still says it is ours.
func TestRecordOverwrittenOrLost(t *testing.T) {
	for name, do := range map[string]func(){
		"a settings.json beside it": func() { _ = os.WriteFile(configDir+"/settings.json", []byte(`{"on":false}`), 0o644) },
		"the record lost":           func() { _ = os.Remove(configDir + "/kept.json") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.add("web", "br0", "192.168.1.50", true)
			turnOn(t, "")
			looks(t)
			do()
			if s := status(); !s.On {
				t.Fatal("not on")
			}
			f.rebuild()
			looks(t)
			if f.links["vethweb"].master != "br0" {
				t.Fatal("nothing guards")
			}
			do()
			if err := uninstall(); err != nil || f.nets["br0"].driver != "ipvlan" {
				t.Fatal(err, f.nets["br0"].driver)
			}
			f.on(t, "web", "br0")
		})
	}
}

func TestNetworkMadeAgainReservesTheServersPresentAddress(t *testing.T) {
	f := newFake(t)
	f.add("web", "br0", "192.168.1.50", true)
	turnOn(t, "")
	looks(t)
	f.links["br0"].address = "192.168.1.11/24"
	f.vanish()
	looks(t)
	later(time.Minute)
	looks(t)
	if got := f.nets["br0"].ipam[0].Aux; len(got) != 1 || got["server"] != "192.168.1.11" {
		t.Fatal(got)
	}
}

// A container somebody moved to another network is not given br0 back.
func TestMovedContainerIsLeftWhereItIs(t *testing.T) {
	f := two(t)
	turnOn(t, "")
	looks(t)
	f.vanish()
	looks(t)
	later(time.Minute)
	f.fail["connect br0 db"] = errors.New("boom")
	_ = pass("test")
	f.nets["other"] = &fakeNet{id: "o", driver: "bridge", ipam: []IPAMConfig{{Subnet: "10.9.0.0/24"}}}
	f.attach(f.con("db"), "other", &Attachment{})
	f.calls = nil
	later(time.Hour)
	looks(t)
	if len(f.calls) != 0 || f.con("db").nets["br0"] != nil {
		t.Fatal(f.calls)
	}
	s := status()
	if len(s.Errors) != 0 || slices.ContainsFunc(s.Members, func(m Member) bool { return m.Name == "db" }) {
		t.Fatal(s.Errors, s.Members)
	}
}

// failedMove leaves a change that could not be taken back.
func failedMove(t *testing.T) *fake {
	t.Helper()
	f := two(t)
	f.fail["connect br0 web"] = errors.New("boom1")
	f.fail["create ipvlan"] = errors.New("boom2")
	p, _ := plan(opOn, "")
	_ = begin(opOn, p.Token, "")
	if j, err := readJournal(); err != nil || j.Phase != "failed" {
		t.Fatal("control: the change did not fail", err)
	}
	return f
}

func TestRestoreLeavesAContainerThatWasMoved(t *testing.T) {
	f := failedMove(t)
	f.nets["br0"] = &fakeNet{id: "user", driver: "ipvlan", options: map[string]string{"parent": "br0"}, ipam: []IPAMConfig{{Subnet: "192.168.1.0/24", Gateway: "192.168.1.1"}}}
	f.nets["other"] = &fakeNet{id: "o", driver: "bridge", ipam: []IPAMConfig{{Subnet: "10.9.0.0/24"}}}
	f.attach(f.con("db"), "other", &Attachment{})
	if ok, err := autoRestore(); !ok || err != nil {
		t.Fatal(ok, err)
	}
	f.on(t, "web", "br0")
	if f.con("db").nets["br0"] != nil {
		t.Fatal("given br0 again")
	}
}

func TestANetworkSetUpByHandStays(t *testing.T) {
	f := failedMove(t)
	f.nets["br0"] = &fakeNet{id: "user", driver: "macvlan", options: map[string]string{"parent": "br0"}, ipam: []IPAMConfig{{Subnet: "192.168.1.0/24", Gateway: "192.168.1.1"}}}
	f.attach(f.con("web"), "br0", &Attachment{})
	f.calls, f.told = nil, nil
	for range 3 {
		if ok, _ := autoRestore(); ok {
			t.Fatal("restored over it")
		}
		later(time.Hour)
		retryAt = time.Time{}
	}
	if len(f.calls) != 0 || f.nets["br0"].id != "user" {
		t.Fatal(f.calls)
	}
	if len(f.told) != 1 || !strings.Contains(f.told[0], "set it up since") || strings.Contains(f.told[0], "tries again by itself") {
		t.Fatal(f.told)
	}
	// Removed by hand, then asked for: back to before.
	f.detach(f.con("web"), "br0")
	delete(f.nets, "br0")
	if err := begin(opOn, "", ""); err == nil {
		t.Fatal("a new change was taken")
	}
	if err := startCheck(); err != nil {
		t.Fatal(err)
	}
	if f.nets["br0"] == nil || f.nets["br0"].driver != "ipvlan" {
		t.Fatal(f.nets["br0"])
	}
	onAll(t, f, "web", "db")
}

func TestTriesAreSpacedAndToldByKind(t *testing.T) {
	f := two(t)
	turnOn(t, "")
	looks(t)
	f.vanish()
	looks(t)
	start := time.Now().Add(time.Minute)
	at := func(d time.Duration) { now = func() time.Time { return start.Add(d) } }
	tries := func(d time.Duration, fault string) int {
		t.Helper()
		at(d)
		f.calls = nil
		f.fail["connect br0 db"] = errors.New(fault)
		_ = pass("test")
		delete(f.fail, "connect br0 db")
		return len(slices.DeleteFunc(f.calls, func(c string) bool { return c != "connect br0 db" }))
	}
	f.told = nil
	var got []int
	for i, s := range []int{0, 1, 6, 15, 22, 70, 90, 300, 400, 700} {
		got = append(got, tries(time.Duration(s)*time.Second, "boom veth"+strconv.Itoa(i)))
	}
	if want := []int{1, 0, 1, 0, 1, 0, 1, 0, 1, 1}; !slices.Equal(got, want) {
		t.Fatal(got)
	}
	told := func() (n int) {
		for _, m := range f.told {
			if strings.Contains(m, "container db did not get") {
				n++
			}
		}
		return n
	}
	if told() != 1 {
		t.Fatal(f.told)
	}
	if tries(time.Hour, "Address already in use") != 1 || told() != 2 {
		t.Fatal(f.told)
	}
	// Asked for on the page: tried at once.
	f.calls = nil
	if err := startCheck(); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(f.calls, "connect br0 db") {
		t.Fatal(f.calls)
	}
}

func TestBrokenRecordFallsBackToTheLabel(t *testing.T) {
	for _, text := range []string{"", "{garbage", `{"on":"yes"}`} {
		f := two(t)
		turnOn(t, "192.168.1.192/27")
		looks(t)
		write(t, settingsPath(), text)
		f.told = nil
		if err := start(); err != nil {
			t.Fatal(err)
		}
		looks(t)
		looks(t)
		s, err := readSettings()
		if err != nil || !s.On || s.Range != "192.168.1.192/27" || len(f.told) != 1 {
			t.Fatal(text, s, err, f.told)
		}
		// Before Docker is up, the noted network counts.
		write(t, settingsPath(), text)
		f.down = true
		if s, err := readSettings(); err != nil || !s.On {
			t.Fatal(s, err)
		}
	}
}

func TestUninstallGivesStepsThatNeedNoPlugin(t *testing.T) {
	f := failedMove(t)
	f.fail["create ipvlan"] = errors.New("boom3")
	err := uninstall()
	if err == nil {
		t.Fatal("control: it did not fail")
	}
	msg := err.Error()
	for _, want := range []string{"docker network connect --ip 192.168.1.50 br0 web", "docker network connect --ip 192.168.1.51 br0 db", "There is no Docker network br0 now"} {
		if !strings.Contains(msg, want) {
			t.Fatal(want, msg)
		}
	}
	if strings.Contains(msg, "Way back") || strings.Contains(msg, "install LAN Bridge again") {
		t.Fatal(msg)
	}
}

func TestQuestionNamesWhatIsOffBr0(t *testing.T) {
	f := two(t)
	turnOn(t, "")
	looks(t)
	p, _ := plan(opBack, "")
	if strings.Contains(strings.Join(p.Notes, " "), "Not on br0") {
		t.Fatal("control", p.Notes)
	}
	f.vanish()
	f.nets["br0"] = &fakeNet{id: "x", driver: "ipvlan", options: map[string]string{"parent": "br0"}, ipam: []IPAMConfig{{Subnet: "192.168.1.0/24", Gateway: "192.168.1.1"}}}
	p, _ = plan(opBack, "")
	if !strings.Contains(strings.Join(p.Notes, " "), "from the plugin's record: web, db") && !strings.Contains(strings.Join(p.Notes, " "), "from the plugin's record: db, web") {
		t.Fatal(p.Notes)
	}
}

func TestAPersonsOwnNetworkIsKept(t *testing.T) {
	f := failedMove(t)
	if p, err := plan(opKeep, ""); err != nil || len(p.Refusals) != 1 {
		t.Fatal("control: offered while the guard still tries", err, p.Refusals)
	}
	f.nets["br0"] = &fakeNet{id: "user", driver: "macvlan", options: map[string]string{"parent": "br0"}, ipam: []IPAMConfig{{Subnet: "192.168.1.0/24", Gateway: "192.168.1.1"}}}
	f.attach(f.con("web"), "br0", &Attachment{IP: "192.168.1.50"})
	if ok, _ := autoRestore(); ok {
		t.Fatal("restored over it")
	}
	if err := begin(opOn, "", ""); err == nil || !strings.Contains(err.Error(), "Keep my network") {
		t.Fatal(err)
	}
	p, err := plan(opKeep, "")
	if err != nil || len(p.Refusals) != 0 {
		t.Fatal(err, p.Refusals)
	}
	var rows []string
	for _, c := range p.Containers {
		rows = append(rows, c.Name+" "+c.State)
	}
	slices.Sort(rows)
	if !slices.Equal(rows, []string{"db not on br0", "web on br0"}) || !strings.Contains(strings.Join(p.Notes, " "), "left so: db") {
		t.Fatal(rows, p.Notes)
	}
	f.calls, f.told = nil, nil
	if err := run([]string{"keep", "stale"}, io.Discard); err == nil || !unfinished() {
		t.Fatal("a stale answer was taken", err)
	}
	if err := run([]string{"keep", p.Token}, io.Discard); err != nil {
		t.Fatal(err)
	}
	j, _ := readJournal()
	s, _ := readSettings()
	if j.Phase != "kept" || s.On || unfinished() || len(f.calls) != 0 || f.nets["br0"].id != "user" || len(f.told) != 1 {
		t.Fatal(j.Phase, s, f.calls, f.told)
	}
	// Nothing of it comes back: no look touches Docker, and a new question is open.
	if err := pass("test"); err != nil || len(f.calls) != 0 {
		t.Fatal(err, f.calls)
	}
	if p, err := plan(opOn, ""); err != nil || strings.Contains(strings.Join(p.Refusals, " "), "Try to restore") || strings.Contains(strings.Join(p.Notes, " "), "record") {
		t.Fatal(err, p.Refusals, p.Notes)
	}
}
