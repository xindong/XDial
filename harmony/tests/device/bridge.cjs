const native = require(process.argv[2]);
const assert = require('node:assert/strict');
const snapshot = JSON.stringify({
  name: 'lo0', type: 'other', facts: { mtu: 16384, addresses: ['127.0.0.1/8'] }
});
(async () => {
  assert.throws(() => native.create(), /invalid client identity/);
  assert.throws(() => native.create('0.1.0', 'HarmonyOS 6', null), /invalid client identity/);
  for (let i = 0; i < 80; i++) {
    const id = native.create('0.1.0', 'HarmonyOS 6', 'phone');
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
  const id = native.create('0.1.0', 'HarmonyOS 6', 'phone');
  assert.throws(() => native.recover(id, 'false'));
  await assert.rejects(native.recover(id, true), /invalid active/);
  await assert.rejects(native.probeCountry(id), /country unavailable/);
  await assert.rejects(native.probeEgress(id), /egress probe unavailable/);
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
// iOS mobile v1 requires arrays even when a standalone profile has no rules.
for (const rules of [undefined, null, []]) {
  const raw = JSON.stringify({ ...JSON.parse(profile), rule_sets: rules });
  const body = JSON.parse(native.document(raw, 'export', '', 0)).profile;
  for (const key of ['lines', 'rule_sets', 'scenarios', 'subscriptions']) assert.ok(Array.isArray(body[key]), key);
  assert.deepEqual(body.rule_sets, []);
  assert.equal(body.active_scenario_id, 'd');
}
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

const routes = JSON.parse(both);
routes.scenarios.push({ id: 'office', name: 'Office', default_line_id: 'two' });
const home = JSON.parse(native.document(JSON.stringify(routes), 'view', '', 2));
assert.equal(home.selected, 'office');
assert.equal(home.lineCount, routes.lines.length);
assert.equal(home.ruleCount, routes.rule_sets?.length || 0);
assert.deepEqual(home.cards.map(card => card.account), ['', 'two']);
assert.deepEqual(home.scenarios.map(item => item.id), ['d', 'office']);
assert.deepEqual(home.accounts, accounts(both));
assert.doesNotMatch(JSON.stringify(home), /fixture|example\.org|vpn_password|vpn_server/);
console.log('Harmony home projection and saved selection passed');
const scenes = JSON.stringify(routes);
const action = (raw, cmd, selection = 0) => native.document(raw, 'edit', JSON.stringify(cmd), selection);
const created = action(scenes, { action:'create', name:'Work', line_id:'direct' }, 2);
const editor = native.document(created, 'editor', 'office', 0);
assert.doesNotMatch(editor, /alice|fixture|example\.org/);
assert.equal(JSON.parse(editor).selected, 'office');
const added = JSON.parse(created).scenarios.at(-1).id;
const withWifi = (raw, id, ssids, countries, place) => native.document(raw, 'set_conditions',
  JSON.stringify({id, ssids, countries, place}), 0);
const place = {latitude: 10, longitude: 20};
const registered = withWifi(scenes, 'office', 'Office', 'CN', place);
const linked = withWifi(registered, 'office', 'Office\nGuest', 'CN', place);
assert.deepEqual(JSON.parse(native.document(linked, 'conditions', 'office', 0)),
  {ssids:['Office','Guest'],countries:['CN']});
assert.equal(JSON.parse(native.document(linked, 'places', '', 0)).office.latitude, 10);
assert.equal(JSON.parse(native.document(linked, 'auto_pick', '{"ssid":"Guest"}', 0)).scenario_id, 'office');
assert.throws(() => withWifi(linked, 'd', 'Guest', ''));
const directWifi = withWifi(created, added, 'Guest', '');
assert.equal(JSON.parse(directWifi).scenarios.at(-1).default_line_id, 'direct');
assert.equal(JSON.parse(native.document(directWifi, 'auto_pick', '{"ssid":"Guest"}', 0)).scenario_id, added);
console.log('Harmony Wi-Fi links, Direct defaults and condition preservation passed');
const renamed = action(created, { action:'rename', id:added, name:'New' });
const changed = action(renamed, { action:'default', id:added, line_id:'one' });
assert.equal(JSON.parse(changed).scenarios.at(-1).default_line_id, 'one');
assert.throws(() => action(changed, { action:'delete', id:'office' }));
assert.equal(JSON.parse(action(changed, { action:'delete', id:added })).scenarios.length, 2);
const exported = native.document(scenes, 'export', '', 2);
assert.doesNotMatch(exported, /alice|bob|fixture|vpn_password|vpn_username/);
const restored = native.document(exported, 'import', '', 0);
native.validateProfile(restored);
assert.equal(JSON.parse(restored).active_scenario_id, 'office');
assert.throws(() => native.document('{"format":"unknown","profile":{}}', 'import', '', 0));
console.log('Harmony scenario editing and credential-free export passed');

const resource = (raw, op, draft) => native.document(raw, op, JSON.stringify(draft), 0);
const line = {id:'one', type:'vpn', name:'Renamed', server:'one.example.org', username:'alice', enabled:true};
const updated = resource(both, 'line_edit', line);
assert.equal(JSON.parse(updated).lines[1].vpn_password, 'fixture-a');
assert.throws(() => resource(both, 'line_edit', {...line, server:'new.example.org'}));
assert.throws(() => resource(both, 'line_edit', {...line, username:'changed'}));
assert.throws(() => resource(scenes, 'line_delete', {...line, id:'two'}));
assert.throws(() => resource(profile, 'line_delete', {id:'direct',type:'direct'}));
const rule = {id:'trial', name:'Trial', type:'manual', domains:'example.org', enabled:true, creating:true};
const withRule = resource(profile, 'rule_edit', rule);
assert.equal(JSON.parse(native.document(withRule, 'export', '', 0)).profile.rule_sets[0].id, rule.id);
assert.throws(() => resource(profile, 'rule_edit', {...rule, id:'xdial-connectivity-direct'}));
const newScene = action(withRule, {action:'create', name:'Trial', line_id:'direct'});
const sceneID = JSON.parse(newScene).scenarios.at(-1).id;
const bound = action(newScene, {action:'bind', id:sceneID, rule_id:rule.id, line_id:'direct'});
assert.throws(() => resource(bound, 'rule_delete', {...rule, creating:false}));
const unbound = action(bound, {action:'unbind', id:sceneID, rule_id:rule.id});
const withoutRule = resource(unbound, 'rule_delete', {...rule, creating:false});
assert.equal(JSON.parse(withoutRule).rule_sets.length, 0);
console.log('Harmony line and rule editing, credential retention and reference protection passed');
