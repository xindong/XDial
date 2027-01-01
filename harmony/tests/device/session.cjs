// Exercise the real ArkTS controller with deterministic timers and OS replies.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const ts = require(process.argv[2]);
const timers = new Map();
let serial = 0, current = '', receipt = '', reply, query, view;
let stoppingID = '', interrupted = false, pendingRetry = false;
let processes = ['app'], starts = 0, stops = 0;
class Intent {
  current() { return current; }
  stopping() { return stoppingID; }
  requestStop(id) {
    assert.equal(id, current || stoppingID);
    stoppingID = id;
    current = '';
  }
  interrupted() { return interrupted; }
  interrupt(id, retry = false) {
    assert.equal(current, id);
    pendingRetry = retry;
    interrupted = true;
    current = receipt = '';
  }
  takeRetry() {
    if (!pendingRetry || current || stoppingID) return false;
    pendingRetry = false;
    return true;
  }
  begin() { interrupted = pendingRetry = false; return current = String(++serial); }
  clear(id) { assert.equal(id, current || stoppingID); stoppingID = current = receipt = ''; }
  confirmed(id) { return receipt === id; }
}
class SessionChannel {
  async listen(_, fn) { this.listens = (this.listens || 0) + 1; reply = fn; }
  send(_, data) { query = JSON.parse(data); }
  close() {}
}
const kit = {
  connection: { getAllNetsSync: () => [] },
  fileIo: { accessSync: () => false },
  hilog: { info() {}, warn() {}, error() {} },
  process: { pid: 10 }, Intent, SessionChannel, Scenarios: class { labels = []; selected = 0; },
  command: generation => ({ generation, request: String(++serial) }),
  vpnWant: (_, cmd) => cmd,
  appManager: { getRunningProcessInformation: async () => processes.map((processName, index) => ({ processName, pid: 10 + index })) },
  vpnExtension: {
    async startVpnExtensionAbility(cmd) { assert.equal(cmd.generation, current); starts++; },
    async stopVpnExtensionAbility() { assert.equal(current, ''); stops++; }
  }
};
function loadModule(name, imports) {
  const source = fs.readFileSync('harmony/app/entry/src/main/ets/' + name + '.ets', 'utf8');
  const js = ts.transpileModule(source, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 }
  }).outputText;
  const output = {};
  new Function('exports', 'require', js)(output, () => imports);
  return output;
}
const { ResourceDraft } = loadModule('pages/ResourceDraft', {});
for (const lines of [true, false]) {
  for (const name of [undefined, '', 'Named']) {
    const item = { id: 'test', type: lines ? 'vpn' : 'manual', enabled: true, name };
    const profile = JSON.parse(JSON.stringify({ lines: lines ? [item] : [], rule_sets: lines ? [] : [item] }));
    const draft = new ResourceDraft();
    assert.equal(draft.load(profile, lines, item.id), true);
    assert.equal(draft.name.trim(), name ?? '');
  }
}
for (const name of ['Language', 'ConnectionSettings', 'Notices', 'Diagnostics', 'DropDiagnostics', 'SessionKeepAlive', 'ExtensionBinding']) {
  Object.assign(kit, loadModule(name, kit));
}
const source = fs.readFileSync('harmony/app/entry/src/main/ets/SessionHost.ets', 'utf8');
const js = ts.transpileModule(source, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 }
}).outputText;
const api = {};
new Function('exports', 'require', 'setTimeout', 'clearTimeout', js)(
  api, () => kit, (fn, delay) => { timers.set(++serial, { fn, delay }); return serial; }, id => timers.delete(id));
function tick(expectedDelay) {
  assert.equal(timers.size, 1);
  const [id, { fn, delay }] = timers.entries().next().value;
  if (expectedDelay !== undefined) assert.equal(delay, expectedDelay);
  timers.delete(id);
  return fn();
}
function answer(cmd, epoch = 3) {
  reply(JSON.stringify({ ...cmd, phase: 'connected', epoch, network: 'wifi', upload: 1, download: 2 }));
}
async function open(ctx) {
  const host = new api.SessionHost('', 'app', state => view = state, ctx);
  host.show();
  await host.open();
  assert.equal(host.bus.listens, 1, 'cold launch must not subscribe again inside open');
  return host;
}
function testBinding(debug, sdkApiVersion, eligible) {
  // Run the real binding adapter with deterministic timers and platform callbacks.
  const attempts = [], disconnected = [], deadlines = new Map();
  let counter = 0;
  const bindModule = {};
  const bindingSource = fs.readFileSync('harmony/app/entry/src/main/ets/ExtensionBinding.ets', 'utf8');
  const bindingCode = ts.transpileModule(bindingSource, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 }
  }).outputText;
  new Function('exports', 'require', 'setTimeout', 'clearTimeout', bindingCode)(
    bindModule, () => ({ ...kit, deviceInfo: { sdkApiVersion } }), (fn, ms) => {
      assert.equal(ms, 3000);
      deadlines.set(++counter, fn);
      return counter;
    }, id => deadlines.delete(id));
  const ctx = {
    applicationInfo: {name: 'app', debug},
    connectServiceExtensionAbility(want, cb) {
      assert.equal(want.abilityName, 'XDialVpnAbility');
      assert.equal(want.parameters.bindOnly, true);
      assert.equal(want.parameters.request, undefined);
      attempts.push({want, cb});
      return attempts.length;
    },
    async disconnectServiceExtensionAbility(id) { disconnected.push(id); }
  };
  const Binding = bindModule.ExtensionBinding;
  new Binding().attach('no-context', Date.now());
  const binding = new Binding(ctx);
  binding.attach('old', Date.now() - 3000);
  assert.equal(attempts.length, 0);
  binding.attach('one', Date.now());
  binding.attach('one', Date.now());
  if (!eligible) {
    assert.equal(attempts.length, 0);
    assert.equal(deadlines.size, 0);
    return;
  }
  assert.equal(attempts.length, 1);
  attempts[0].cb.onConnect({}, {});
  assert.equal(deadlines.size, 0);
  binding.attach('two', Date.now());
  const expire = [...deadlines.values()][0];
  attempts[0].cb.onDisconnect({});
  attempts[0].cb.onFailed(1);
  attempts[0].cb.onConnect({}, {});
  assert.equal(deadlines.size, 1);
  expire();
  binding.attach('two', Date.now());
  assert.deepEqual(disconnected, [1, 2]);
  assert.equal(attempts.length, 2);
  binding.attach('three', Date.now());
  attempts[2].cb.onConnect({}, {});
  expire();
  binding.release();
  binding.release();
  assert.deepEqual(disconnected, [1, 2, 3]);
  for (const mode of ['reject', 'throw', 'sync', 'noRemote']) {
    let calls = 0;
    const fail = new Binding({...ctx, connectServiceExtensionAbility(want, cb) {
      calls++;
      if (mode === 'throw') throw Error('unsupported');
      if (mode === 'sync') cb.onFailed(16000002);
      if (mode === 'noRemote') cb.onConnect({}, null);
      return mode === 'reject' ? -1 : 9;
    }});
    fail.attach(mode, Date.now());
    fail.attach(mode, Date.now());
    assert.equal(calls, 1);
    assert.equal(deadlines.size, 0);
  }
  assert.deepEqual(disconnected.slice(3), [9, 9]);
  console.log('Harmony binding eligibility, timeout, stale callbacks and rejection passed');
}
testBinding(true, 22, true);
testBinding(true, 26, true);
testBinding(false, 22, false);
testBinding(false, 25, false);
testBinding(false, 26, true);
testBinding(false, 27, false);
(async () => {
  const alerts = [];
  const flushAlerts = () => new Promise(resolve => setImmediate(resolve));
  let permission = false, prompts = 0;
  kit.notificationManager = {
    SlotType: { SERVICE_INFORMATION: 1 },
    ContentType: { NOTIFICATION_CONTENT_BASIC_TEXT: 1 },
    async isNotificationEnabled() { return permission; },
    async requestEnableNotification() { prompts++; },
    async cancel() {},
    async publish(request) { alerts.push([request.id, request.content.normal.text]); }
  };
  const quiet = new kit.SessionNotices();
  quiet.connected('', 1);
  quiet.connected('', 2);
  quiet.lost('', true);
  quiet.connected('', 2);
  assert.deepEqual(alerts, [], 'alerts default off');
  const readOption = kit.enabled;
  kit.enabled = (dir, key) => key === kit.Option.OnDrop ? false : key === kit.Option.NotifyScene || key === kit.Option.NotifyDrop || readOption(dir, key);
  const redial = new kit.SessionNotices();
  redial.reset(2);
  redial.connected('', 2);
  redial.connected('', 2);
  assert.deepEqual(alerts.splice(0), [[1702, '场景已切换']]);
  const bindingLog = [];
  let host = await open({
    applicationInfo: { name: 'app', debug: true },
    connectServiceExtensionAbility(want, cb) {
      bindingLog.push(want.parameters.generation);
      cb.onConnect({}, {});
      return 7;
    },
    async disconnectServiceExtensionAbility(id) { bindingLog.push(id); }
  });
  // A foreground renewal can overtake a suspended registration.
  const subscriptions = [], delivered = [];
  const { SessionChannel: RealChannel } = loadModule('SessionChannel', { commonEventManager: {
    createSubscriberSync() { const sub = {}; subscriptions.push(sub); return sub; },
    subscribeToEvent(sub, cb) { sub.send = cb; return new Promise((ok, fail) => Object.assign(sub, { ok, fail })); },
    unsubscribe(sub) { sub.retired = true; }
  } });
  const channel = new RealChannel('app');
  const renew = () => channel.listen('event', value => delivered.push(value));
  const initial = renew();
  let resumedInline = false;
  initial.then(() => { resumedInline = true; });
  subscriptions[0].ok();
  await Promise.resolve();
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(resumedInline, false, 'subscriber continuation must leave the native callback');
  await initial;
  const slowRenewal = renew(), newer = renew();
  subscriptions[0].send({data: 'before'});
  subscriptions[2].ok();
  await newer;
  subscriptions[1].ok();
  await slowRenewal;
  subscriptions[1].send({data: 'stale'});
  const failedRenewal = renew();
  subscriptions[3].fail(Error('busy'));
  await assert.rejects(failedRenewal);
  subscriptions[2].send({data: 'after'});
  const closingRenewal = renew();
  channel.close();
  subscriptions[4].ok();
  await closingRenewal;
  subscriptions[2].send({data: 'closed'});
  assert.deepEqual(delivered, ['before', 'after']);
  assert.ok(!subscriptions[4].retired, 'late completion must not retire inline');
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.ok(subscriptions.every(sub => sub.retired));
  console.log('Harmony foreground event subscription races passed');

  redial.lost('', false);
  redial.connected('', 2);
  await flushAlerts();
  assert.deepEqual(alerts.splice(0), [[1701, '连接已中断']]);
  assert.equal(await kit.authorize({}), false);
  permission = true;
  assert.equal(await kit.authorize({}), true);
  assert.equal(prompts, 1);
  await Promise.all([host.start(), host.start()]);
  assert.equal(starts, 1);
  receipt = current;
  const first = query;
  host.hide();
  const beforeRenewal = query;
  const listen = host.bus.listen.bind(host.bus);
  let finishRenewal;
  host.bus.listen = () => new Promise(resolve => { finishRenewal = resolve; });
  host.show();
  assert.equal(query, beforeRenewal, 'wait for renewal before the first foreground query');
  const staleRenewal = finishRenewal;
  host.hide();
  host.show();
  const beforeLatest = query;
  staleRenewal();
  await flushAlerts();
  assert.equal(query, beforeLatest, 'a retired renewal cannot query for a newer foreground');
  finishRenewal();
  await flushAlerts();
  assert.notEqual(query, beforeLatest);
  host.bus.listen = listen;
  answer(first);
  assert.deepEqual(bindingLog, [], 'a stale snapshot cannot bind');
  assert.equal(view.title, '正在核对会话');
  answer(query);
  assert.equal(view.title, '已连接');
  assert.equal(view.dialPhase, 'connected');
  host.hide();
  answer(query);
  host.show();
  await flushAlerts();
  answer(query);
  assert.deepEqual(bindingLog, [current], 'foreground transitions must not rebind');
  host.close();
  assert.deepEqual(bindingLog, [current, 7], 'closing the owner releases the binding');
  host = await open();
  assert.equal(view.title, '正在核对会话');
  answer(query);
  assert.equal(view.title, '已连接');
  // Sample extension uptime, independent of UI timers and event delivery latency.
  function sample(sampledAt, upload, download, extra = {}) {
    reply(JSON.stringify({ ...query, phase: 'connected', network: 'wifi', epoch: 3,
      sampledAt, connectedAt: 1000, upload, download, ticket: 'one', notice: '',
      scenarios: { labels: ['A', 'B'], selected: 1 }, ...extra }));
  }
  tick(1000);
  sample(3662000, 100, 100, { phase: 'private-value', epoch: 9 });
  assert.equal(view.diagnostics.downloaded, '2 B');
  sample(3662000, 100, 100);
  let result;
  host.onProbe = value => { result = value; };
  const poll = query;
  assert.equal(await host.probeCountry(), '');
  host.automatic = true;
  const countryAnswer = host.probeCountry();
  assert.equal(query.country, true);
  reply(JSON.stringify({...query, ticket: 'stale', egress: 'US'}));
  reply(JSON.stringify({...query, egress: 'JP'}));
  assert.equal(await countryAnswer, 'JP');
  const invalid = host.probeCountry();
  reply(JSON.stringify({...query, egress: 'not a country'}));
  assert.equal(await invalid, '');
  host.automatic = false;
  host.probeEgress();
  const probe = query;
  assert.equal(probe.probe, true);
  host.probeEgress();
  assert.equal(query, probe);
  const egress = JSON.stringify({readings: [{kind:'direct', address:'203.0.113.72', elapsed_ms:23}], omitted:0});
  reply(JSON.stringify({...probe, epoch: 8, egress}));
  reply(JSON.stringify({...probe, ticket: 'old', egress}));
  assert.equal(result.pending, true);
  reply(JSON.stringify({...probe, egress}));
  assert.equal(result.readings[0].address, '203.0.113.72');
  assert.doesNotMatch(api.diagnosticReport(view), /203\.0\.113/);
  host.probeEgress();
  const late = query;
  const [timeoutID, timeout] = [...timers].find(([, value]) => value.delay === 10000);
  timers.delete(timeoutID);
  timeout.fn();
  reply(JSON.stringify({...late, egress}));
  assert.equal(result.failed, true);
  assert.equal(kit.parseEgress('invalid').failed, true);
  query = poll;
  assert.equal(view.duration, '01:01:01');
  assert.equal(view.down, '—');
  tick(1000);
  sample(3663500, 1636, 1572964);
  assert.equal(view.down, '1.0 MB/s');
  assert.equal(view.up, '1.0 KB/s');
  assert.equal(view.upBits, '8.2 kbit/s');
  assert.equal(view.downBits, '8.4 Mbit/s');
  assert.equal(view.diagnostics.network, 'Wi-Fi');
  assert.equal(view.diagnostics.epoch, 3);
  assert.equal(view.diagnostics.downloaded, '1.5 MiB');
  assert.equal(view.diagnostics.uploaded, '1.6 KiB');
  tick(1000);
  sample(3664500, 0, 0);
  assert.equal(view.up, '—');
  tick(1000);
  sample(3665500, 0, 0);
  assert.equal(view.down, '0.0 B/s');
  host.hide();
  assert.equal(timers.size, 1); // UI paused, one background ownership poll
  assert.equal(view.connected, false);
  assert.equal(view.diagnostics, undefined);
  host.show();
  await flushAlerts();
  sample(3666500, 20, 30);
  assert.equal(view.down, '—');
  const old = query;
  host.select(1);
  host.select(3);
  assert.equal(query, old);
  host.select(2);
  const pickRequest = query;
  assert.equal(query.selection, 2);
  assert.equal(query.ticket, 'one');
  assert.equal(view.switching, 2);
  assert.equal(view.dialPhase, 'connected');
  assert.equal(view.diagnostics, undefined);
  assert.equal(view.scenarios.selected, 1);
  host.select(2);
  assert.equal(query, pickRequest);
  sample(3667500, 100, 200, { receipt: {id: pickRequest.request, target: 2, outcome: 'failed'}, ticket: 'two', notice: '切换失败，已保留原场景' });
  assert.equal(view.scenarios.selected, 1);
  assert.equal(view.switching, 0);
  assert.match(view.notice, /切换失败/);
  assert.deepEqual(alerts, [], 'no alert on startup, stale replies or failed selection');
  assert.doesNotMatch(api.diagnosticReport(view), /切换失败|保留原场景/);
  assert.match(api.diagnosticReport(view), /场景序号：1/);
  host.select(2);
  const secondID = query.request;
  reply(JSON.stringify({ generation: current, request: '' }));
  assert.equal(view.reconciling, true, 'unsolicited change requests a snapshot, not a disconnect');
  assert.equal(view.connected, false);
  const switched = { ticket: 'three', scenarios: { labels: ['A', 'B'], selected: 2 } };
  sample(3668500, 150, 300, {...switched, receipt: {id: secondID, target: 2, outcome: 'committed'}});
  assert.equal(view.reconciling, false);
  assert.equal(view.scenarios.selected, 2);
  assert.equal(view.up, '—');
  tick(1000);
  sample(3669500, 200, 400, { ...switched, network: 'cellular' });
  assert.equal(view.diagnostics.network, '蜂窝网络');
  assert.equal(view.down, '—');
  tick(1000);
  sample(3675500, 300, 500, { ...switched, network: 'cellular' });
  assert.equal(view.down, '—');
  tick(1000);
  sample(3676500, 350, 900, { ...switched, network: 'cellular' });
  assert.equal(view.down, '400.0 B/s');
  assert.equal(view.up, '50.0 B/s');
  tick(1000);
  sample(3677500, 350, 900, { ...switched, phase: 'waiting_network', network: 'private-value' });
  assert.equal(view.title, '等待网络');
  assert.equal(view.diagnostics.network, '—');
  assert.equal(view.diagnostics.downloaded, '—');
  assert.doesNotMatch(api.diagnosticReport(view), /private-value/);
  assert.equal(view.scenarios.selected, 2);
  assert.equal(view.connected, false);
  const waitingRequest = query;
  host.select(1);
  assert.equal(query, waitingRequest, 'waiting must not grant a switch ticket');
  host.hide();
  host.show();
  await flushAlerts();
  assert.equal(view.scenarios.selected, 2, 'keep selection during foreground reconciliation');
  sample(3678000, 350, 900, { phase: 'backoff', scenarios: undefined });
  assert.equal(view.scenarios.selected, 2);
  assert.equal(view.connected, false);
  tick(10000);
  sample(3678500, 350, 900, switched);
  assert.equal(view.scenarios.selected, 2);
  assert.equal(view.downBits, '—');
  await flushAlerts();
  assert.deepEqual(alerts.splice(0), [[1702, '场景已切换'], [1701, '意外断线，正在重连'], [1701, '已重连']]);
  console.log('Harmony home traffic and selection passed');

  // Automatic selection can commit while hidden. Reconciliation must not replay the alert.
  host.automatic = true;
  host.hide();
  host.select(1, true);
  assert.equal(query.selection, 1);
  const slow = {id: query.request, target: 1, automatic: true, outcome: 'pending'};
  processes.push('app:vpn');
  await tick(2000);
  assert.equal(view.reconciling, true, 'a slow automatic switch has no final result yet');
  assert.equal(view.canStart, false);
  await tick(5000);
  processes.pop();
  assert.equal(query.checkingSwitch, slow.id);
  sample(3679200, 360, 920, {...switched, receipt: slow});
  assert.equal(view.switching, 1);
  assert.equal(view.scenarios.selected, 2);
  assert.equal(view.completed, undefined);
  host.show();
  await flushAlerts();
  sample(3679300, 380, 930, {...switched, receipt: {...slow, id: 'old', outcome: 'failed'}});
  assert.equal(view.switching, 1, 'a different request cannot finish the switch');
  tick(1000);
  sample(3679500, 400, 950, {ticket: 'four', receipt: {...slow, outcome: 'committed'}});
  assert.equal(view.completed.id, slow.id);
  assert.equal(view.switching, 0);
  assert.equal(view.reconciling, false);
  await flushAlerts();
  assert.equal(view.scenarios.selected, 1);
  assert.deepEqual(alerts.splice(0), [[1702, '场景已切换']]);
  host.show();
  await flushAlerts();
  sample(3680500, 450, 1000, {ticket: 'four'});
  await flushAlerts();
  assert.deepEqual(alerts, [], 'no duplicate automatic selection alert on foreground');
  host.automatic = false;
  console.log('Harmony background automatic switch and notification deduplication passed');
  processes.push('arbitrary-extension-name');
  await tick();
  answer(query, 2);
  await tick();
  assert.equal(view.title, '会话状态待确认');
  assert.equal(view.diagnostics, undefined);
  assert.equal(starts, 1);
  // A stalled OS lookup must not block foreground reconciliation indefinitely.
  const enumerate = kit.appManager.getRunningProcessInformation;
  let resolveLookup;
  kit.appManager.getRunningProcessInformation = () => new Promise(resolve => { resolveLookup = resolve; });
  await tick();
  const stalled = tick(2000);
  await tick(2000);
  assert.equal(view.title, '会话状态待确认');
  assert.equal(view.canStop, true);
  await tick(5000);
  answer(query);
  resolveLookup([{ processName: 'app', pid: 10 }]);
  await stalled;
  assert.equal(view.title, '已连接');
  assert.equal(starts, 1);

  // Hiding cancels the lookup deadline and discards its eventual result.
  await tick();
  const hidden = tick();
  host.hide();
  assert.equal(timers.size, 1); // UI paused, one background ownership poll
  resolveLookup([{ processName: 'app', pid: 10 }]);
  await hidden;
  assert.equal(starts, 1);
  kit.appManager.getRunningProcessInformation = enumerate;
  host.show();
  await flushAlerts();
  answer(query);
  processes.pop();
  await tick();
  await tick();
  assert.equal(starts, 1, 'confirmed loss must not redial');
  assert.equal(view.canStart, true);
  assert.equal(view.title, '连接已中断，请手动重连');
  await host.start();
  assert.equal(starts, 2);
  assert.equal(view.scenarios.selected, 0, 'new generation must not inherit a selection');
  answer({ ...query, generation: first.generation });
  assert.equal(view.title, '正在核对会话');
  answer(query);
  await flushAlerts();
  assert.deepEqual(alerts.splice(0), [[1701, '连接已中断']]);
  const priorDrop = kit.DropDiagnostics.report('zh');
  assert.match(priorDrop, /VPN 扩展已退出/);
  // A manual stop wins even if the process list arrives after it.
  kit.appManager.getRunningProcessInformation = () => new Promise(resolve => { resolveLookup = resolve; });
  await tick();
  const stopping = tick();
  const staleLookup = resolveLookup;
  await Promise.all([host.stop(), host.stop()]);
  staleLookup([{ processName: 'app', pid: 10 }]);
  await stopping;
  assert.equal(view.title, '正在断开');
  await tick(2000);
  assert.equal(view.title, '正在断开');
  assert.equal(view.dialPhase, 'working');
  assert.deepEqual(alerts, [], 'manual stop cannot generate an outage');
  assert.equal(kit.DropDiagnostics.report('zh'), priorDrop);
  kit.enabled = readOption;
  assert.equal(view.canStart, false);
  answer(query);
  assert.equal(view.title, '正在断开');
  assert.equal(view.dialPhase, 'working');
  host.close();
  resolveLookup([{ processName: 'app', pid: 10 }]);
  processes.push('app:vpn');
  kit.appManager.getRunningProcessInformation = enumerate;
  assert.equal(starts, 2);
  assert.equal(stops, 1);
  host = await open();
  assert.equal(view.title, '正在断开');
  assert.equal(view.dialPhase, 'working');
  assert.equal(view.canStart, false);
  assert.equal(view.canStop, true);
  processes.pop();
  await tick(1500);
  assert.equal(stoppingID, '');
  assert.equal(timers.size, 0);
  answer(query);
  assert.equal(view.title, '未连接');
  await host.start();
  await tick(); // No successful connection receipt, never auto-launch.
  assert.equal(view.title, '未连接');
  assert.equal(starts, 3);
  host.close();
  console.log('Harmony session lifecycle passed');

  host = await open();
  const launch = kit.vpnExtension.startVpnExtensionAbility;
  const keepAlive = kit.SessionKeepAlive;
  let rejectLaunch;
  kit.vpnExtension.startVpnExtensionAbility = () => new Promise((_, reject) => { rejectLaunch = reject; });
  const denied = host.start();
  keepAlive.enterBackground('');
  assert.equal(keepAlive.token, current);
  assert.ok(current);
  rejectLaunch(new Error('authorization denied'));
  await denied;
  assert.equal(keepAlive.token, '', 'failed startup must retire the background request');
  assert.equal(current, '');
  keepAlive.enterForeground();

  let settle;
  kit.vpnExtension.startVpnExtensionAbility = () => new Promise(resolve => { settle = resolve; });
  const blocked = host.start();
  keepAlive.enterBackground('');
  assert.equal(keepAlive.token, current);
  assert.ok(current);
  await tick(45000);
  assert.equal(keepAlive.token, '', 'unconfirmed launch timeout must retire the background request');
  keepAlive.enterForeground();
  assert.equal(view.canStart, true);
  assert.equal(current, '');
  kit.vpnExtension.startVpnExtensionAbility = launch;
  await host.start();
  const next = current;
  settle();
  await blocked;
  assert.equal(current, next);
  receipt = current;
  answer(query);
  const beforeLoss = starts;
  const enabled = kit.enabled;
  kit.enabled = () => false;
  await tick(1000);
  await tick(2000);
  assert.equal(starts, beforeLoss);
  assert.equal(view.canStart, true);
  kit.enabled = enabled;
  host.close();
  console.log('Harmony late authorization and disabled reconnect passed');

  let resumed = 0;
  host = await open();
  host.automatic = true;
  await host.start();
  sample(1001, 0, 0);
  host.select(2, true);
  const proposal = {id: query.request, target: 2, automatic: true, outcome: 'reconnect'};
  const suggestion = {reconnect: 2, ticket: 'exclusive', receipt: proposal};
  sample(1002, 0, 0, suggestion);
  assert.equal(view.reconnect, 0, 'no prompt before matching current network');
  host.offerSuggestion(proposal.id);
  assert.equal(view.reconnect, 2);
  const oldToken = view.reconnectTicket;
  host.clearSuggestion();
  tick(1000);
  sample(1003, 0, 0, suggestion);
  assert.equal(view.reconnect, 0, 'poll cannot resurrect the retired prompt');
  await host.reconnect(2, oldToken, () => resumed++);
  assert.equal(view.connected, true);
  host.offerSuggestion(proposal.id);
  assert.notEqual(view.reconnectTicket, oldToken);
  await host.reconnect(2, oldToken, () => resumed++);
  assert.equal(view.connected, true);
  await host.stop();
  await Promise.resolve();
  host.close();
  for (const action of ['hide', 'stop', 'confirm']) {
    host = await open();
    await host.start();
    sample(1001, 0, 0, { reconnect: 2, ticket: 'exclusive' });
    assert.equal(view.reconnect, 2);
    await host.reconnect(2, 'expired', () => resumed++);
    assert.equal(view.connected, true);
    processes.push('app:vpn');
    await host.reconnect(2, 'exclusive', () => resumed++);
    assert.equal(resumed, 0);
    assert.equal(view.canStart, false);
    if (action === 'hide') { host.hide(); host.show(); await Promise.resolve(); }
    if (action === 'stop') await host.stop();
    processes.pop();
    await tick(1500);
    assert.equal(view.canStart, true);
    assert.equal(resumed, action === 'confirm' ? 1 : 0);
    host.close();
  }
  console.log('Harmony exclusive scenario reconnect confirmation passed');

  // A live session owns its background resources. Losing the process
  // while hidden must retire intent without launching a permission dialog.
  kit.enabled = (dir, key) => key !== kit.Option.OnDrop && readOption(dir, key);
  const held = [];
  const originalTask = kit.SessionKeepAlive.sync;
  kit.SessionKeepAlive.sync = token => {
    if (!held.includes('task:' + token)) held.push('task:' + token);
  };
  host = await open();
  await host.start();
  sample(1002, 1, 2);
  assert.deepEqual(held, ['task:' + current], 'the valid intent is observed while connecting or connected');
  receipt = current;
  const owner = current;
  const priorStarts = starts;
  host.hide();
  sample(1003, 2, 3);
  assert.deepEqual(held, ['task:' + owner]);
  assert.equal(view.connected, false);
  assert.deepEqual([...timers.values()].map(t => t.delay), [75000]);
  const watch = [...timers.keys()][0];
  reply(JSON.stringify({ generation: 'retired', request: '' }));
  assert.ok(timers.has(watch), 'late event cannot extend the deadline');
  reply(JSON.stringify({ generation: owner, request: '', progress: true }));
  sample(1004, 2, 4);
  assert.ok(!timers.has(watch));
  const previousQuery = query;
  // Neither a timeout nor a failed lookup proves that the extension exited.
  const lookup = kit.appManager.getRunningProcessInformation;
  kit.appManager.getRunningProcessInformation = async () => { throw new Error('unavailable'); };
  await tick(75000);
  await flushAlerts();
  assert.equal(query, previousQuery, 'the silence deadline must not wake the extension');
  assert.equal(view.reconciling, true);
  assert.equal(view.title, '会话状态待确认');
  for (const delay of [15000, 60000]) {
    await tick(delay);
    await flushAlerts();
    assert.equal(query, previousQuery, 'local rechecks must not wake the extension');
    assert.equal(starts, priorStarts);
  }
  kit.appManager.getRunningProcessInformation = lookup;
  assert.equal(timers.size, 0, 'bounded rechecks must end');
  reply(JSON.stringify({ generation: owner, request: '' }));
  await tick(2000);
  assert.equal(current, '');
  assert.equal(starts, priorStarts);
  assert.equal(timers.size, 0);
  assert.equal(view.title, '连接已中断，请手动重连');
  assert.equal(view.canStart, true);
  host.show();
  host.close();
  host = await open();
  assert.equal(view.title, '连接已中断，请手动重连');
  assert.equal(starts, priorStarts);
  await host.start();
  receipt = current;
  sample(1004, 5, 6);
  assert.notEqual(current, owner);
  await tick(1000);
  await tick(2000);
  assert.equal(starts, priorStarts + 1);
  assert.equal(view.canStart, true);
  host.close();
  kit.SessionKeepAlive.sync = originalTask;
  console.log('Harmony background ownership and repeated manual reconnect passed');

  kit.enabled = readOption;
  for (const outcome of ['success', 'denied', 'timeout', 'unconfirmed', 'receipt-only', 'disabled', 'cold', 'visible']) {
    host = await open();
    await host.start();
    receipt = current;
    answer(query);
    const before = starts;
    if (outcome === 'visible') {
      await tick(1000);
      await tick(2000);
      await flushAlerts();
      assert.equal(starts, before + 1, 'confirmed foreground loss retries immediately');
    } else {
      host.hide();
      await tick(2000);
      await flushAlerts();
      assert.equal(starts, before, 'no background launch without a live task');
      assert.equal(current, '');
      assert.equal(pendingRetry, true);
    }
    if (outcome === 'disabled') kit.enabled = () => false;
    if (outcome === 'denied' || outcome === 'timeout') {
      kit.vpnExtension.startVpnExtensionAbility = () => {
        starts++;
        return outcome === 'denied' ? Promise.reject(new Error('denied')) : new Promise(() => {});
      };
    }
    if (outcome === 'cold') {
      host.close();
      host = await open();
    } else {
      host.show();
    }
    await flushAlerts();
    assert.equal(pendingRetry, false);
    assert.equal(starts, before + (outcome === 'disabled' ? 0 : 1));
    if (outcome === 'timeout') await tick(45000);
    if (outcome === 'unconfirmed' || outcome === 'receipt-only') {
      const receiptBeforeLoss = current;
      const prior = kit.DropDiagnostics.report('zh');
      if (outcome === 'receipt-only') receipt = current;
      await tick(2000);
      if (outcome === 'receipt-only') {
        assert.equal(kit.DropDiagnostics.data.dropSession, receiptBeforeLoss);
        assert.equal(kit.DropDiagnostics.data.dropStart, 0);
      } else {
        assert.equal(kit.DropDiagnostics.report('zh'), prior, 'failed retry cannot replace the original drop');
      }
    }
    if (outcome === 'success' || outcome === 'cold' || outcome === 'visible') {
      receipt = current;
      answer(query);
      assert.equal(view.connected, true);
      await host.stop();
      await flushAlerts();
    } else {
      assert.equal(view.title, '连接已中断，请手动重连');
    }
    kit.vpnExtension.startVpnExtensionAbility = launch;
    kit.enabled = readOption;
    const completed = starts;
    host.hide();
    host.show();
    host.close();
    host = await open();
    assert.equal(starts, completed, 'no repeated attempts after failure, opt-out or manual stop');
    host.close();
  }
  console.log('Harmony one-shot foreground reconnect after a drop passed');

  const canRecover = kit.SessionKeepAlive.canRecover;
  for (const mode of ['bound', 'network', 'offline', 'rejected', 'other-vpn', 'unknown', 'live', 'stop', 'disabled', 'suspended']) {
    let binding, online = mode !== 'offline';
    kit.connection = {
      hasDefaultNetSync: () => online, getAllNetsSync: () => {
        if (mode === 'unknown') throw Error('network service unavailable');
        return [1];
      },
      getNetCapabilitiesSync: () => ({ bearerTypes: [mode === 'other-vpn' ? 4 : 1] }),
      NetBearType: { BEARER_VPN: 4 }
    };
    kit.SessionKeepAlive.canRecover = id => mode !== 'suspended' && !!id;
    kit.enabled = (dir, key) => key === kit.Option.OnDrop ? mode !== 'disabled' : readOption(dir, key);
    host = await open({
      applicationInfo: { name: 'app', debug: true },
      connectServiceExtensionAbility(want, cb) { binding = cb; cb.onConnect({}, {}); return 9; },
      async disconnectServiceExtensionAbility() {}
    });
    await host.start();
    receipt = current;
    answer(query);
    host.hide();
    answer(query);
    const original = binding;
    const before = starts;
    const last = query;
    if (mode === 'rejected') kit.vpnExtension.startVpnExtensionAbility = async () => {
      starts++;
      throw Error('background launch unavailable');
    };
    if (mode === 'stop') await host.stop();
    if (mode === 'network') host.networkAvailable();
    else original.onDisconnect({});
    original.onDisconnect({});
    host.networkAvailable();
    if (mode === 'stop') {
      assert.equal(query, last);
    } else {
      assert.notEqual(query, last, mode);
      if (mode === 'live') answer(query);
      else await tick(2000);
    }
    await flushAlerts();
    if (mode === 'offline') {
      assert.equal(starts, before);
      online = true;
      host.networkAvailable();
      host.networkAvailable();
      await flushAlerts();
    }
    const attempted = ['bound', 'network', 'offline', 'rejected'].includes(mode);
    assert.equal(starts, before + Number(attempted), mode);
    if (mode === 'other-vpn' || mode === 'unknown') {
      host.show();
      await flushAlerts();
      assert.equal(starts, before, 'do not displace another VPN on foreground');
    }
    if (mode === 'rejected') {
      assert.equal(pendingRetry, true);
      kit.vpnExtension.startVpnExtensionAbility = launch;
      host.networkAvailable();
      assert.equal(starts, before + 1);
      host.show();
      await flushAlerts();
      assert.equal(starts, before + 2, 'one foreground fallback');
    }
    if (attempted) {
      receipt = current;
      answer(query);
      const fresh = query;
      original.onDisconnect({});
      assert.equal(query, fresh, 'stale binding cannot disturb recovered tunnel');
    }
    if (mode === 'bound') {
      assert.notEqual(original, binding);
      binding.onDisconnect({});
      await tick(2000);
      await flushAlerts();
      host.networkAvailable();
      assert.equal(starts, before + 1, 'no repeated background dial on consecutive losses');
      assert.equal(pendingRetry, true);
    }
    if (current) await host.stop();
    await flushAlerts();
    host.close();
    assert.equal(timers.size, 0);
    // Independent sessions must not consume a previous case's deferred foreground retry.
    pendingRetry = interrupted = false;
  }
  kit.SessionKeepAlive.canRecover = canRecover;
  kit.enabled = readOption;
  kit.connection = { getAllNetsSync: () => [] };
  console.log('Harmony event-driven recovery, stale events and foreground fallback passed');

  const dropEvents = [];
  const originalManager = kit.notificationManager;
  let notify = true;
  kit.enabled = (dir, key) => key === kit.Option.NotifyDrop ? notify : key !== kit.Option.OnDrop && readOption(dir, key);
  kit.notificationManager = { ...originalManager,
    async publish(request) { dropEvents.push([request.id, request.content.normal.text]); },
    async cancel(id) { dropEvents.push([id, 'cancel']); }
  };
  for (const outcome of ['connected', 'waiting', 'muted']) {
    notify = true;
    host = await open();
    await host.start();
    receipt = current;
    sample(1100, 0, 0);
    const before = starts;
    host.hide();
    if (outcome === 'waiting' || outcome === 'muted') {
      sample(1200, 0, 0, { phase: 'waiting_network' });
      await flushAlerts();
      assert.deepEqual(dropEvents.splice(0), [[1701, '意外断线，正在重连']]);
      notify = outcome !== 'muted';
      assert.deepEqual([...timers.values()].map(t => t.delay), [75000]);
      reply(JSON.stringify({ generation: current, request: '' }));
    }
    await tick(2000);
    await flushAlerts();
    assert.equal(starts, before);
    assert.equal(timers.size, 0);
    assert.deepEqual(dropEvents.splice(0), [[1701, notify ? '连接已中断' : 'cancel']]);
    host.show();
    assert.equal(starts, before);
    assert.equal(view.canStart, true);
    assert.equal(timers.size, 0);
    await flushAlerts();
    assert.deepEqual(dropEvents.splice(0), []);
    host.close();
  }
  console.log('Harmony manual reconnect after confirmed extension loss passed');
  for (const recovered of [true, false]) {
    for (const muted of [true, false]) {
      notify = true;
      const observer = new kit.SessionNotices();
      observer.connected('', 1, 4);
      observer.lost('', true);
      observer.lost('', true);
      notify = !muted;
      for (let i = 0; i < 2; i++) {
        if (recovered) observer.connected('', 1, 5);
        else observer.lost('', false);
      }
      await flushAlerts();
      assert.deepEqual(dropEvents.splice(0), [[1701, '意外断线，正在重连'],
        [1701, muted ? 'cancel' : recovered ? '已重连' : '连接已中断']]);
    }
  }
  host = await open();
  await host.start();
  receipt = current;
  const previousDrop = kit.DropDiagnostics.report('zh');
  sample(1100, 0, 0, { outages: 2 });
  assert.equal(kit.DropDiagnostics.report('zh'), previousDrop, 'initial counter is only a baseline');
  const change = JSON.stringify({ generation: current, request: '' });
  reply(change);
  const missed = query;
  reply(change);
  reply(JSON.stringify({ ...missed, phase: 'waiting_network', epoch: 4, outages: 3 }));
  await flushAlerts();
  assert.deepEqual(dropEvents, [], 'no replay on open or stale reply');
  sample(1400, 0, 0, { epoch: 5, outages: 3 });
  assert.match(kit.DropDiagnostics.report('zh'), /短暂断线，已恢复/);
  reply(change);
  sample(1500, 0, 0, { epoch: 6, outages: 3 });
  await flushAlerts();
  assert.deepEqual(dropEvents, [[1701, '意外断线，正在重连'], [1701, '已重连']]);
  await host.stop();
  await flushAlerts();
  host.close();
  kit.notificationManager = originalManager;
  console.log('Harmony outage completion, muted recovery and brief outage passed');

  // A stop must also retire a notification whose publish is still in flight.
  const posted = new Map([[1702, 'scene'], [9000, 'live view']]);
  const cancelled = [];
  const manager = kit.notificationManager;
  kit.enabled = () => true;
  for (const delayed of [false, true]) {
    let finishPublish;
    kit.notificationManager = { ...manager,
      async publish(request) {
        if (delayed) await new Promise(resolve => { finishPublish = resolve; });
        posted.set(request.id, request.content.normal.text);
      },
      async cancel(id) { cancelled.push(id); posted.delete(id); }
    };
    host = await open();
    await host.start();
    receipt = current;
    sample(1100, 0, 0);
    tick(1000);
    sample(1200, 0, 0, { phase: 'waiting_network' });
    await flushAlerts();
    if (!delayed) assert.equal(posted.get(1701), '意外断线，正在重连');
    const stale = query;
    await host.stop();
    if (delayed) finishPublish();
    answer(stale);
    await flushAlerts();
    assert.equal(view.title, '未连接');
    assert.deepEqual([...posted.keys()], [1702, 9000], 'stop clears only the outage alert');
    host.close();
  }
  assert.deepEqual(cancelled, [1701, 1701]);
  kit.enabled = readOption;
  kit.notificationManager = manager;
  console.log('Harmony manual stop clears published and delayed reconnect alerts');

  host = await open();
  await host.start();
  receipt = current;
  sample(1000, 1, 1);
  host.automatic = false;
  host.select(2);
  const manualID = query.request;
  host.hide();
  sample(1200, 2, 2, { ticket: 'two', scenarios: { labels: ['A','B'], selected: 2 },
    receipt: { id: manualID, target: 2, outcome: 'committed' } });
  assert.equal(view.switching, 0);
  assert.equal(view.scenarios.selected, 2);
  assert.deepEqual([...timers.values()].map(t => t.delay), [75000], 'no background query loop');
  host.show();
  await flushAlerts();
  const normalStop = kit.vpnExtension.stopVpnExtensionAbility;
  let lateStop;
  kit.vpnExtension.stopVpnExtensionAbility = () => new Promise(resolve => { lateStop = resolve; });
  processes = ['app', 'app:vpn'];
  const hung = host.stop();
  await tick(10000);
  await hung;
  await flushAlerts();
  assert.ok(stoppingID);
  assert.equal(view.canStart, false);
  assert.equal(view.canStop, true);
  processes = ['app'];
  await tick(1500);
  await flushAlerts();
  assert.equal(view.canStart, true);
  await host.start();
  const nextSession = current;
  lateStop();
  await flushAlerts();
  assert.equal(current, nextSession, 'late stop cannot disturb a new session');
  kit.vpnExtension.stopVpnExtensionAbility = normalStop;
  await host.stop();
  await flushAlerts();
  host.close();
  console.log('Harmony hidden manual switch and hung stop verification passed');

  const scene = fs.readFileSync('harmony/app/entry/src/main/ets/vpn/ScenarioSession.ets', 'utf8');
  let attempts = 0, commits = 0, fail = true;
  kit.util = { generateRandomUUID: () => String(++serial) };
  kit.default = { selectScenario() {
    if (fail) throw Error('candidate');
    commits++;
  } };
  kit.loadSessionProfile = async () => ({version: new Uint8Array(0)});
  kit.saveSelection = async () => {
    if (++attempts !== 3) throw Error('disk');
  };
  const compiled = ts.transpileModule(scene, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 }
  }).outputText;
  new Function('exports', 'require', 'setTimeout', 'clearTimeout', compiled)(
    api, () => kit, (fn, delay) => { timers.set(++serial, { fn, delay }); return serial; }, id => timers.delete(id));
  const session = new api.ScenarioSession();
  session.view = { selected: 1, labels: ['A', 'B'] };
  const pick = (selection, ticket = session.ticket) =>
    session.select({ ticket, selection }, 1, '', () => true, () => {});
  await pick(2);
  assert.equal(session.view.selected, 1);
  assert.match(session.status(), /切换失败/);
  assert.equal(attempts, 0);
  kit.default.selectScenario = () => { throw Error('scenario requires reconnect'); };
  await pick(2);
  assert.equal(session.reconnect, 2);
  assert.equal(session.view.selected, 1);
  assert.equal(attempts, 0);
  assert.equal(session.status(), '');
  kit.default.selectScenario = () => { commits++; };
  fail = false;
  const ticket = session.ticket;
  await pick(2);
  await Promise.resolve();
  assert.equal(session.view.selected, 2);
  assert.equal(session.reconnect, 0);
  assert.match(session.status(), /保存失败/);
  await pick(1, ticket);
  assert.equal(commits, 1);
  await tick(5000);
  await tick(5000);
  assert.equal(session.status(), '');
  assert.equal(commits, 1);
  await pick(1);
  await Promise.resolve();
  session.close();
  assert.equal(timers.size, 0);
  console.log('Harmony scenario persistence passed');

  const initialKit = {...kit.default};
  const originalLoad = kit.loadSessionProfile, originalSave = kit.saveSelection;
  const live = new api.ScenarioSession();
  live.version = new Uint8Array([1]);
  live.view = {selected:1, labels:['Work']};
  kit.loadSessionProfile = async () => ({version:new Uint8Array([2]),profile:'local'});
  kit.default.document = (raw, op) => op === 'runtime_profile' ? 'stripped' :
    JSON.stringify({scenarios:[{id:'work',name:'Work'},{id:'home',name:'Home'}]});
  let persisted;
  kit.saveSelection = async (_,version,index) => { persisted = [version[0],index]; };
  kit.default.selectScenario = async () => {throw Error('candidate');};
  const chooseLive = () => live.select({ticket:live.ticket,selection:2}, 1, '', () => true, () => {});
  await chooseLive();
  assert.deepEqual(live.view,{selected:1,labels:['Work']});
  assert.equal(live.version[0],1);
  assert.equal(persisted,undefined);
  kit.default.selectScenario = async (_,index,raw) => {assert.equal(index,2);assert.equal(raw,'stripped');};
  await chooseLive();
  assert.deepEqual(live.view,{selected:2,labels:['Work','Home']});
  assert.deepEqual(persisted,[2,2]);
  live.close();
  kit.loadSessionProfile = originalLoad;
  kit.saveSelection = originalSave;
  kit.default = initialKit;
  console.log('Harmony connected Wi-Fi revision, rollback and persistence passed');

  // Run the extension's actual asynchronous queue. Hold one recovery while
  // the network changes twice and a command for the old epoch arrives.
  const extension = fs.readFileSync('harmony/app/entry/src/main/ets/vpn/XDialVpnAbility.ets', 'utf8');
  const code = ts.transpileModule(extension, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 }
  }).outputText;
  // Node exits successfully when only an unresolved promise remains.
  const watchdog = setTimeout(() => { throw new Error('extension queue stalled'); }, 10000);
  let epoch = 1, calls = 0, finish, release;
  const order = [];
  Object.assign(kit, {
    ScenarioSession: api.ScenarioSession, VpnExtensionAbility: class {}, NetworkEvents: class { stop() {} },
    systemDateTime: { getUptime: () => 1000, TimeType: { STARTUP: 0 } },
    refresh: () => ({ type: 'wifi', index: 1 }), record() {}
  });
  const status = () => JSON.stringify({ state: { phase: 'connected', epoch },
    scenarios: { labels: ['A', 'B'], selected: 1 }, delay: -1 });
  Object.assign(kit.default, {
    traffic: () => '{}',
    recover: () => ++calls === 1 ? new Promise(resolve => { finish = resolve; }) : Promise.resolve(status()),
    release: () => new Promise(resolve => { release = resolve; })
  });
  new Function('exports', 'require', code)(api, () => kit);
  const coldBind = new api.default();
  const bindWant = {parameters: {bindOnly: true, generation: 'previous'}};
  const stopCount = stops;
  coldBind.open = () => { throw Error('binding must never create a tunnel'); };
  coldBind.onCreate(bindWant);
  assert.equal(coldBind.onConnect(bindWant), null);
  assert.equal(stops, stopCount);
  coldBind.session = 'next';
  coldBind.connectedAt = 1;
  assert.equal(coldBind.onConnect(bindWant), null);
  kit.rpc = {RemoteObject: class {}};
  assert.ok(coldBind.onConnect({parameters: {bindOnly: true, generation: 'next'}}));
  coldBind.closed = true;
  assert.equal(coldBind.onConnect({parameters: {bindOnly: true, generation: 'next'}}), null);
  console.log('Harmony cold binding cannot create or stop a tunnel passed');
  const vpn = new api.default();
  vpn.context = { filesDir: '' };
  vpn.session = 'active';
  vpn.handle = 1;
  vpn.intent = { current: () => 'active', confirm() {}, retire() {} };
  vpn.vpn = { destroy() { order.push('destroy'); } };
  let finishProbe;
  kit.default.probeEgress = () => new Promise(resolve => { finishProbe = resolve; });
  const reports = [];
  vpn.bus = {send: (_, data) => reports.push(JSON.parse(data)), close() {}};
  vpn.lease = { phase: 'connected', epoch };
  const request = {generation: 'active', request: 'probe', probe: true, ticket: vpn.scenes.ticket, epoch};
  const firstCheck = vpn.answer(JSON.stringify(request));
  vpn.lease.epoch++;
  finishProbe(egress);
  await firstCheck;
  assert.equal(reports.length, 0);
  vpn.lease.epoch = epoch;
  kit.default.probeEgress = async () => egress;
  await vpn.answer(JSON.stringify(request));
  assert.equal(reports[0].egress, egress);
  vpn.bus = undefined;
  const before = commits;
  const active = vpn.reconcile('check');
  const selection = vpn.reconcile('selection', { epoch, ticket: vpn.scenes.ticket, selection: 2 });
  await vpn.reconcile('lost');
  await vpn.reconcile('available');
  assert.equal(calls, 1);
  epoch++;
  finish(status());
  await Promise.all([active, selection]);
  assert.equal(calls, 2);
  assert.equal(commits, before);
  vpn.bus = {send: (_, data) => reports.push(JSON.parse(data)), close() {}};
  let finishSwitch;
  kit.default.selectScenario = () => new Promise(resolve => { finishSwitch = resolve; });
  const cmd = {generation: 'active', request: 'pick', selection: 2, automatic: true, epoch, ticket: vpn.scenes.ticket};
  const picking = vpn.answer(JSON.stringify(cmd));
  await flushAlerts();
  const pollSwitch = () => vpn.answer(JSON.stringify({generation: 'active', request: 'poll',
    checkingSwitch: 'pick', ticket: cmd.ticket}));
  await pollSwitch();
  assert.equal(reports.at(-1).scenarios.selected, 1);
  assert.equal(reports.at(-1).receipt.outcome, 'pending');
  finishSwitch();
  await picking;
  await pollSwitch();
  assert.equal(reports.at(-1).scenarios.selected, 2);
  assert.deepEqual(reports.at(-1).receipt, {id: 'pick', target: 2, automatic: true, outcome: 'committed'});
  const staleTicket = vpn.scenes.ticket;
  await vpn.answer(JSON.stringify({generation: 'active', request: 'poll', checkingSwitch: 'lost', ticket: staleTicket}));
  assert.equal(reports.at(-1).receipt.outcome, 'cancelled');
  assert.notEqual(vpn.scenes.ticket, staleTicket);
  const closing = vpn.close();
  assert.deepEqual(order, []);
  release();
  await closing;
  await vpn.reconcile('retry');
  assert.equal(calls, 3);
  assert.deepEqual(order, ['destroy']);
  console.log('Harmony extension queue and release passed');

  const records = [];
  kit.record = (_, message) => records.push(message);
  kit.default.release = async () => {};
  const instance = () => {
    const v = new api.default();
    v.context = { filesDir: '' };
    v.session = 'active';
    v.intent = { current: () => 'active', retire() {} };
    return v;
  };
  // Only external destruction of the current session may leave a recovery receipt.
  for (const outcome of ['network-disabled', 'terminal-error', 'external', 'superseded']) {
    const v = instance();
    const retired = [];
    v.connectedAt = 1;
    v.intent.current = () => outcome === 'superseded' ? 'new' : 'active';
    v.intent.retire = id => retired.push(id);
    const originalEnabled = kit.enabled;
    let networkRecovery;
    kit.enabled = (dir, key) => key === kit.Option.OnNetwork ? outcome !== 'network-disabled' : originalEnabled(dir, key);
    kit.default.recover = async (_, allow) => {
      networkRecovery = allow;
      if (outcome === 'terminal-error') throw new Error('Profile authentication failed');
      return JSON.stringify({ state: { phase: 'disconnected' } });
    };
    if (outcome === 'network-disabled' || outcome === 'terminal-error') {
      await v.reconcile('available');
      assert.equal(networkRecovery, outcome !== 'network-disabled');
      assert.equal(records.pop(), outcome === 'network-disabled' ? 'failed cancelled' : 'failed recovery huks_decrypt');
    }
    v.onDestroy();
    kit.enabled = originalEnabled;
    assert.deepEqual(retired, outcome === 'external' ? [] : ['active'], outcome + ' receipt ownership');
  }
  console.log('Harmony terminal and external exit receipt ownership passed');
  // Let a fresh UI read the extension's actual on-disk intent after process loss.
  const io = {
    OpenMode: { CREATE: fs.constants.O_CREAT, WRITE_ONLY: fs.constants.O_WRONLY },
    accessSync: fs.existsSync, readTextSync: path => fs.readFileSync(path, 'utf8'),
    openSync: (path, flags) => ({ fd: fs.openSync(path, flags) }),
    closeSync: file => fs.closeSync(file.fd), writeSync: fs.writeSync, fsyncSync: fs.fsyncSync,
    renameSync: fs.renameSync, unlinkSync: fs.unlinkSync
  };
  const priorDiagnostics = kit.DropDiagnostics;
  const priorIO = kit.fileIo;
  kit.fileIo = { ...io, statSync: fs.statSync };
  const { Intent: DiskIntent } = loadModule('Session', {
    fileIo: io, util: { generateRandomUUID: require('node:crypto').randomUUID }
  });
  const saved = { enabled: kit.enabled, launch: kit.vpnExtension.startVpnExtensionAbility };
  for (const outcome of ['network-disabled', 'terminal-error', 'external', 'waiting_network', 'backoff']) {
    const killed = outcome === 'waiting_network' || outcome === 'backoff';
    const unexpected = killed || outcome === 'external';
    for (const onDrop of [true, false]) {
      const dir = fs.mkdtempSync(require('node:path').join(require('node:os').tmpdir(), 'xdial-session-'));
      const disk = new DiskIntent(dir);
      const ui = new api.SessionHost(dir, 'app', state => view = state);
      ui.intent = new DiskIntent(dir);
      try {
        const v = instance();
        v.context.filesDir = dir;
        v.intent = disk;
        v.session = disk.begin();
        disk.confirm(v.session);
        v.connectedAt = 1;
        const active = dir + '/vpn-active-' + v.session;
        let launches = 0;
        kit.vpnExtension.startVpnExtensionAbility = async () => { launches++; };
        kit.enabled = (_, key) => key === kit.Option.OnDrop ? onDrop :
          key === kit.Option.OnNetwork && outcome !== 'network-disabled';
        kit.default.recover = async (_, allow) => {
          if (killed) return JSON.stringify({ ...JSON.parse(status()), state: { phase: outcome, epoch } });
          if (allow) throw new Error('Profile authentication failed');
          return JSON.stringify({ state: { phase: 'disconnected' } });
        };
        io.unlinkSync = path => {
          if (path === active && !unexpected) throw new Error('unlink failed');
          fs.unlinkSync(path);
        };
        if (outcome !== 'external') await v.reconcile('available');
        // A process killed during network recovery cannot run onDestroy.
        if (killed) {
          assert.equal(v.lease.phase, outcome);
          assert.equal(v.closed, false);
          assert.equal(disk.current(), v.session);
          assert.equal(disk.confirmed(v.session), true);
        } else v.onDestroy();
        io.unlinkSync = fs.unlinkSync;
        // A fresh UI has a disk receipt but never saw a connected snapshot.
        kit.DropDiagnostics = loadModule('DropDiagnostics', kit).DropDiagnostics;
        kit.DropDiagnostics.attach(dir);
        ui.show();
        await ui.open();
        await tick(2000);
        await flushAlerts();
        assert.equal(launches, Number(unexpected && onDrop), outcome + ' onDrop=' + onDrop);
        if (unexpected) {
          const reopened = loadModule('DropDiagnostics', kit).DropDiagnostics;
          reopened.attach(dir);
          assert.match(reopened.report('zh'), /VPN 扩展已退出.*\n退出原因未知/, outcome);
        } else if (outcome === 'network-disabled') {
          assert.match(kit.DropDiagnostics.report('zh'), /暂无记录/);
        }
        assert.equal(fs.existsSync(dir + '/vpn-failure.json'), outcome === 'terminal-error');
        if (outcome === 'terminal-error') {
          assert.match(kit.DropDiagnostics.report('zh'), /配置认证失败/);
          assert.equal(kit.DropDiagnostics.readFailure(dir, 'another-session'), false);
          assert.doesNotMatch(fs.readFileSync(dir + '/vpn-failure.json', 'utf8'), /Profile authentication failed/);
        }
        if (!unexpected) assert.equal(view.title, '未连接');
        else if (!onDrop) assert.equal(view.title, '连接已中断，请手动重连');
        assert.equal(fs.existsSync(active), false);
      } finally {
        ui.close();
        io.unlinkSync = fs.unlinkSync;
        kit.enabled = saved.enabled;
        kit.vpnExtension.startVpnExtensionAbility = saved.launch;
        fs.rmSync(dir, { recursive: true, force: true });
      }
    }
  }
  kit.DropDiagnostics = priorDiagnostics;
  kit.fileIo = priorIO;
  console.log('Harmony disk receipt, terminal cleanup failure and foreground retry matrix passed');
  for (const [stage, input, expected] of [
    ['profile_read', '/private/profile password=secret', 'profile_read'],
    ['profile_read', 'Profile authentication failed', 'profile_read huks_decrypt'],
    ['profile_prepare', 'underlay bind failed: secret', 'profile_prepare network_bind'],
    ['engine_start', 'exit readiness failed', 'engine_start exit_readiness']
  ]) {
    await instance().fail(stage, new Error(input));
    assert.equal(records.pop(), 'failed ' + expected);
  }
  for (const [input, expected] of [
    ['underlay bind failed', 'network_bind'], ['VPN session start failed', 'engine_start'],
    ['exit readiness failed', 'exit_readiness'], ['VPN preparation failed', 'profile_prepare']
  ]) {
    kit.default.recover = async () => { throw new Error(input); };
    await instance().reconcile('retry');
    assert.equal(records.pop(), 'failed recovery ' + expected);
  }
  let confirmations = 0;
  const waiting = instance();
  waiting.intent.confirm = () => confirmations++;
  kit.default.recover = async () => JSON.stringify({ state: { phase: 'backoff', epoch: 1 },
    scenarios: { labels: [], selected: 0 }, delay: -1 });
  await waiting.reconcile('start');
  assert.equal(confirmations, 0);
  kit.default.recover = async () => status();
  await waiting.reconcile('retry');
  assert.equal(confirmations, 1);
  const snapshots = [];
  waiting.bus = { send(_, raw) { snapshots.push(JSON.parse(raw)); } };
  const readSnapshot = async () => {
    await waiting.answer(JSON.stringify({ generation: 'active', request: 'read' }));
    return snapshots.pop().outages;
  };
  assert.equal(await readSnapshot(), 0, 'startup retries are not outages');
  for (const phase of ['waiting_network', 'backoff', 'backoff', 'connected']) {
    kit.default.recover = async () => JSON.stringify({ ...JSON.parse(status()), state: { phase, epoch } });
    await waiting.reconcile('retry');
  }
  assert.equal(await readSnapshot(), 1, 'one outage retained across retries and recovery');
  clearTimeout(watchdog);
  console.log('Harmony failure redaction and readiness receipt passed');
})().catch(err => { console.error(err); process.exitCode = 1; });

// Reload the module against the same directory, as on a cold UI restart.
function testSettings() {
  const dir = fs.mkdtempSync(require('node:path').join(require('node:os').tmpdir(), 'xdial-display-'));
  const fileIo = {
    OpenMode: fs.constants, accessSync: fs.existsSync, readTextSync: path => fs.readFileSync(path, 'utf8'),
    openSync: path => ({ fd: fs.openSync(path, 'w') }), writeSync: fs.writeSync, fsyncSync: fs.fsyncSync,
    closeSync: file => fs.closeSync(file.fd), renameSync: fs.renameSync, unlinkSync: fs.unlinkSync
  };
  const reload = () => loadModule('DisplaySettings', { fileIo });
  try {
    const loadIntent = () => new (loadModule('Session', { fileIo,
      util: { generateRandomUUID: require('node:crypto').randomUUID } }).Intent)(dir);
    const original = loadIntent();
    const id = original.begin();
    original.confirm(id);
    original.interrupt(id);
    const cold = loadIntent();
    assert.equal(cold.current(), '');
    assert.equal(cold.interrupted(), true);
    assert.equal(cold.confirmed(id), false);
    const next = cold.begin();
    assert.throws(() => original.interrupt(id));
    assert.equal(cold.current(), next);
    assert.equal(cold.interrupted(), false);
    cold.requestStop(next);
    cold.clear(next);
    assert.equal(loadIntent().interrupted(), false);
    console.log('Harmony manual reconnect marker survives cold launch passed');
    const retryID = cold.begin();
    cold.confirm(retryID);
    cold.interrupt(retryID, true);
    assert.equal(loadIntent().interrupted(), true);
    assert.equal(loadIntent().takeRetry(id), false, 'old network event cannot consume a newer retry');
    assert.equal(loadIntent().takeRetry(retryID), true);
    assert.equal(loadIntent().takeRetry(), false);
    assert.equal(loadIntent().interrupted(), true);
    cold.clear(cold.begin());
    assert.equal(loadIntent().interrupted(), false);
    const settings = reload();
    assert.equal(settings.readMode(dir), 'bytes');
    for (const value of ['hidden', 'bits', 'bytes']) {
      settings.saveMode(dir, value);
      assert.equal(reload().readMode(dir), value);
    }
    for (const op of ['writeSync', 'fsyncSync', 'renameSync']) {
      const original = fileIo[op];
      fileIo[op] = () => {
        if (op === 'writeSync') return 1;
        throw new Error('storage unavailable');
      };
      assert.throws(() => settings.saveMode(dir, 'bits'));
      fileIo[op] = original;
      assert.deepEqual(fs.readdirSync(dir), ['speed-mode.v1']);
      assert.equal(settings.readMode(dir), 'bytes');
    }
    const prefs = loadModule('ConnectionSettings', { fileIo, ...settings });

    assert.equal(prefs.enabled(dir, prefs.Option.Automatic), true);
    assert.equal(prefs.enabled(dir, prefs.Option.LocationScenes), false);
    prefs.setOption(dir, prefs.Option.LocationScenes, true);
    assert.equal(loadModule('ConnectionSettings', {fileIo}).enabled(dir, prefs.Option.LocationScenes), true);
    prefs.setOption(dir, prefs.Option.LocationScenes, false);
    assert.equal(prefs.enabled(dir, prefs.Option.Automatic), true);
    prefs.setOption(dir, prefs.Option.Automatic, false);
    assert.equal(loadModule('ConnectionSettings', {fileIo}).enabled(dir, prefs.Option.Automatic), false);
    for (const key of [prefs.Option.NotifyDrop, prefs.Option.NotifyScene]) {
      assert.equal(prefs.enabled(dir, key), false, 'new installations start with alerts off');
      prefs.setOption(dir, key, true);
      assert.equal(loadModule('ConnectionSettings', {fileIo}).enabled(dir, key), true);
      prefs.setOption(dir, key, false);
    }
    const dataUse = loadModule('DataUse', {});
    for (const [english, statement] of [[false, '通知默认关闭，在本机产生。'],
      [true, 'Notifications are off by default and created on the device.']]) {
      assert.ok(dataUse.dataUseSections(english).some(section => section.points.includes(statement)));
    }
    assert.equal(prefs.enabled(dir, prefs.Option.OnDrop), true);
    prefs.setOption(dir, prefs.Option.OnDrop, false);
    assert.equal(loadModule('ConnectionSettings', {fileIo}).enabled(dir, prefs.Option.OnDrop), false);
    assert.equal(prefs.enabled(dir, prefs.Option.OnNetwork), true);
    prefs.setOption(dir, prefs.Option.OnNetwork, false);
    prefs.setOption(dir, prefs.Option.OnOpen, true);
    assert.equal(prefs.takeColdLaunch(dir), true);
    assert.equal(prefs.takeColdLaunch(dir), false);
    assert.equal(loadModule('ConnectionSettings', {fileIo}).enabled(dir, prefs.Option.OnNetwork), false);
    fs.writeFileSync(dir + '/speed-mode.v1', 'unknown');
    assert.throws(() => settings.readMode(dir));
    settings.saveMode(dir, 'bits');
    assert.equal(reload().readMode(dir), 'bits');
  } finally {
    fs.rmSync(dir, { recursive: true });
  }
}

function testRedaction() {
  const logs = [];
  const logger = loadModule('vpn/RecoveryLog', { hilog: { info: (...args) => logs.push(args) } });
  const secret = 'private-value';
  logger.record(secret, secret, 42, secret, 3, secret);
  logger.record(secret, 'check', 42, 'connected', secret, secret);
  assert.equal(logs.length, 0);
  logger.record(secret, secret, 42, 'connected', 3, secret);
  logger.record(secret, 'stop', 42);
  logger.record(secret, 'failed profile_read huks_decrypt');
  logger.record(secret, 'failed profile_read ' + secret);
  assert.equal(logs.length, 3);
  assert.deepEqual(logs[2].slice(3), ['failed profile_read huks_decrypt']);
  assert.deepEqual(logs[0].slice(3), ['connected', 3]);
  assert.deepEqual(logs[1].slice(3), ['stop']);
  assert.ok(!JSON.stringify(logs).includes(secret));
  for (const invalid of [secret, -1, 1.5, Number.MAX_SAFE_INTEGER + 1]) {
    assert.equal(kit.trafficTotal(invalid), '—');
  }
}
testSettings();
testRedaction();
console.log('Harmony settings persistence and diagnostic redaction passed');

const history = new kit.SessionHistory();
history.observe('未连接', 1);
history.observe('private-value', 2);
assert.deepEqual(history.recent(), []);
history.observe('正在连接', 3);
history.observe('正在连接', 4);
assert.deepEqual(history.recent().map(event => event.time), [3]);
for (let i = 0; i < 20; i++) history.observe(i % 2 ? '未连接' : '已连接', 5 + i);
assert.equal(history.recent().length, 12);
assert.equal(history.recent()[0].time, 24);
assert.doesNotMatch(api.diagnosticReport(view), /private-value|时间线|对象计数/);

const { DialMotion } = loadModule('DialMotion', {});
const wheel = new DialMotion();
wheel.begin(0, 0);
wheel.drag(4, 2);
assert.equal(wheel.rotation, 0);
for (const [index, angle] of wheel.angles.entries()) {
  wheel.begin(4.65 * Math.cos(angle), 4.65 * Math.sin(angle));
  assert.equal(wheel.active, index);
  for (let n = 1; n <= 12; n++) {
    wheel.drag(4.65 * Math.cos(angle + n / 2), 4.65 * Math.sin(angle + n / 2));
  }
  const stopAngle = (angle * 180 / Math.PI + wheel.rotation) % 360;
  assert.ok(stopAngle > 24 && stopAngle < 25);
  wheel.release();
  for (let frame = 0; frame < 60; frame++) wheel.advance(1 / 60, false);
  assert.equal(wheel.rotation, 0);
}
const pulls = [];
for (let frame = 0; frame < 600 && pulls.length < 6; frame++) {
  const before = wheel.active;
  wheel.advance(1 / 60, true);
  if (before < 0 && wheel.active >= 0) pulls.push(wheel.active);
}
assert.deepEqual(pulls, [1, 0, 3, 2, 0, 4]);
console.log('Harmony rotary dial limits, return and working sequence passed');
const layout = loadModule('HomeLayout', {});
assert.equal(layout.splitHome(390, 840), false);
assert.equal(layout.splitHome(840, 390), true);
assert.equal(layout.splitHome(1024, 1366), true);
assert.equal(layout.dialSize(390, 840), 250);
assert.ok(layout.dialSize(840, 390) <= 180);
const language = loadModule('Language', {});
assert.equal(language.localize('已连接', 'en'), 'Connected');
assert.equal(language.localize('已连接', 'zh'), '已连接');
