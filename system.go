package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// command runs a program and returns what it printed; tests replace it. The
// time limit keeps a program that hangs from holding the plugin up for good.
var command = func(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(errOut.String()); msg != "" {
			err = fmt.Errorf("%s: %w", msg, err)
		}
		return out.String(), fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return out.String(), nil
}

// Settings are what the plugin keeps on the boot stick.
type Settings struct {
	// On: the user turned the network on br0 on, and the plugin keeps it so.
	On bool `json:"on"`
	// Range is where Docker takes addresses from for containers without one.
	Range string `json:"range"`
	// Origin is MOS's network as it was before, for the way back.
	Origin *NetSpec `json:"origin"`
}

// Not settings.json: that name is for the file MOS takes from a plugin's source.
func settingsPath() string { return filepath.Join(configDir, "kept.json") }

// ourNetwork reports whether n is the network the plugin made, by its label.
func ourNetwork(n *Network) bool { return n.onBr0() && n.Labels["lan-bridge"] == "1" }

// effective counts the plugin's own network as turned on, also when the record
// of it is lost. A change that is not finished has its own record.
func effective(s Settings, n *Network) Settings {
	if s.On || !ourNetwork(n) || unfinished() {
		return s
	}
	s.On = true
	if len(n.IPAM.Config) > 0 {
		s.Range = n.IPAM.Config[0].IPRange
	}
	return s
}

// adopt reads the settings and writes down what effective found.
func adopt() (Settings, error) {
	s, broken, err := loadSettings()
	if err != nil {
		return s, err
	}
	if broken {
		if err := writeJSON(settingsPath(), s); err != nil {
			return s, err
		}
		now := "off"
		if s.On {
			now = "on, as the network br0 carries the plugin's label; a way back takes MOS's own network from its Docker settings"
		}
		tell("The plugin's record "+settingsPath()+" could not be read and was written anew: it is "+now+".", "warning")
	}
	if s.On {
		return s, nil
	}
	n, err := inspectNetwork("br0")
	if err != nil {
		// Docker does not answer: nothing to go by.
		return s, nil
	}
	if e := effective(s, n); e.On {
		return e, writeJSON(settingsPath(), e)
	}
	return s, nil
}

// readJSON leaves v as it is when the file is not there.
func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s cannot be read: %w", path, err)
	}
	return nil
}

func readSettings() (Settings, error) {
	s, _, err := loadSettings()
	return s, err
}

// loadSettings also reports a record that is there but cannot be parsed. What
// it said is then taken from our network's label.
func loadSettings() (s Settings, broken bool, err error) {
	err = readJSON(settingsPath(), &s)
	var syntax *json.SyntaxError
	var kind *json.UnmarshalTypeError
	if errors.As(err, &syntax) || errors.As(err, &kind) {
		s, err = fromLabel()
		return s, err == nil, err
	}
	if err != nil {
		return Settings{}, false, err
	}
	return s, false, nil
}

// fromLabel is On when Docker's network br0 is the plugin's own. Without an
// answer from Docker, ex. before it starts, the noted network counts.
func fromLabel() (Settings, error) {
	var spec NetSpec
	if n, err := inspectNetwork("br0"); err == nil && n != nil {
		spec = *specOf(n)
		if !n.onBr0() {
			return Settings{}, nil
		}
	} else {
		var known Known
		if err := readJSON(knownPath(), &known); err != nil {
			return Settings{}, err
		}
		spec = known.Spec
	}
	if !ourSpec(spec) {
		return Settings{}, nil
	}
	return Settings{On: true, Range: spec.IPAM.IPRange}, nil
}

// writeJSON replaces the file in one step, and it is on the disk when this returns.
// The error names the file and the reason alone, so that the same fault reads
// the same each time and is told once.
func writeJSON(path string, v any) error {
	err := replaceJSON(path, v)
	if err == nil {
		return nil
	}
	var pe *fs.PathError
	var le *os.LinkError
	switch {
	case errors.As(err, &pe):
		err = pe.Err
	case errors.As(err, &le):
		err = le.Err
	}
	return fmt.Errorf("%s could not be written: %w", path, err)
}

func replaceJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := createTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(b, '\n'))
	if err = errors.Join(err, f.Chmod(0o644), f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = syncDir(d)
	// Some file systems cannot sync a folder and say so; nothing else is let pass.
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, errors.ErrUnsupported) {
		err = nil
	}
	return errors.Join(err, d.Close())
}

// Tests stand in for a disk that fails.
var (
	createTemp = os.CreateTemp
	syncDir    = (*os.File).Sync
)

// lock takes a lock in runDir; closing the file releases it.
func lock(name string, wait bool) (*os.File, error) {
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(runDir, name), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	how := syscall.LOCK_EX
	if !wait {
		how |= syscall.LOCK_NB
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func locked(name string) bool {
	f, err := lock(name, false)
	if err != nil {
		return errors.Is(err, syscall.EWOULDBLOCK)
	}
	f.Close()
	return false
}

func logLine(msg string) {
	// The same text is on the page; a lost log line changes nothing.
	if _, err := command("logger", "-t", "lan-bridge", msg); err != nil {
		fmt.Fprintln(os.Stderr, msg)
	}
}

// tell logs and sends a notification through MOS. level: normal, warning or alert.
func tell(msg, level string) {
	logLine(msg)
	// Characters that would need escaping are replaced.
	msg = strings.NewReplacer(`"`, "'", `\`, "/", "\n", " ", "\t", " ").Replace(msg)
	if _, err := command(notifier, "-t", "LAN Bridge", "-m", msg, "-p", level); err != nil {
		fmt.Fprintln(os.Stderr, "notification not sent:", err)
	}
}
