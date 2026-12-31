// The page's own logic, apart from Vue so that it can be tested.

// What the server sees of a container or VM. The tooltip starts with the label.
export const STATES = {
  answers: { label: 'Reachable', icon: 'mdi-check-circle', colour: 'success', tip: 'Reachable: it answered a ping from the server just now.' },
  silent: { label: 'No answer', icon: 'mdi-help-circle', colour: 'warning', tip: 'No answer: its port is on br0, but it did not answer a ping from the server. Ex. a firewall inside it that drops pings.' },
  off: { label: 'Off br0', icon: 'mdi-lan-disconnect', colour: 'error', tip: 'Off br0: its port is not on the bridge, so it has no network. The guard puts it back within seconds; "Check now" does it at once.' },
  cut: { label: 'Server cannot reach', icon: 'mdi-wall', colour: 'grey', tip: 'Server cannot reach: on MOS\'s ipvlan or macvlan network the server and its containers never reach each other. This is how those networks work, not a fault.' },
  unknown: { label: 'Address not seen', icon: 'mdi-circle-outline', colour: 'grey', tip: 'Address not seen: the VM is on br0, but the server has not talked to it yet, so its address is not known here. Look in your router.' },
  stopped: { label: 'Stopped', icon: 'mdi-stop-circle-outline', colour: 'grey', tip: 'Stopped: not running. It keeps its place on the network and gets it at the next start.' },
};

export const DRIVERS = {
  bridge: 'bridge on br0: server, containers and VMs reach each other',
  ipvlan: 'ipvlan (MOS\'s own): the server and its containers do not reach each other',
  macvlan: 'macvlan (MOS\'s own): the server and its containers do not reach each other',
};

export const when = (t) => new Date(t).toLocaleString();

export const isOn = (s) => Boolean(s.network?.on_br0);

// The one sentence at the top.
export function headline(s) {
  if (s.aside) return { type: 'info', text: s.aside };
  if (s.busy) return { type: 'info', text: 'A change is running. Each container is without network for a moment; this page follows.' };
  if (s.cut_off) return { type: 'error', text: 'A change was cut off, ex. by a restart. Press "Check now": the network of before is put back.' };
  if (s.docker_error) return { type: 'warning', text: `Docker does not answer, so nothing is known about containers. Switch it on under Settings, Docker. (${s.docker_error})` };
  if (s.shim && (s.on || isOn(s))) return { type: 'error', text: s.shim };
  if (s.last_change?.phase === 'failed' && s.last_change.stopped) return { type: 'error', text: 'A change failed and stopped: somebody has set up Docker\'s network br0 since, so it is left alone. Remove that network and press "Try to restore", or press "Keep my network".' };
  if (!s.on && s.last_change?.phase === 'kept') return { type: 'info', text: 'Off: you kept your own network br0. This plugin changes nothing and keeps nothing.' };
  if (s.on && s.waiting) return { type: 'warning', text: `The guard waits: ${s.waiting}. It goes on by itself when br0 is complete again.` };
  if (isOn(s)) {
    const off = s.members.filter((m) => m.state === 'off');
    if (off.length) return { type: 'error', text: `Without network: ${off.map((m) => m.name).join(', ')}.` };
    if (!s.on) return { type: 'warning', text: 'The network is a bridge on br0, but this plugin is not keeping it: after MOS restarts the network, containers lose it. Press "Turn on".' };
    if (!s.guard) return { type: 'error', text: 'The guard is not running: after MOS restarts the network, containers lose it. Press "Check now".' };
    return { type: 'success', text: 'On: containers, the server and VMs on br0 reach each other, and the plugin keeps it so.' };
  }
  if (s.on) {
    // With containers on MOS's network the guard leaves it alone.
    if (s.network && s.members.some((m) => m.state === 'cut' || (m.state === 'stopped' && m.kind === 'container'))) {
      return { type: 'error', text: 'Turned on, but MOS\'s own network br0 is back with containers on it, so the guard leaves it as it is and the server does not reach them. "Turn on" moves them, and those listed as off br0, to the bridge again; "Way back" stays on MOS\'s network.' };
    }
    return { type: 'warning', text: 'Turned on, but the network br0 is not there as a bridge at the moment. The guard makes it again after a few seconds.' };
  }
  if (s.refusals.length) return { type: 'warning', text: 'It cannot be turned on here yet. The reasons are below; nothing has been changed.' };
  return { type: 'info', text: 'Off: nothing has been changed. The server cannot reach containers that have their own address on your network.' };
}

// The last change, when it did not go through.
export function failure(s) {
  const c = s.last_change;
  if (!c || !['returned', 'failed'].includes(c.phase)) return null;
  return {
    type: c.phase === 'failed' ? 'error' : 'warning',
    text: `${when(c.time)}: ${c.phase === 'failed' ? 'a change failed and was not fully taken back' : 'a change was not made, the network is as before'}. Reason: ${c.error}`,
  };
}

export function question(plan) {
  const n = plan.containers.length;
  const many = n === 1 ? '1 container' : `${n} containers`;
  if (plan.op === 'keep') {
    return {
      title: 'Keep your own network?',
      text: `LAN Bridge turns itself off. Nothing is changed: Docker's network br0 stays as it is now (${plan.from_driver}, ${plan.subnet}), and so does each container listed here.`,
      yes: 'Keep my network',
    };
  }
  if (plan.op === 'on') {
    return {
      title: n ? `Move ${many} to a bridge on br0?` : 'Make the container network a bridge on br0?',
      text: `Docker's network br0 becomes a bridge network on the server's own br0 (network ${plan.subnet}, router ${plan.gateway}${plan.range ? `, Docker's range ${plan.range}` : ''}). The name stays br0, so container settings stay as they are. A way back is saved before anything changes.`,
      yes: n ? 'Move them' : 'Turn on',
    };
  }
  return {
    title: n ? `Move ${many} back to MOS's network?` : 'Go back to MOS\'s network?',
    text: 'Docker gets MOS\'s own network again, as it was before the plugin.',
    yes: 'Go back',
  };
}

// What the question's table says of a container's address.
export function planAddress(op, c) {
  if (op === 'keep') return c.address || 'none';
  if (!c.address) return 'given at start';
  return `${c.address}${c.fixed ? ' (stays)' : ' (given by Docker, may change)'}`;
}

// The extra parameters that give a container IPv6 from the router, proved on
// MOS 0.x in our lab. IFNAME is literal: Docker fills it in.
export function ipv6Line(address) {
  return `--network name=br0,ip=${address || '<ADDRESS>'},driver-opt=com.docker.network.endpoint.sysctls=net.ipv6.conf.IFNAME.disable_ipv6=0`;
}
