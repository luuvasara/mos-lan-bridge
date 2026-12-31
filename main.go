// Makes Docker's network br0 a bridge network on the server's own bridge br0, so
// that containers on the home network, the server and virtual machines reach each
// other, and keeps it so. usage: see the constant usage.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

const usage = "usage: mos-lan-bridge status | plan on|back [RANGE] | on TOKEN [RANGE] | back TOKEN | plan keep | keep TOKEN | check | boot | start | restart | stop | uninstall"

// Paths, variables so that the tests can use a folder of their own.
var (
	configDir   = "/boot/optional/plugins/lan-bridge"
	runDir      = "/run/lan-bridge"
	pluginsDir  = "/boot/optional/plugins"
	networkPath = "/boot/config/network.json"
	dockerPath  = "/boot/config/docker.json"
	daemonPath  = "/etc/docker/daemon.json"
	dockerSock  = "/var/run/docker.sock"
	sysNet      = "/sys/class/net"
	coreCheck   = "/usr/local/bin/mos-bridge-check"
	mosStart    = "/usr/local/bin/mos-start"
	notifier    = "/usr/local/bin/notify"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	show := func(v any) error { return json.NewEncoder(out).Encode(v) }
	arg := func(i int) string {
		if i < len(args) {
			return args[i]
		}
		return ""
	}
	switch cmd := args[0]; {
	case cmd == "status" && len(args) == 1:
		return show(status())
	case cmd == "plan" && (arg(1) == opOn || arg(1) == opBack || arg(1) == opKeep) && len(args) <= 3:
		p, err := plan(arg(1), arg(2))
		if err != nil {
			return err
		}
		return show(p)
	case cmd == opOn && (len(args) == 2 || len(args) == 3):
		if err := begin(opOn, arg(1), arg(2)); err != nil {
			return err
		}
		return show(status())
	case cmd == opBack && len(args) == 2:
		if err := begin(opBack, arg(1), ""); err != nil {
			return err
		}
		return show(status())
	case cmd == opKeep && len(args) == 2:
		if err := keep(arg(1)); err != nil {
			return err
		}
		return show(status())
	case cmd == "work" && len(args) == 1:
		return work()
	case cmd == "check" && len(args) == 1:
		// One look of the guard, and another try of what is unfinished.
		if err := startCheck(); err != nil {
			return err
		}
		return show(status())
	case cmd == "boot" && len(args) == 1:
		return boot()
	case cmd == "start" && len(args) == 1:
		return start()
	case cmd == "restart" && len(args) == 1:
		if err := stopDaemon(); err != nil {
			return err
		}
		return start()
	case cmd == "stop" && len(args) == 1:
		return stopDaemon()
	case cmd == "uninstall" && len(args) == 1:
		return uninstall()
	case cmd == "daemon" && len(args) == 1:
		return daemon()
	}
	return errors.New(usage)
}
