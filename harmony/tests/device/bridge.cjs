const native = require(process.argv[2]);
const assert = require('node:assert/strict');
const snapshot = JSON.stringify({
  name: 'lo0', type: 'other', facts: { mtu: 16384, addresses: ['127.0.0.1/8'] }
});
(async () => {
  for (let i = 0; i < 80; i++) {
    const id = native.create();
    assert(native.network(id, snapshot) > 0);
    assert.throws(() => native.network(id, '{'));
    assert.throws(() => native.network(id, snapshot + '\0'));
    assert.throws(() => native.network(id + 0.5, snapshot));
    assert.equal(native.network(id, ''), 0);
    await native.release(id);
    await assert.rejects(native.release(id), /invalid core handle/);
    assert.throws(() => native.network(id, snapshot));
  }
  console.log('NODE_ABI_OK 80');
  const id = native.create();
  await assert.rejects(native.recover(id), /invalid active/);
  await assert.rejects(native.selectScenario(id, 1), /scenario switch failed/);
  for (const bad of [0, -1, 1.5, Infinity, NaN, '2', 2147483648]) {
    assert.throws(() => native.selectScenario(id, bad), /invalid scenario/);
  }
  assert.deepEqual(JSON.parse(native.traffic(id)), {upload_bytes: 0, download_bytes: 0});
  // Argument errors throw synchronously; core errors reject the returned promise.
  for (const bad of [-1, 0, 0.5, NaN, Infinity, 2147483648, '1']) {
    assert.throws(() => native.start(id, bad), /invalid TUN fd/);
  }
  assert.throws(() => native.prepare(id, 1), /invalid VPN request/);
  assert.throws(() => native.prepare(id), /invalid core arguments/);
  await assert.rejects(native.start(id, 1), /invalid prepared/);
  await assert.rejects(native.prepare(id, '{}'), /invalid VPN parameters/);
  await assert.rejects(native.prepare(id, '{'), /invalid VPN request/);
  // The handle is free again after each completed call.
  await assert.rejects(native.prepare(id, '{}'), /invalid VPN parameters/);
  await native.release(id);
  assert.throws(() => native.traffic(id));
  await assert.rejects(native.prepare(id, '{}'), /invalid VPN handle/);
  await assert.rejects(native.start(id, 1), /invalid prepared/);
  console.log('VPN_ABI_OK');
})().catch(error => {
  console.error(error);
  process.exit(1);
});

const profile = '{"lines":[{"id":"direct","type":"direct","enabled":true}],"scenarios":[{"id":"d","default_line_id":"direct"}],"active_scenario_id":"d"}';
native.validateProfile(profile);
for (const input of [profile + '\0', 'secret', profile + ' '.repeat(65536),
  profile.replace('"active_scenario_id":"d"', '"active_scenario_id":"missing"')]) {
  assert.throws(() => native.validateProfile(input), error => !error.message.includes('secret'));
}
const enterprise = JSON.parse(profile);
for (const id of ['one', 'two']) {
  enterprise.lines.push({id, type:'vpn', enabled:true, vpn_server:id+'.example.org'});
}
const edit = (raw, id, username, password) =>
  native.document(raw, 'account', JSON.stringify({id, username, password}), 0);
const accounts = raw => JSON.parse(native.document(raw, 'accounts', '', 0));
const first = edit(JSON.stringify(enterprise), 'one', 'alice', 'fixture-a');
const both = edit(first, 'two', 'bob', 'fixture-b');
assert.deepEqual(accounts(both).map(a => a.user), ['alice', 'bob']);
assert.doesNotMatch(JSON.stringify(accounts(both)), /fixture|example.org/);
assert.equal(edit(both, 'two', '', ''), first);
assert.throws(() => edit(first, 'one', '', 'fixture'), /document action failed/);
assert.throws(() => edit(first, 'direct', 'alice', 'fixture'));
assert.throws(() => native.document(first, 'account', '{}', 9));
assert.throws(() => native.document(first, 'accounts', '\0', 0));
console.log('Harmony enterprise account isolation and redaction passed');
