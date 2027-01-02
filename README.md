<img src="images/lan-bridge.png" alt="LAN Bridge icon" width="96" align="right">

# mos-lan-bridge

A plugin for [MOS](https://docs.mos-official.net/), the Modular Operating System for servers and homelabs: containers on your home network that the server can reach too, and they the server. It makes Docker's network `br0` a [bridge network](https://docs.docker.com/engine/network/drivers/bridge/) on MOS's own bridge `br0`, and keeps it so.

## Why this plugin

MOS 0.6.4 gives a container with its own address on your network an `ipvlan` or `macvlan` network. With both, the server and that container [do not reach each other](https://docs.docker.com/engine/network/drivers/ipvlan/), although other devices on the network reach both. A reverse proxy or a monitor on the server then cannot reach the containers beside it, and such a container cannot use a service of its own server.

<picture><source media="(prefers-color-scheme: dark)" srcset="images/screenshot-1-dark.png"><img src="images/screenshot-1.png" alt="The page: the network and each container and VM on it" width="900"></picture>

*The network, each container and VM on it, and whether the server reaches them.*

<picture><source media="(prefers-color-scheme: dark)" srcset="images/screenshot-2-dark.png"><img src="images/screenshot-2.png" alt="The question before containers move" width="800"></picture>

*Before anything moves: the list of containers with their addresses.*

## When to use it

Use it when something on the server has to reach a container with its own address, or the other way round. On the bridge each container also has a hardware address of its own, which a router can tell apart.

A virtual machine on `br0` usually reaches `ipvlan` containers already (in our test, with a stand-in for the machine), so a VM alone is no reason for this plugin.

Not for you when nothing on the server needs to reach those containers, when the server is on WiFi, a bond or a VLAN, or when your MOS does this by itself (the plugin then says so and changes nothing).

## Install

Open Settings, System Configuration, MOS Hub Settings and add [mos-templates](https://github.com/luuvasara/mos-templates): `https://github.com/luuvasara/mos-templates`. Then install "LAN Bridge" from the hub. Installing changes nothing.

To build the package yourself: `./build.sh` (needs git and Docker) writes `dist/lan-bridge-*.deb`.

## Use

1. MOS's bridge `br0` has to exist: Settings, Network Interfaces, your card's Type set to "bridged". The plugin does not do this by itself; its page says what to stop first.
2. On the plugin's page, optionally give Docker's range, then "Turn on". The page lists the containers that would move, with their addresses, and moves them only after your answer.
3. "Way back" gives Docker MOS's own network again and moves the containers back. Use it before uninstalling, and before turning the bridge `br0` off in MOS's network settings: without `br0` there is no way back, because Docker does not move a container to a network of another name once its network has lost its bridge.

Docker does not ask your router's DHCP. A container without an address of its own gets one from Docker's range, so give it a range your router does not hand out, ex. `192.168.1.192/27`, or set the address in the container's settings.

## What it changes

- Docker's network `br0` is replaced by one with the bridge driver on the existing `br0`: no address is set on `br0` (`inhibit_ipv4`), no address translation, `gateway_mode_ipv4=nat-unprotected`, no IPv6 subnet (with one, Docker would put the router's address on `br0`). The name stays, so container settings stay as they are.
- `br0` keeps its card's hardware address when containers join it.
- A guard is told by the kernel of every change of the network links and also looks every 5 seconds. After MOS has made `br0` again it puts back the ports of containers and virtual machines. A port it has not seen on `br0` and that no container or VM of `br0` owns is left alone. When the network `br0` is gone or was replaced, it is made again after 8 seconds, with the containers it had. A container you take off the network is forgotten 30 seconds later. When the guard cannot look at all, ex. because its record on the boot stick or the list of links cannot be read, it says so once as a MOS notification with the reason, and once more when it can look again. A container the guard could not give the new network is tried again after 5 seconds, 15 seconds, 1 minute and then every 5 minutes, until it has it or is removed. One you move to another network in the meantime is left there.
- Before any change the way back is written to the boot stick. A change that fails at any step is taken back, and the reason is shown. A change that is cut off, ex. by a restart, is taken back at the next start. When taking back fails too, the page offers "Try to restore", the guard tries by itself, and no new change is made until it worked. A network `br0` somebody has set up since, which is neither the one of before nor the one the change was to make, is never removed: the plugin says so and stops trying. There are two ways on: remove that network and press "Try to restore", or press "Keep my network" (in a terminal: `mos-lan-bridge plan keep`, then `mos-lan-bridge keep` with the token of that list). Keeping turns the plugin off, changes nothing in Docker and first lists the containers.
- Docker is never restarted and no container is restarted.

## Limits

- On `br0` each container has a hardware address of its own (on `ipvlan` it had the server's). Change rules in your router that go by it. Every port of such a container is reachable from your network, as on `ipvlan`: Docker's firewall does not filter these.
- Not over WiFi, and not tested with a VLAN or a bond as `br0`'s card or with two cards: the plugin refuses these.
- Not beside the plugin "Docker Local Host Access" (docker-shim). Both plugins set up the server's way to its containers. With both at once the server can lose its connection to the network. To use this plugin, uninstall "Docker Local Host Access": its job is done by the bridge. To keep that one, do not install LAN Bridge, or uninstall it. LAN Bridge refuses while "Docker Local Host Access" is installed, and alerts when it is installed later.
- The arm64 package is built, not tried on arm64 hardware.
- A container that publishes ports cannot move: on `br0` a published port would take the server's port. Remove the ports first.
- After MOS restarts the network, containers are without network for a few seconds (up to 5 when measured on MOS).
- Containers get IPv6 from your router only with an extra line in their settings, shown on the page.
- If the containers cannot be moved back during an uninstall, they stay where they are without a guard; a notification gives the commands that finish the way back without the plugin.
- A changed router or subnet is not followed: the page says so when the server's address leaves Docker's network. Use "Way back", save the Docker settings, turn on again.
- A stopped container's fixed address is not reserved. Keep fixed addresses out of Docker's range, or another container may take one while its owner is stopped.
- What "Turn on" refuses (a second card, a VLAN, a bond, nftables) is shown as a warning if it appears later; the guard goes on.

## Tests

`./test.sh` (Go and page logic against a stand-in server) and `./build.sh && tests/run.sh BUSYBOX.tar` (the package against a real Docker inside a throwaway container with no network and no open port).

## Licence

GPL-2.0, see [LICENSE](LICENSE).
