<!-- LAN Bridge: containers, the server and VMs on one bridge, read from the live system. -->
<template>
  <v-container class="pa-0">
    <v-alert v-if="error" type="error" class="mb-4" closable @click:close="error = ''"><span class="lines">{{ error }}</span></v-alert>
    <v-alert v-if="readError" type="error" class="mb-4"><span class="lines">{{ readError }}</span></v-alert>

    <template v-if="status">
      <v-card class="mb-4">
        <v-card-title>Now</v-card-title>
        <v-card-text>
          <v-alert :type="head.type" variant="tonal" density="compact" class="mb-3" role="status">{{ head.text }}</v-alert>
          <v-alert v-if="failed" :type="failed.type" variant="tonal" density="compact" class="mb-3"><span class="lines">{{ failed.text }}</span></v-alert>
          <div v-if="failed?.type === 'error'" class="mb-3">
            <span class="with-help">
              <v-btn color="primary" variant="flat" :loading="working" :disabled="busy" @click="checkNow">Try to restore</v-btn>
              <Help :text="status.last_change?.stopped ? STOPPED_RESTORE : 'Puts the containers back on the network they were on before that change. The guard also tries by itself, at longer intervals. No new change is possible until this worked.'" />
            </span>
            <span v-if="status.last_change?.stopped" class="with-help ml-4">
              <v-btn variant="outlined" class="soft" :disabled="busy" @click="ask('keep')">Keep my network…</v-btn>
              <Help text="For a network br0 you set up yourself: the plugin turns itself off and changes nothing. First lists the containers and asks." />
            </span>
          </div>
          <v-alert v-for="e in status.errors" :key="e" type="error" variant="tonal" density="compact" class="mb-3">{{ e }}</v-alert>
          <template v-if="!status.aside">
            <div v-if="status.refusals.length && !isOn(status)" class="mb-3">
              <p class="mb-1">Why not, and what to do:</p>
              <ul class="rules"><li v-for="r in status.refusals" :key="r">{{ r }}</li></ul>
            </div>
            <v-alert v-else-if="warnings.length" type="warning" variant="tonal" density="compact" class="mb-3">
              <p class="mb-1">The server is no longer as this plugin was tested. It keeps the network, but check:</p>
              <ul class="rules"><li v-for="r in warnings" :key="r">{{ r }}</li></ul>
            </v-alert>
            <dl class="facts">
              <template v-if="status.network">
                <dt>Container network</dt>
                <dd>br0, {{ DRIVERS[status.network.driver] || status.network.driver }}</dd>
                <dt>Your network</dt>
                <dd>{{ status.network.subnet }}, router {{ status.network.gateway }}, server {{ status.server_address }}</dd>
                <dt>Docker's range</dt>
                <dd>{{ status.network.range || 'None: Docker picks from the whole network for a container without an address.' }}</dd>
              </template>
              <template v-if="status.on">
                <dt>Guard</dt>
                <dd>{{ status.guard ? 'Running: ports of containers and VMs that fall off br0 are put back. After MOS restarts the network they are without it for a few seconds (up to 5 when measured on MOS).' : 'Not running. Press "Check now".' }}</dd>
                <dt>Last repair</dt>
                <dd v-if="status.last_repair">{{ when(status.last_repair.time) }}: {{ status.last_repair.cause }}. Put back: {{ status.last_repair.what.join(', ') }}. {{ status.repairs }} since the server started.</dd>
                <dd v-else>None since the server started.</dd>
              </template>
            </dl>
            <Field v-if="!isOn(status) && !status.refusals.length" v-slot="{ note }" id="f-range" label="Docker's range (optional)" note="Docker does not ask your router's DHCP: a container without an address of its own gets the first one Docker thinks free, which may belong to another device. Give a range your router does not hand out (see its DHCP settings), ex. 192.168.1.192/27 for .192 to .223. Empty: the whole network, as MOS does now.">
              <v-text-field id="f-range" v-model.trim="range" placeholder="192.168.1.192/27" density="compact" variant="outlined" hide-details :aria-describedby="note" />
            </Field>
            <div class="buttons">
              <span v-if="!isOn(status) || !status.on" class="with-help">
                <v-btn color="primary" variant="flat" :disabled="busy || status.refusals.length > 0" @click="ask('on')">Turn on…</v-btn>
                <Help text="First shows which containers would move, with their addresses. Nothing changes until you answer." />
              </span>
              <span v-if="status.on || isOn(status)" class="with-help">
                <v-btn variant="outlined" class="soft" :disabled="busy" @click="ask('back')">Way back…</v-btn>
                <Help text="Gives Docker MOS's own network again and moves the containers back. Asks first. Do this before uninstalling." />
              </span>
              <span v-if="status.on || status.cut_off" class="with-help">
                <v-btn variant="outlined" class="soft" :loading="working" :disabled="busy" @click="checkNow">Check now</v-btn>
                <Help text="Looks at br0 and Docker's network, puts back what is missing and starts the guard if it is not running. It also happens by itself." />
              </span>
            </div>
          </template>
        </v-card-text>
      </v-card>

      <v-card v-if="!status.aside" class="mb-4">
        <v-card-title>Containers and VMs on br0</v-card-title>
        <v-card-text>
          <p v-if="!status.members.length" class="small">None yet. A container joins with network br0 in its settings on the Docker page, a VM with a network card on the bridge br0.</p>
          <template v-else>
            <ul class="legend" aria-label="What the states mean">
              <li v-for="s in used" :key="s"><State :kind="STATES" :state="s" /></li>
            </ul>
            <p class="small mb-2">A container's row opens how to give it an address.</p>
            <table>
              <thead><tr><th>Name</th><th>Kind</th><th>Address</th><th>State</th><th><span class="sr">Open</span></th></tr></thead>
              <tbody>
                <tr v-for="m in status.members" :key="m.kind + m.name + m.port" :class="{ act: m.kind === 'container' }" :tabindex="m.kind === 'container' ? 0 : undefined"
                  :aria-label="m.kind === 'container' ? `${m.name}: show how to set its address` : undefined"
                  @click="pick(m)" @keydown.enter.self.prevent="open(m)" @keydown.space.self.prevent="open(m)">
                  <td data-label="Name"><strong>{{ m.name }}</strong></td>
                  <td data-label="Kind">{{ m.kind === 'vm' ? 'VM' : 'Container' }}</td>
                  <td data-label="Address" class="long">{{ m.address || 'not known' }}<span v-if="m.kind === 'container' && m.address" class="small"> ({{ m.fixed ? 'set by you' : 'given by Docker' }})</span></td>
                  <td data-label="State"><State :kind="STATES" :state="m.state" /></td>
                  <td class="more"><v-icon v-if="m.kind === 'container'" icon="mdi-chevron-right" /></td>
                </tr>
              </tbody>
            </table>
          </template>
        </v-card-text>
      </v-card>

      <v-card v-if="!status.aside" class="mb-4">
        <v-card-title>Addresses</v-card-title>
        <v-card-text>
          <p class="mb-2">IPv4: set a container's address in its settings on the Docker page (network br0, then the custom IP field, ex. 192.168.1.50), or leave it to Docker's range. Docker never asks your router, so choose addresses the router does not hand out. On br0 each container has a hardware address of its own.</p>
          <p class="mb-2">Every port of a container on br0 is reachable from your network, as on MOS's ipvlan network: Docker's firewall does not filter these. <a :href="BRIDGE_DOC" target="_blank" rel="noopener noreferrer" title="Opens in a new tab">Docker's bridge network</a></p>
          <h3 class="sub">IPv6 from the router</h3>
          <p class="mb-2">IPv6 is automatic by default: the router gives the address. {{ status.ipv6 ? 'Your router gives the server IPv6.' : 'The server has no public IPv6 address at the moment, so containers would get none either.' }} A container on br0 gets it only when this line is in its "Extra parameters" and both the network field and the custom IP field of its settings are left empty.</p>
          <Field v-slot="{ note }" id="f-v6" label="Container name" note="Picks the container whose present IPv4 address goes into the line. The word IFNAME stays as written: Docker fills it in.">
            <v-select id="f-v6" v-model="v6name" :items="containers" density="compact" variant="outlined" hide-details :aria-describedby="note" no-data-text="No container on br0 yet" />
          </Field>
          <p class="code mt-2"><code>{{ ipv6Line(v6address) }}</code></p>
          <p class="small mt-2">The address changes when the container is started again, and when your provider changes your prefix. For one that stays the same across starts, add <code>--sysctl net.ipv6.conf.default.stable_secret=</code> with a random address of your own making (<a :href="RFC + 'rfc7217'" target="_blank" rel="noopener noreferrer" title="Opens in a new tab">RFC 7217</a>).</p>
          <p class="small mt-2">Fixed IPv6 addresses are usually not needed: IPv6 devices get their address from the router and can keep the same one (<a :href="RFC + 'rfc4862#section-3'" target="_blank" rel="noopener noreferrer" title="Opens in a new tab">RFC 4862</a>, RFC 7217). A fixed public address stops working when your provider changes your prefix. If you need a fixed one, use a local address, ex. fd12:3456:789a::10 (<a :href="RFC + 'rfc4193'" target="_blank" rel="noopener noreferrer" title="Opens in a new tab">RFC 4193</a>).</p>
        </v-card-text>
      </v-card>
    </template>
    <p v-else-if="!error && !readError">Reading…</p>

    <v-dialog :model-value="Boolean(shown)" max-width="640" aria-labelledby="con-title" @update:model-value="shown = null">
      <v-card v-if="shown">
        <v-card-title id="con-title" class="text-wrap">{{ shown.name }}</v-card-title>
        <v-card-text>
          <p class="mb-2">{{ shown.address ? `Address now: ${shown.address}, ${shown.fixed ? 'set by you' : 'given by Docker from its range, so it can change'}.` : 'It has no address until it runs.' }}</p>
          <p class="mb-2">To fix it: Docker page, edit {{ shown.name }}, network br0, custom IP, ex. {{ shown.address || '192.168.1.50' }}. Pick one your router does not hand out.</p>
          <p class="mb-1">For IPv6 from the router, instead leave network and custom IP empty and add to "Extra parameters":</p>
          <p class="code"><code>{{ ipv6Line(shown.address) }}</code></p>
        </v-card-text>
        <v-card-actions><v-spacer /><v-btn class="soft" variant="text" @click="shown = null">Close</v-btn></v-card-actions>
      </v-card>
    </v-dialog>

    <v-dialog :model-value="Boolean(plan)" max-width="640" aria-labelledby="ask-title" @update:model-value="plan = null">
      <v-card v-if="plan">
        <v-card-title id="ask-title" class="text-wrap">{{ plan.refusals.length ? 'This cannot be done yet' : question(plan).title }}</v-card-title>
        <v-card-text>
          <ul v-if="plan.refusals.length" class="rules"><li v-for="r in plan.refusals" :key="r">{{ r }}</li></ul>
          <template v-else>
            <p class="mb-2">{{ question(plan).text }}</p>
            <table v-if="plan.containers.length" class="mb-2">
              <thead><tr><th>Container</th><th>Address</th><th>State</th></tr></thead>
              <tbody>
                <tr v-for="c in plan.containers" :key="c.name">
                  <td data-label="Container"><strong>{{ c.name }}</strong></td>
                  <td data-label="Address">{{ planAddress(plan.op, c) }}</td>
                  <td data-label="State">{{ c.state }}</td>
                </tr>
              </tbody>
            </table>
            <p v-for="n in plan.notes" :key="n" class="small mb-1">{{ n }}</p>
          </template>
        </v-card-text>
        <v-card-actions class="flex-wrap">
          <v-spacer />
          <v-btn class="soft" variant="text" @click="plan = null">{{ plan.refusals.length ? 'Close' : 'Cancel' }}</v-btn>
          <v-btn v-if="!plan.refusals.length" color="primary" variant="flat" :disabled="working" @click="go">{{ question(plan).yes }}</v-btn>
        </v-card-actions>
      </v-card>
    </v-dialog>
  </v-container>
</template>

<script setup>
import { computed, onMounted, onUnmounted, ref } from 'vue';
import { program } from './api.js';
import Field from './Field.vue';
import Help from './Help.vue';
import State from './State.vue';
import { DRIVERS, failure, headline, ipv6Line, isOn, planAddress, question, STATES, when } from './view.js';

const BRIDGE_DOC = 'https://docs.docker.com/engine/network/drivers/bridge/';
const RFC = 'https://www.rfc-editor.org/rfc/';
const STOPPED_RESTORE = 'Puts the containers back on the network of before that change. It stops while a network br0 you set up is there: remove that one first. No new change is possible until the old one is closed.';

const status = ref(null);
const error = ref('');
// A failed reading of the state, gone with the next one that works.
const readError = ref('');
const working = ref(false);
const shown = ref(null);
const plan = ref(null);
const range = ref('');
const v6name = ref(null);
let timer;
let left = false;
// Counts the changes: an answer asked for before one must not overwrite its result.
let changes = 0;

const head = computed(() => headline(status.value));
const failed = computed(() => failure(status.value));
// What would refuse a turning on, once it is on; the shim is in the headline.
const warnings = computed(() => (isOn(status.value) ? status.value.refusals.filter((r) => r !== status.value.shim) : []));
const busy = computed(() => working.value || status.value.busy);
const used = computed(() => Object.keys(STATES).filter((k) => status.value.members.some((m) => m.state === k)));
const containers = computed(() => status.value.members.filter((m) => m.kind === 'container').map((m) => m.name));
const v6address = computed(() => status.value.members.find((m) => m.kind === 'container' && m.name === v6name.value)?.address);

const read = async () => {
  const at = changes;
  let s;
  try {
    s = await program('status');
  } catch (e) {
    // An answer to a question from before a change says nothing about now.
    if (at !== changes) return;
    status.value = null;
    readError.value = e.message;
    return;
  }
  if (at !== changes) return;
  status.value = s;
  readError.value = '';
};
// A change: its answer is the new state; after a failure the state is read again.
const change = async (...args) => {
  changes += 1;
  working.value = true;
  error.value = '';
  try {
    status.value = await program(...args);
  } catch (e) {
    error.value = e.message;
    await read();
  } finally {
    working.value = false;
  }
};

const ask = async (op) => {
  working.value = true;
  error.value = '';
  try {
    // Kept with the answer: the field can be edited while this is on its way.
    const asked = op === 'on' && range.value && !isOn(status.value) ? [range.value] : [];
    plan.value = { ...(await program('plan', op, ...asked)), asked };
  } catch (e) {
    error.value = e.message;
  } finally {
    working.value = false;
  }
};
const go = () => {
  const { op, token, asked } = plan.value;
  plan.value = null;
  return change(op, token, ...asked);
};
const checkNow = () => change('check');
const open = (m) => { if (m.kind === 'container') shown.value = m; };
// Text being selected stays selected.
const pick = (m) => { if (!window.getSelection()?.toString()) open(m); };

const watch = () => {
  if (left) return;
  timer = setTimeout(async () => {
    if (!working.value) await read();
    watch();
  }, 5000);
};

onMounted(async () => {
  await read();
  watch();
});
onUnmounted(() => {
  left = true;
  clearTimeout(timer);
});
</script>

<style scoped>
/* Text in a tinted box: the tint, border and icon carry the colour, the words are read like any other. */
:deep(.v-alert--variant-tonal .v-alert__content) { color: rgb(var(--v-theme-on-surface)); }
.small { font-size: 0.8125rem; }
.soft { color: color-mix(in srgb, rgb(var(--v-theme-primary)) 65%, rgb(var(--v-theme-on-surface))) !important; }
.long { min-width: 0; overflow-wrap: anywhere; }
.facts { display: grid; grid-template-columns: minmax(0, 12rem) minmax(0, 1fr); gap: 8px 16px; }
.facts dt { font-weight: 500; }
.facts dd { margin: 0; overflow-wrap: anywhere; }
.facts dd p { margin: 4px 0 0; }
.legend { display: flex; flex-wrap: wrap; gap: 4px 8px; list-style: none; padding: 0; margin: 0 0 12px; }
.rules { padding-left: 1.25rem; overflow-wrap: anywhere; }
.lines { white-space: pre-line; }
.buttons { display: flex; flex-wrap: wrap; gap: 8px 20px; margin-top: 12px; }
.with-help { display: inline-flex; align-items: center; gap: 4px; }
.code { overflow-wrap: anywhere; padding: 8px; border-radius: 6px; background: rgba(var(--v-theme-on-surface), 0.06); font-size: 0.8125rem; }
.sub { font-size: 1rem; margin: 16px 0 4px; }
a { color: color-mix(in srgb, rgb(var(--v-theme-primary)) 65%, rgb(var(--v-theme-on-surface))); }
.scroll { overflow-x: auto; }
table { width: 100%; border-collapse: collapse; }
th, td { text-align: left; padding: 10px 8px; border-bottom: 1px solid rgba(var(--v-border-color), var(--v-border-opacity)); vertical-align: middle; }
th { font-size: 0.8125rem; font-weight: 600; }
tbody tr:nth-child(even) { background: rgba(var(--v-theme-on-surface), 0.04); }
tr.act { cursor: pointer; }
tbody tr.act:hover, tr.act:focus-visible { background: rgba(var(--v-theme-on-surface), 0.09); }
tr.act:focus-visible { outline: 2px solid rgb(var(--v-theme-primary)); outline-offset: -2px; }
.more { width: 2rem; }
.sr { position: absolute; width: 1px; height: 1px; overflow: hidden; clip-path: inset(50%); white-space: nowrap; }
@media (max-width: 700px) {
  .facts { grid-template-columns: minmax(0, 1fr); gap: 2px; }
  .facts dd { margin-bottom: 8px; }
  thead { display: none; }
  table, tbody, tr, td { display: block; }
  tr { position: relative; padding: 8px 2.5rem 8px 4px; border-bottom: 1px solid rgba(var(--v-border-color), var(--v-border-opacity)); }
  td { display: flex; gap: 12px; padding: 3px 0; border: 0; }
  td[data-label]::before { content: attr(data-label); flex: 0 0 5rem; font-size: 0.8125rem; opacity: 0.8; }
  .more { position: absolute; right: 4px; top: 40%; }
}
</style>
