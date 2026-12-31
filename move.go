// The change from one network to the other: written down before anything
// changes, and taken back when any step fails.
package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Journal is the last change. From and Endpoints are the way back.
type Journal struct {
	Op string `json:"op"`
	// Phase: running, done, returned (failed and taken back) or failed (not all taken back).
	Phase     string     `json:"phase"`
	Time      time.Time  `json:"time"`
	Range     string     `json:"range"`
	From      *NetSpec   `json:"from"`
	To        NetSpec    `json:"to"`
	Endpoints []Endpoint `json:"endpoints"`
	// Before are the settings as they were: they go back with the network.
	Before *Settings `json:"settings_before"`
	// Why is what made the change be taken back, for another try.
	Why   string `json:"why,omitempty"`
	Error string `json:"error"`
	// Stopped: the guard does not try again by itself.
	Stopped bool `json:"stopped,omitempty"`
}

func journalPath() string { return filepath.Join(configDir, "move.json") }

func readJournal() (*Journal, error) {
	var j *Journal
	err := readJSON(journalPath(), &j)
	return j, err
}

func (j *Journal) save() error { return writeJSON(journalPath(), j) }

var errBusy = errors.New("another change is running; wait for it to end")

const restoreFirst = "an earlier change could not be taken back completely. Press \"Try to restore\" first; a new change would overwrite the record of where the containers belong"

// restoreFirst says why a new change is refused, and the ways on.
func (j *Journal) restoreFirst() string {
	if j.Stopped {
		return restoreFirst + ". Or press \"Keep my network\" to keep the network br0 you have now"
	}
	return restoreFirst
}

// unfinished reports a change that is running, was cut off or was not fully
// taken back. A record that cannot be read counts.
func unfinished() bool {
	j, err := readJournal()
	return err != nil || j != nil && (j.Phase == "running" || j.Phase == "failed")
}

// prepare checks the answer to the question and writes the way back.
func prepare(op, tok, rng string) (*Journal, error) {
	if old, err := readJournal(); err != nil {
		return nil, err
	} else if old != nil && old.Phase == "running" {
		return nil, errors.New("an earlier change was cut off and is taken back first; try again in a minute")
	} else if old != nil && old.Phase == "failed" {
		// Its record is the only one of where the containers belong.
		return nil, errors.New(old.restoreFirst())
	}
	p, err := plan(op, rng)
	if err != nil {
		return nil, err
	}
	if len(p.Refusals) > 0 {
		return nil, errors.New(strings.Join(p.Refusals, "\n"))
	}
	if tok != p.Token {
		return nil, errors.New("the containers or the network changed since the list was shown; nothing was done. Look at the list again")
	}
	before, err := readSettings()
	if err != nil {
		return nil, err
	}
	j := &Journal{Op: op, Phase: "running", Time: time.Now(), Range: p.Range, From: p.from, To: p.to, Endpoints: p.eps, Before: &before}
	if err := j.save(); err != nil {
		return nil, fmt.Errorf("the way back could not be written, so nothing was changed: %w", err)
	}
	return j, nil
}

// begin starts a change in a program of its own: MOS ends a page's call after 60
// seconds, which must never cut a move in half.
func begin(op, tok, rng string) error {
	if j, err := readJournal(); err == nil && j != nil && j.Phase == "running" {
		if locked("op.lock") {
			return errBusy
		}
		if err := startCheck(); err != nil {
			return err
		}
		return errors.New("an earlier change was cut off and is being taken back now; look at the page and try again")
	}
	// The guard holds this lock for a moment at each look.
	f, err := lock("op.lock", true)
	if err != nil {
		return err
	}
	if _, err = prepare(op, tok, rng); err != nil {
		f.Close()
		return err
	}
	if err := os.Remove(checkPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		f.Close()
		return err
	}
	return startWorker(f)
}

// keep closes a change that was stopped at a network somebody set up: the
// plugin turns itself off and changes nothing in Docker.
func keep(tok string) error {
	f, err := lock("op.lock", true)
	if err != nil {
		return err
	}
	err = func() error {
		p, err := plan(opKeep, "")
		if err != nil {
			return err
		}
		if len(p.Refusals) > 0 {
			return errors.New(strings.Join(p.Refusals, "\n"))
		}
		if tok != p.Token {
			return errors.New("the containers or the network changed since the list was shown; nothing was done. Look at the list again")
		}
		j, err := readJournal()
		if err != nil {
			return err
		}
		// First the settings: with them off the guard leaves everything alone.
		if err := writeJSON(settingsPath(), Settings{}); err != nil {
			return err
		}
		j.Phase, j.Stopped = "kept", false
		if err := j.save(); err != nil {
			return err
		}
		// What was noted belongs to the plugin's network, not to the person's.
		if err := os.Remove(knownPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		tell("You kept your own network br0. LAN Bridge is off and has changed nothing in Docker.", "normal")
		return nil
	}()
	f.Close()
	if err != nil {
		return err
	}
	return afterWork()
}

// The worker takes over the lock f with the file.
var startWorker = func(f *os.File) error {
	defer f.Close()
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(self, "work")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Dir = "/"
	cmd.ExtraFiles = []*os.File{f}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("the change did not start, nothing was changed: %w", err)
	}
	return cmd.Process.Release()
}

// checkPath marks that the worker is to look and repair, not to change.
func checkPath() string { return filepath.Join(runDir, "check") }

// startCheck hands "Check now" and "Try to restore" to a program of their own:
// they can take longer than MOS waits for a page's call.
func startCheck() error {
	f, err := lock("op.lock", false)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		// Something is at work already; the page follows it.
		return nil
	} else if err != nil {
		return err
	}
	if err := os.WriteFile(checkPath(), nil, 0o600); err != nil {
		f.Close()
		return err
	}
	return startWorker(f)
}

// work carries out the change the journal holds, or looks and repairs.
func work() error {
	f, err := handedLock()
	if err != nil {
		return err
	}
	if err := os.Remove(checkPath()); err == nil {
		err = check()
		f.Close()
		return errors.Join(err, afterWork())
	} else if !errors.Is(err, fs.ErrNotExist) {
		f.Close()
		return err
	}
	j, err := readJournal()
	if err != nil || j == nil || j.Phase != "running" {
		f.Close()
		return err
	}
	err = carryOut(j)
	f.Close()
	return errors.Join(err, afterWork())
}

// afterWork starts or stops the guard, as the state now asks.
func afterWork() error {
	s, err := readSettings()
	if err != nil {
		return err
	}
	if s.On || unfinished() {
		return ensureDaemon()
	}
	return stopDaemon()
}

// check takes back what is not finished and takes one look of the guard. The
// caller holds op.lock.
func check() error {
	j, err := readJournal()
	if err != nil {
		return err
	}
	var errs []error
	if j != nil && (j.Phase == "running" || j.Phase == "failed") {
		errs = append(errs, restore(j))
	}
	errs = append(errs, passLocked(asked))
	return errors.Join(errs...)
}

// restore takes an unfinished change back. The caller holds op.lock.
func restore(j *Journal) error {
	// Docker has to answer; until then the journal waits.
	if _, err := inspectNetwork(j.To.Name); err != nil {
		return err
	}
	why := j.Why
	if j.Phase == "running" {
		why = "the change was cut off, ex. by a restart of the server."
	} else if why == "" {
		why = j.Error
	}
	if err := takeBack(j, why); j.Phase != "returned" {
		return err
	}
	return nil
}

// How long the guard waits between its own tries of a change that could not be
// taken back; it doubles up to ten minutes.
var (
	retryAt   time.Time
	retryWait time.Duration
)

// autoRestore is the guard's own try. It reports whether that succeeded.
func autoRestore() (bool, error) {
	j, err := readJournal()
	if err != nil || j == nil || j.Phase != "failed" || j.Stopped {
		retryAt, retryWait = time.Time{}, 0
		return false, err
	}
	if now().Before(retryAt) {
		return false, nil
	}
	f, err := lock("op.lock", false)
	if err != nil {
		return false, nil
	}
	defer f.Close()
	retryWait = min(max(2*retryWait, 30*time.Second), 10*time.Minute)
	retryAt = now().Add(retryWait)
	err = restore(j)
	return j.Phase == "returned", err
}

// handedLock is the lock begin passed on as file 3, else one of its own.
func handedLock() (*os.File, error) {
	var got, want syscall.Stat_t
	if syscall.Fstat(3, &got) == nil && syscall.Stat(filepath.Join(runDir, "op.lock"), &want) == nil && got.Ino == want.Ino && got.Dev == want.Dev {
		// The guard and the programs started from here must not hold it.
		syscall.CloseOnExec(3)
		return os.NewFile(3, "op.lock"), nil
	}
	return lock("op.lock", true)
}

func carryOut(j *Journal) error {
	var err error
	if j.To.Driver == "bridge" {
		// Before the first container's port joins br0.
		if err = keepAddress(); err == nil {
			err = removeEmptyLAN()
		}
	}
	if err == nil {
		err = converge(j.To, j)
	}
	if err == nil {
		s := Settings{}
		if j.Op == opOn {
			s = Settings{On: true, Range: j.Range}
			if j.From != nil && j.From.Driver != "bridge" {
				s.Origin = j.From
			}
		}
		err = writeJSON(settingsPath(), s)
	}
	if err == nil {
		j.Phase, j.Error = "done", ""
		// Before anybody is told: what is not noted as done is taken back.
		if err = j.save(); err == nil {
			forgetPending()
			tell(summary(j), "normal")
			return nil
		}
	}
	return takeBack(j, err.Error())
}

func summary(j *Journal) string {
	n := len(j.Endpoints)
	if j.Op == opOn {
		return fmt.Sprintf("The container network is now a bridge on br0 (%d containers).", n)
	}
	return fmt.Sprintf("The container network is MOS's %s network %s again (%d containers).", j.To.Driver, j.To.Name, n)
}

// takeBack returns to the network of before. why is what made it necessary.
func takeBack(j *Journal, why string) error {
	phase, was, stopped := j.Phase, j.Error, j.Stopped
	var err error
	if j.From != nil {
		err = converge(*j.From, j)
	} else if n, ierr := inspectNetwork(j.To.Name); ierr != nil {
		err = ierr
	} else if n != nil {
		if err = j.foreign(n); err == nil {
			err = removeNetwork(n.Name)
		}
	}
	// The guard goes by the settings, so they must fit the network.
	set, rerr := readSettings()
	if j.Before != nil && (rerr != nil || !same(set, *j.Before)) {
		if serr := writeJSON(settingsPath(), *j.Before); serr != nil {
			err = errors.Join(err, fmt.Errorf("the settings of before could not be put back: %w", serr))
		}
	}
	if err == nil {
		forgetPending()
	}
	j.Phase, j.Error, j.Why, j.Stopped = "returned", why, why, errors.Is(err, errForeign)
	msg := "The change was not made and the network is as before. Reason: " + why
	if err != nil {
		j.Phase, j.Error = "failed", why+" Taking it back failed too: "+err.Error()
		next := " The guard tries again by itself; to try at once, open LAN Bridge and press \"Try to restore\", or add the containers to the network again on the Docker page: "
		if j.Stopped {
			next = " Nothing more is tried by itself. To go back to before the change, remove that network (take its containers off it, then \"docker network rm br0\") and press \"Try to restore\" on the LAN Bridge page. To keep your network instead, press \"Keep my network\" there. The containers of this change: "
		}
		msg = "The change failed and could not be taken back completely. " + j.Error + next + names(j.Endpoints)
	}
	var serr error
	if j.Phase != phase || j.Error != was || j.Stopped != stopped {
		serr = j.save()
	}
	// A try that ends as the one before is not told again.
	if j.Phase != phase || phase != "failed" || j.Stopped && !stopped {
		tell(msg, "alert")
	}
	return errors.Join(errors.New(msg), serr)
}

func names(eps []Endpoint) string {
	var n []string
	for _, e := range eps {
		n = append(n, e.Name)
	}
	return strings.Join(n, ", ")
}

func matches(n *Network, s NetSpec) bool {
	if n.Driver != s.Driver || len(n.IPAM.Config) != 1 || n.IPAM.Config[0].Subnet != s.IPAM.Subnet {
		return false
	}
	if s.Driver == "bridge" {
		return n.onBr0() && n.Options["com.docker.network.bridge.gateway_mode_ipv4"] == s.Options["com.docker.network.bridge.gateway_mode_ipv4"]
	}
	return n.Options["parent"] == s.Options["parent"]
}

func br0Stands() error {
	all, err := links()
	if err != nil {
		return err
	}
	members, err := br0Members()
	if err != nil {
		return err
	}
	if ok, why := ready(all, members); !ok {
		return fmt.Errorf("the network br0 is not made now: %s.", why)
	}
	return nil
}

var errForeign = errors.New("somebody has set it up since, so it is left as it is")

// foreign says so when n is neither the network of before the change nor the
// one the change was to make.
func (j *Journal) foreign(n *Network) error {
	if matches(n, j.To) || j.From != nil && matches(n, *j.From) {
		return nil
	}
	subnet := "no subnet"
	if len(n.IPAM.Config) > 0 {
		subnet = n.IPAM.Config[0].Subnet
	}
	return fmt.Errorf("Docker's network %s is now a %s network for %s, which is neither what was there before this change nor what it was to make: %w.", n.Name, n.Driver, subnet, errForeign)
}

// converge makes the network s and puts the containers of the journal on it.
// It can be run again after being cut off anywhere.
func converge(s NetSpec, j *Journal) error {
	olds := []string{s.Name, j.To.Name}
	if j.From != nil {
		olds = append(olds, j.From.Name)
	}
	slices.Sort(olds)
	for _, name := range slices.Compact(olds) {
		n, err := inspectNetwork(name)
		if err != nil {
			return err
		}
		if n == nil || name == s.Name && matches(n, s) {
			continue
		}
		if err := j.foreign(n); err != nil {
			return err
		}
		cons, err := containersOn(name)
		if err != nil {
			return err
		}
		// One that was added since the question is noted before it is taken off.
		added := false
		for _, c := range cons {
			if !slices.ContainsFunc(j.Endpoints, func(e Endpoint) bool { return e.ID == c.ID }) {
				j.Endpoints = append(j.Endpoints, endpoint(c, name, n.Driver != "ipvlan"))
				added = true
			}
		}
		if added {
			if err := j.save(); err != nil {
				return err
			}
		}
		for _, c := range cons {
			if err := disconnect(name, c.ID); err != nil {
				return fmt.Errorf("container %s could not be taken off the network %s: %w.", c.name(), name, err)
			}
		}
		if err := removeNetwork(name); err != nil {
			return fmt.Errorf("the network %s could not be removed: %w.", name, err)
		}
	}
	n, err := inspectNetwork(s.Name)
	if err != nil {
		return err
	}
	if n == nil {
		// Without br0, Docker would make an empty one of its own.
		if s.Driver == "bridge" {
			if err := br0Stands(); err != nil {
				return err
			}
		}
		if err := createNetwork(s); err != nil {
			return fmt.Errorf("the network %s could not be made: %w.", s.Name, err)
		}
	}
	return attach(s.Name, s.Driver, j.Endpoints)
}

// attach connects each container that is not on the network. Those with a fixed
// address come first, so that no other one is given it.
func attach(network, driver string, eps []Endpoint) error {
	sorted := slices.Clone(eps)
	slices.SortStableFunc(sorted, func(a, b Endpoint) int {
		if (a.IPv4 != "") == (b.IPv4 != "") {
			return 0
		}
		if a.IPv4 != "" {
			return -1
		}
		return 1
	})
	var errs []error
	for _, e := range sorted {
		c, err := inspectContainer(e.ID)
		if errors.Is(err, errNotFound) {
			continue
		}
		if err == nil && moved(c, e, network) {
			continue
		}
		if err == nil && c.NetworkSettings.Networks[network] == nil {
			if driver == "ipvlan" {
				e.Mac = ""
			}
			err = connect(network, e)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("container %s did not get the network %s: %w.", e.Name, network, err))
		}
	}
	return errors.Join(errs...)
}

func keepAddress() error {
	all, err := links()
	if err != nil {
		return err
	}
	members, err := br0Members()
	if err != nil {
		return err
	}
	if err := pin(all, members); err != nil {
		return fmt.Errorf("br0's hardware address could not be kept: %w.", err)
	}
	return rememberMembers(members)
}

// removeEmptyLAN removes a network MOS made on br0's card without the bridge,
// when nothing is on it: its subnet is in the way of the network on br0.
func removeEmptyLAN() error {
	members, err := br0Members()
	if err != nil {
		return err
	}
	for _, m := range members {
		n, err := inspectNetwork(m)
		if err != nil {
			return err
		}
		if n == nil || n.Driver != "ipvlan" && n.Driver != "macvlan" {
			continue
		}
		cons, err := containersOn(m)
		if err != nil {
			return err
		}
		if len(cons) == 0 {
			if err := removeNetwork(m); err != nil {
				return fmt.Errorf("the empty network %s could not be removed: %w.", m, err)
			}
		}
	}
	return nil
}
