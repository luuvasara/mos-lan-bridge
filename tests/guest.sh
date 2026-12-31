#!/bin/bash
# Runs inside the test container (tests/run.sh), which plays a MOS server: br0
# holds the "card" card0, whose cable ends in a network namespace "router"; a
# second namespace on br0 stands in for a virtual machine. Real Docker.
set -u
pass=0 fail=0
# The image's entrypoint points the client at a TCP host when it finds no socket.
unset DOCKER_TLS_VERIFY DOCKER_CERT_PATH DOCKER_TLS_CERTDIR
export DOCKER_HOST=unix:///var/run/docker.sock
ok() { pass=$((pass + 1)); echo "PASS $*"; }
ko() { fail=$((fail + 1)); echo "FAIL $*"; }
is() { local what=$1; shift; if "$@" >/tmp/out 2>&1; then ok "$what"; else ko "$what: $(tail -c 400 /tmp/out)"; fi; }
isnt() { local what=$1; shift; if "$@" >/tmp/out 2>&1; then ko "$what"; else ok "$what"; fi; }
note() { echo "-- $*"; }
P=/usr/bin/plugins/mos-lan-bridge
CFG=/boot/optional/plugins/lan-bridge
SERVER=192.168.50.10 ROUTER=192.168.50.1 VM=192.168.50.77 WEB=192.168.50.50
png() { ping -c 1 -W 1 "$1" >/dev/null 2>&1; }
from_router() { ip netns exec router ping -c 1 -W 1 "$1" >/dev/null 2>&1; }
from_vm() { ip netns exec vm ping -c 1 -W 1 "$1" >/dev/null 2>&1; }
addr_of() { docker inspect -f '{{(index .NetworkSettings.Networks "br0").IPAddress}}' "$1"; }
# A Docker that takes the connection and never answers must not hang the test.
driver() { timeout 10 docker network inspect -f '{{.Driver}}' br0; }
on_br0() { [ "$(driver)" = bridge ]; }
within() { local t=$1 end; shift; end=$(($(date +%s%3N) + t * 1000)); until "$@" >/dev/null 2>&1; do [ "$(date +%s%3N)" -lt "$end" ] || return 1; sleep 0.1; done; }
phase() { jq -r .phase $CFG/move.json; }
settled() { within 60 sh -c "[ \"\$(jq -r .phase $CFG/move.json)\" != running ]"; }
tok() { $P plan "$@" | jq -r .token; }
br0_mac() { cat /sys/class/net/br0/address; }
server_net() { ip -4 -o addr show br0 | awk '{print $4}'; ip -4 route show default; }
dockerd_up() {
	rm -f /var/run/docker.pid
	setsid dockerd -H unix:///var/run/docker.sock >>/tmp/dockerd.log 2>&1 </dev/null &
	within 60 timeout 10 docker info || { ko "dockerd does not start: $(tail -n 5 /tmp/dockerd.log)"; exit 1; }
}
dockerd_down() {
	local pid; pid=$(cat /var/run/docker.pid)
	kill "$pid"; within 30 sh -c "! kill -0 $pid 2>/dev/null"
}
br0_make() { # what MOS's network scripts do
	ip link add br0 type bridge
	ip link set br0 address 02:aa:00:00:00:01
	ip link set card0 master br0
	ip link set br0 up
	ip addr add $SERVER/24 dev br0
	ip route add default via $ROUTER dev br0
}
br0_restart() { ip link del br0; br0_make; }

note "the server"
mkdir -p /boot/config/system/docker /usr/local/bin $CFG /etc/docker
ip netns add router
ip link add card0 type veth peer name r0
ip link set r0 netns router
ip netns exec router ip addr add $ROUTER/24 dev r0
ip netns exec router ip link set r0 up
ip link set card0 address 02:aa:00:00:00:01 up
br0_make
echo '{"interfaces":[{"name":"br0","type":"bridge","status":"enabled","interfaces":["card0"]}]}' >/boot/config/network.json
echo '{"enabled":true,"docker_net":{"mode":"ipvlan","config":[]}}' >/boot/config/docker.json
cat >/usr/local/bin/notify <<'N'
#!/bin/sh
echo "$*" >>/tmp/notify.log
N
# A virtual machine as libvirt would report it: a port on br0.
ip netns add vm
ip link add vnet0 type veth peer name eth0 netns vm
ip link set vnet0 master br0 up
ip netns exec vm ip link set eth0 address 52:54:00:00:00:07 up
ip netns exec vm ip addr add $VM/24 dev eth0
cat >/usr/local/bin/virsh <<'N'
#!/bin/sh
case "$3" in
list) echo debian ;;
domiflist) printf ' Interface   Type     Source   Model    MAC\n-----\n vnet0   bridge   br0   virtio   52:54:00:00:00:07\n' ;;
esac
N
chmod +x /usr/local/bin/notify /usr/local/bin/virsh
# Something beyond the router, as the internet is.
ip netns exec router ip addr add 203.0.113.1/32 dev lo
# A port the plugin must never touch.
ip link add stray0 type veth peer name stray1

note "the package"
mkdir /tmp/deb && cd /tmp/deb && ar x /in/p.deb && tar -xf data.tar.xz -C / && tar -xf control.tar.xz && cd /
is "the program is installed" test -x $P
is "prerm is in the package" grep -q 'mos-lan-bridge stop' /tmp/deb/prerm

dockerd_up
isnt "control: no TCP port is open" sh -c 'ss -Htln | grep -q .'
is "busybox loaded" docker load -i /in/busybox.tar
IMG=$(docker images --format "{{.Repository}}:{{.Tag}}" | head -n 1)
docker network create -d ipvlan --subnet=192.168.50.0/24 --gateway=$ROUTER -o parent=br0 br0 >/dev/null
run() { local n=$1; shift; docker run -d --name "$n" --restart always --stop-signal KILL --network br0 "$@" "$IMG" sleep 100000 >/dev/null; }
run web --ip $WEB --network-alias www
run auto
docker create --name sleeper --stop-signal KILL --network br0 --ip 192.168.50.60 "$IMG" sleep 100000 >/dev/null
MAC=$(br0_mac) NET=$(server_net)

# Containers on Docker's other bridges: br0 becomes one of Docker's bridges, and
# Docker keeps its bridges apart.
docker network create other >/dev/null
docker run -d --name o1 --restart always --stop-signal KILL --network bridge "$IMG" sleep 100000 >/dev/null
docker run -d --name o2 --restart always --stop-signal KILL --network other "$IMG" sleep 100000 >/dev/null
others() { # WHEN
	local c t
	for c in o1 o2; do
		for t in "$ROUTER" 203.0.113.1 "$VM"; do is "$1: $c on another bridge reaches $t" docker exec "$c" ping -c 1 -W 2 "$t"; done
	done
}
others "control, before anything"

note "install: nothing changes by itself"
is "install function" bash -c '. /in/functions && install'
is "boot function" bash -c '. /in/functions && mos_start'
is "still MOS's network" test "$(driver)" = ipvlan
isnt "no guard before anything is turned on" sh -c "$P status | jq -e .guard | grep -q true"
is "control: the router reaches web" from_router $WEB
isnt "control: the server does not reach web on ipvlan" png $WEB
is "status says cut" sh -c "$P status | jq -e '.members[] | select(.name==\"web\") | .state == \"cut\"'"
is "nothing refuses" sh -c "$P plan on | jq -e '.refusals == []'"

note "a published port is refused"
run pub -p 8080:80
is "refusal names it" sh -c "$P plan on | jq -e '.refusals[] | select(contains(\"pub\"))'"
isnt "on is refused" $P on "$(tok on)"
docker rm -f pub >/dev/null

note "a stale answer does nothing"
T=$(tok on); run late
isnt "refused" $P on "$T"
is "nothing changed" test "$(driver)" = ipvlan

note "a move that fails half way is taken back"
for i in 1 2 3 4; do run x$i; done
R=192.168.50.200/30
is "begun" $P on "$(tok on $R)" $R
is "the change ends" settled
is "taken back" test "$(phase)" = returned
is "the reason is kept" sh -c "jq -e '.error | contains(\"did not get the network\")' $CFG/move.json"
note "reason: $(jq -r .error $CFG/move.json | head -c 250)"
is "MOS's network again" test "$(driver)" = ipvlan
for c in web auto late x1 x2 x3 x4; do is "router reaches $c after the failure" from_router "$(addr_of $c)"; done
is "web kept its address" test "$(addr_of web)" = $WEB
is "stopped container is on the network" sh -c "docker inspect sleeper | jq -e '.[0].NetworkSettings.Networks.br0'"
is "told" grep -q 'network is as before' /tmp/notify.log
for i in 1 2 3 4; do docker rm -f x$i >/dev/null; done

note "a move that is cut off"
$P on "$(tok on)" >/dev/null
W=$(pgrep -f "^$P work"); [ -n "$W" ] && kill -9 "$W"
note "after the kill: phase $(phase), driver $(driver 2>&1), killed '$W'"
if [ "$(phase)" = running ]; then
	is "start takes it back" $P start
	is "ends" settled
	is "returned" test "$(phase)" = returned
	is "MOS's network again" test "$(driver)" = ipvlan
	for c in web auto late; do is "router reaches $c after the cut" from_router "$(addr_of $c)"; done
else
	echo "SKIP cut off: the move had ended before the kill"
	$P back "$(tok back)" >/dev/null; settled
fi

note "the move"
is "begun" $P on "$(tok on 192.168.50.192/27)" 192.168.50.192/27
is "the change ends" settled
is "done" test "$(phase)" = "done"
is "a bridge network" on_br0
is "server address and route as before" test "$(server_net)" = "$NET"
is "br0 keeps its hardware address" test "$(br0_mac)" = "$MAC"
is "web kept its address" test "$(addr_of web)" = $WEB
is "alias kept" sh -c "docker inspect web | jq -e '.[0].NetworkSettings.Networks.br0.Aliases | index(\"www\")'"
A=$(addr_of auto)
is "auto got one from the range ($A)" sh -c "echo $A | grep -Eq '^192\.168\.50\.(19[2-9]|2[01][0-9]|22[0-3])$'"
for c in web auto late; do
	is "server reaches $c" png "$(addr_of $c)"
	is "router reaches $c" from_router "$(addr_of $c)"
	is "VM reaches $c" from_vm "$(addr_of $c)"
done
others "on"
is "server reaches the VM" png $VM
is "web reaches the server" docker exec web ping -c 1 -W 2 $SERVER
is "web reaches the router" docker exec web ping -c 1 -W 2 $ROUTER
is "the stopped one starts" docker start sleeper
is "and is reached" within 5 png 192.168.50.60
is "guard runs" sh -c "$P status | jq -e '.guard == true'"
is "status: web answers" sh -c "$P status | jq -e '.members[] | select(.name==\"web\") | .state == \"answers\"'"
is "status: the VM answers" sh -c "$P status | jq -e '.members[] | select(.kind==\"vm\") | .state == \"answers\"'"
$P status >/tmp/status.json
is "no errors on the page" jq -e '.errors == [] and .refusals == []' /tmp/status.json

note "control: MOS restarts the network and nothing guards"
$P stop
sleep 1
br0_restart
sleep 5
isnt "control: web stays off without the guard" png $WEB
isnt "control: so does the VM" png $VM
note "the guard starts"
is "start" $P start
is "web is back" within 15 png $WEB
is "the VM is back" within 5 png $VM

note "MOS restarts the network with the guard running"
br0_restart
t=$(date +%s%3N)
is "web is back" within 15 png $WEB
note "back after $(($(date +%s%3N) - t)) ms"
is "auto is back" within 5 png "$A"
is "the VM is back" within 5 png $VM
is "br0 keeps its hardware address" test "$(br0_mac)" = "$MAC"
others "after the network restart"
is "the repair is on the page" sh -c "$P status | jq -e '.last_repair.cause | contains(\"made again\")'"
is "and in a notification" grep -q 'Put back on br0' /tmp/notify.log
isnt "a port never seen on br0 is left alone" sh -c 'ip -o link show stray0 | grep -q master'

note "the record is overwritten, as by an install over an installed plugin"
echo '{ "on": false }' >$CFG/settings.json
rm $CFG/kept.json
is "the label says it is on" sh -c "$P status | jq -e '.on == true'"
br0_restart
is "web is back all the same" within 15 png $WEB
is "and the record is written again" within 10 jq -e '.on' $CFG/kept.json

note "Docker restarts, as when its settings are saved"
dockerd_down
sleep 6
dockerd_up
is "still a bridge network" within 30 on_br0
is "web is back" within 30 png $WEB
is "router reaches web" from_router $WEB
is "guard still runs" sh -c "$P status | jq -e '.guard == true'"

note "the network is removed, as when something else replaces it"
ids=$(docker ps -aq)
for c in $ids; do docker network disconnect -f br0 "$c" >/dev/null 2>&1; done
docker network rm br0 >/dev/null
is "br0 keeps the server's address" sh -c "ip -4 -o addr show br0 | grep -q $SERVER"
docker network create -d ipvlan --subnet=192.168.50.0/24 --gateway=$ROUTER -o parent=br0 br0 >/dev/null
is "made again as a bridge" within 40 on_br0
is "web is back with its address" within 20 png $WEB
is "the stopped one too" sh -c "docker inspect sleeper | jq -e '.[0].NetworkSettings.Networks.br0'"

note "the server restarts"
$P stop
dockerd_down
rm -rf /run/lan-bridge
ip link del br0
br0_make
ip link set vnet0 master br0
is "boot function" bash -c '. /in/functions && mos_start'
dockerd_up
is "after services" bash -c '. /in/functions && mos_start_after_services'
is "web is back" within 30 png $WEB
is "br0 keeps its hardware address" test "$(br0_mac)" = "$MAC"

note "network settings changed: the card out of the bridge"
echo '{"interfaces":[{"name":"card0","type":"ethernet","status":"enabled"}]}' >/boot/config/network.json
ip link del br0
ip addr add $SERVER/24 dev card0
ip route add default via $ROUTER dev card0
sleep 6
is "the guard waits, and says why" sh -c "$P status | jq -e '.waiting | contains(\"no bridge\")'"
is "the way back is refused, with the reason" sh -c "$P plan back | jq -e '.refusals[] | select(contains(\"No way back\"))'"
isnt "and so is a go at it" $P back "$(tok back)"
is "the network is still the bridge one" test "$(driver)" = bridge
isnt "no br0 was made for Docker" ip link show br0
# and the bridge again
ip addr flush dev card0
br0_make
ip link set vnet0 master br0
echo '{"interfaces":[{"name":"br0","type":"bridge","status":"enabled","interfaces":["card0"]}]}' >/boot/config/network.json
is "with br0 again, web is back" within 15 png $WEB
# No restart policy: it stayed stopped through the restarts of Docker.
is "the stopped one is still on the network, and starts" docker start sleeper

note "way back"
is "a bridge network" on_br0
is "way back" $P back "$(tok back)"
is "ends" settled
others "after the way back"
is "MOS's network again" test "$(driver)" = ipvlan
is "parent br0" sh -c "docker network inspect br0 | jq -e '.[0].Options.parent == \"br0\"'"
for c in web auto late sleeper; do is "router reaches $c" within 10 from_router "$(addr_of $c)"; done
isnt "as before: the server does not reach web" png $WEB
is "web's address as before" test "$(addr_of web)" = $WEB
is "server address and route as before" test "$(server_net)" = "$NET"
isnt "guard ended" sh -c "$P status | jq -e '.guard == true'"

note "a network somebody made since a failed change is kept"
$P on "$(tok on)" >/dev/null
is "on" settled
$P stop
jq '.phase = "failed" | .stopped = true | .error = "test"' $CFG/move.json >/tmp/move.json && cp /tmp/move.json $CFG/move.json
for c in $(docker ps -aq); do docker network disconnect -f br0 "$c" >/dev/null 2>&1; done
docker network rm br0 >/dev/null
docker network create -d ipvlan --label mine=1 --subnet=192.168.50.0/24 --gateway=$ROUTER -o parent=br0 br0 >/dev/null
is "web is put on it by hand" docker network connect --ip $WEB br0 web
own=$(docker network inspect -f '{{.Id}}' br0)
$P plan keep >/tmp/keep.json
is "the question lists web on it and auto off it" jq -e '([.containers[] | select(.name=="web").state] == ["on br0"]) and ([.containers[] | select(.name=="auto").state] == ["not on br0"])' /tmp/keep.json
is "kept" $P keep "$(jq -r .token /tmp/keep.json)"
is "the change is closed" test "$(phase)" = kept
is "the plugin is off, without a guard" sh -c "$P status | jq -e '.on == false and .guard == false'"
is "the person's network is untouched" test "$(docker network inspect -f '{{.Id}}' br0)" = "$own"
is "web is on it" test "$(addr_of web)" = $WEB
is "router reaches web" within 10 from_router $WEB
is "turning on again from it works" $P on "$(tok on)"
is "ends" settled
is "done" test "$(phase)" = "done"
is "server reaches web" within 10 png $WEB
$P back "$(tok back)" >/dev/null
is "and back to MOS's network" settled
for c in auto late sleeper; do docker network inspect -f '{{range .Containers}}{{.Name}} {{end}}' br0 | grep -qw $c || docker network connect br0 $c; done

note "uninstall"
$P on "$(tok on)" >/dev/null
is "on" settled
is "server reaches web" within 10 png $WEB
is "prerm" sh /tmp/deb/prerm
is "uninstall function" bash -c '. /in/functions && uninstall'
is "MOS's network again" test "$(driver)" = ipvlan
for c in web auto late sleeper; do is "router reaches $c" within 10 from_router "$(addr_of $c)"; done
isnt "no program of the plugin runs" pgrep -f "^$P"

echo "SKIP Docker's firewall between ports of br0: this host does not pass bridged packets through it (br_netfilter), so a check here would prove nothing"
[ -s /tmp/notify.log ] && { note "notifications"; cut -c 1-200 /tmp/notify.log; }
echo "passed $pass, failed $fail"
[ "$fail" = 0 ]
