import assert from 'node:assert/strict';
import test from 'node:test';
import config from '../plugin.config.js';
import { failure, headline, ipv6Line, planAddress, question, STATES } from '../src/view.js';

const status = (more) => ({ aside: '', busy: false, docker_error: '', on: true, guard: true, waiting: '', refusals: [], members: [], network: { on_br0: true }, ...more });

test('the page has the version form MOS takes', () => {
  assert.equal(config.name, 'lan-bridge');
  assert.match(config.version, /^\d{4}\.\d{3,4}\.\d+$/);
});

test('success is said only when the network is kept and nothing is off br0', () => {
  assert.equal(headline(status()).type, 'success');
  assert.equal(headline(status({ members: [{ name: 'web', state: 'off' }] })).type, 'error');
  assert.equal(headline(status({ guard: false })).type, 'error');
  assert.match(headline(status({ cut_off: true })).text, /cut off/);
  assert.equal(headline(status({ on: false })).type, 'warning');
  assert.equal(headline(status({ waiting: 'there is no bridge br0' })).type, 'warning');
  assert.equal(headline(status({ network: null })).type, 'warning');
  assert.equal(headline(status({ docker_error: 'x' })).type, 'warning');
  assert.match(headline(status({ on: false, network: { on_br0: false }, refusals: ['x'] })).text, /cannot be turned on/);
  assert.match(headline(status({ on: false, network: { on_br0: false } })).text, /^Off: nothing has been changed/);
});

test('every state says its own name first', () => {
  for (const s of Object.values(STATES)) assert.ok(s.tip.startsWith(`${s.label}:`), s.label);
});

test('a change that did not go through is shown with its reason', () => {
  assert.equal(failure({ last_change: { phase: 'done' } }), null);
  assert.match(failure({ last_change: { phase: 'returned', time: 0, error: 'why' } }).text, /as before\. Reason: why/);
  assert.equal(failure({ last_change: { phase: 'failed', time: 0, error: 'why' } }).type, 'error');
});

test('the question counts the containers', () => {
  assert.match(question({ op: 'on', containers: [{}], subnet: 's', gateway: 'g' }).title, /Move 1 container /);
  assert.equal(question({ op: 'on', containers: [], subnet: 's', gateway: 'g' }).yes, 'Turn on');
  assert.equal(question({ op: 'back', containers: [{}, {}] }).title, 'Move 2 containers back to MOS\'s network?');
});

test('the IPv6 line is the one tried in the lab', () => {
  assert.equal(ipv6Line('192.168.1.233'), '--network name=br0,ip=192.168.1.233,driver-opt=com.docker.network.endpoint.sysctls=net.ipv6.conf.IFNAME.disable_ipv6=0');
});

test('the shim and a returned network are not called fine', () => {
  const on = { on: true, shim: '', guard: true, refusals: [], members: [], network: { on_br0: true } };
  assert.equal(headline(on).type, 'success');
  assert.equal(headline({ ...on, shim: 'the shim is installed' }).type, 'error');
  const mos = { ...on, network: { on_br0: false }, members: [{ kind: 'container', name: 'web', state: 'cut' }] };
  assert.match(headline(mos).text, /guard leaves it/);
  assert.match(headline({ ...mos, members: [] }).text, /makes it again/);
});

test('a kept network is asked about and said', () => {
  const q = question({ op: 'keep', containers: [{}], from_driver: 'macvlan', subnet: 's' });
  assert.equal(q.yes, 'Keep my network');
  assert.match(q.text, /turns itself off\. Nothing is changed/);
  assert.equal(planAddress('keep', { address: '1.2.3.4', fixed: true }), '1.2.3.4');
  assert.match(planAddress('on', { address: '1.2.3.4', fixed: true }), /stays/);
  assert.match(headline(status({ on: false, last_change: { phase: 'kept' } })).text, /kept your own network/);
  assert.equal(failure({ last_change: { phase: 'kept' } }), null);
  assert.match(headline(status({ on: false, last_change: { phase: 'failed', stopped: true } })).text, /Keep my network/);
});
