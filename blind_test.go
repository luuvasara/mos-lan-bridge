package main

import (
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// A guard that cannot look says so once, and once when it can again.
func TestAGuardThatCannotLookSaysSo(t *testing.T) {
	f := newFake(t)
	write(t, settingsPath(), `{"on":true}`)
	var broken atomic.Bool
	broken.Store(true)
	works := command
	command = func(name string, args ...string) (string, error) {
		if broken.Load() && name == "ip" && slices.Contains(args, "addr") {
			return "", errors.New("ip does not run")
		}
		return works(name, args...)
	}
	about := func(text string) (n int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, m := range f.told {
			if strings.Contains(m, text) {
				n++
			}
		}
		return n
	}
	until := func(ok func() bool) {
		for end := time.Now().Add(8 * time.Second); !ok() && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		}
	}
	done := make(chan error, 1)
	go func() { done <- daemon() }()
	until(func() bool { return about("cannot look at br0") > 0 })
	if about("cannot look at br0") == 0 {
		t.Fatal("nothing was said")
	}
	defer func() {
		// The guard listens for this signal once it has looked.
		if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	time.Sleep(6 * time.Second) // one more look
	if about("cannot look at br0") != 1 || about("ip does not run") != 1 {
		t.Fatal(f.told)
	}
	broken.Store(false)
	until(func() bool { return about("can look at br0 again") > 0 })
	time.Sleep(6 * time.Second)
	if about("can look at br0 again") != 1 || about("cannot look at br0") != 1 {
		t.Fatal(f.told)
	}
}
