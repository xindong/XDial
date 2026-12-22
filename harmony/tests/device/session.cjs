// Exercise the real ArkTS controller with deterministic timers and OS replies.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const ts = require(process.argv[2]);
const timers = new Map();
let serial = 0, current = '', receipt = '', reply, query, view;
let stoppingID = '';
let processes = ['app'], starts = 0, stops = 0;
class Intent {
  current() { return current; }
  stopping() { return stoppingID; }
  requestStop(id) {
    assert.equal(id, current || stoppingID);
    stoppingID = id;
    current = '';
  }
  begin() { return current = String(++serial); }
  clear(id) { assert.equal(id, current || stoppingID); stoppingID = current = receipt = ''; }
  confirmed(id) { return receipt === id; }
}
class SessionChannel {
  async listen(_, fn) { reply = fn; }
  send(_, data) { query = JSON.parse(data); }
  close() {}
}
const kit = {
  hilog: { info() {}, warn() {}, error() {} },
  Intent, SessionChannel, Scenarios: class { labels = []; selected = 0; },
  command: generation => ({ generation, request: String(++serial) }),
  vpnWant: (_, cmd) => cmd,
  appManager: { getRunningProcessInformation: async () => processes.map(processName => ({ processName })) },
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
Object.assign(kit, loadModule('Diagnostics', {}));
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
async function open() {
  const host = new api.SessionHost('', 'app', state => view = state);
  host.show();
  await host.open();
  return host;
}
(async () => {
  let host = await open();
  await Promise.all([host.start(), host.start()]);
  assert.equal(starts, 1);
  receipt = current;
  const first = query;
  host.hide();
  host.show();
  answer(first);
  assert.equal(view.title, '正在核对会话');
  answer(query);
  assert.equal(view.title, '已连接');
  host.close();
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
  assert.equal(timers.size, 0);
  assert.equal(view.connected, false);
  assert.equal(view.diagnostics, undefined);
  host.show();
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
  assert.equal(view.diagnostics, undefined);
  assert.equal(view.scenarios.selected, 1);
  host.select(2);
  assert.equal(query, pickRequest);
  sample(3667500, 100, 200, { ticket: 'two', notice: '切换失败，已保留原场景' });
  assert.equal(view.scenarios.selected, 1);
  assert.equal(view.switching, 0);
  assert.match(view.notice, /切换失败/);
  assert.doesNotMatch(api.diagnosticReport(view), /切换失败|保留原场景/);
  assert.match(api.diagnosticReport(view), /场景序号：1/);
  host.select(2);
  sample(3668500, 150, 300, { ticket: 'three', scenarios: { labels: ['A', 'B'], selected: 2 } });
  assert.equal(view.scenarios.selected, 2);
  assert.equal(view.up, '—');
  tick(1000);
  sample(3669500, 200, 400, { network: 'cellular', ticket: 'three' });
  assert.equal(view.diagnostics.network, '蜂窝网络');
  assert.equal(view.down, '—');
  tick(1000);
  sample(3675500, 300, 500, { network: 'cellular', ticket: 'three' });
  assert.equal(view.down, '—');
  tick(1000);
  sample(3676500, 350, 900, { network: 'cellular', ticket: 'three' });
  assert.equal(view.down, '400.0 B/s');
  assert.equal(view.up, '50.0 B/s');
  tick(1000);
  sample(3677500, 350, 900, { phase: 'waiting_network', network: 'private-value' });
  assert.equal(view.title, '等待网络');
  assert.equal(view.diagnostics.network, '—');
  assert.equal(view.diagnostics.downloaded, '—');
  assert.doesNotMatch(api.diagnosticReport(view), /private-value/);
  assert.equal(view.scenarios.selected, 0);
  tick(10000);
  sample(3678500, 350, 900);
  assert.equal(view.downBits, '—');
  console.log('Harmony home traffic and selection passed');
  processes.push('app:vpn');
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
  resolveLookup([{ processName: 'app' }]);
  await stalled;
  assert.equal(view.title, '已连接');
  assert.equal(starts, 1);

  // Hiding cancels the lookup deadline and discards its eventual result.
  await tick();
  const hidden = tick();
  host.hide();
  assert.equal(timers.size, 0);
  resolveLookup([{ processName: 'app' }]);
  await hidden;
  assert.equal(starts, 1);
  kit.appManager.getRunningProcessInformation = enumerate;
  host.show();
  answer(query);
  processes.pop();
  await tick();
  await tick();
  assert.equal(starts, 2);
  answer({ ...query, generation: first.generation });
  assert.equal(view.title, '正在核对会话');
  answer(query);
  // A manual stop wins even if the process list arrives after it.
  kit.appManager.getRunningProcessInformation = () => new Promise(resolve => { resolveLookup = resolve; });
  await tick();
  const stopping = tick();
  const staleLookup = resolveLookup;
  await Promise.all([host.stop(), host.stop()]);
  staleLookup([{ processName: 'app' }]);
  await stopping;
  assert.equal(view.title, '正在断开');
  await tick(2000);
  assert.equal(view.title, '断开结果待确认');
  assert.equal(view.canStart, false);
  answer(query);
  assert.equal(view.title, '断开结果待确认');
  host.close();
  resolveLookup([{ processName: 'app' }]);
  processes.push('app:vpn');
  kit.appManager.getRunningProcessInformation = enumerate;
  assert.equal(starts, 2);
  assert.equal(stops, 1);
  host = await open();
  assert.equal(view.title, '断开结果待确认');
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

  const scene = fs.readFileSync('harmony/app/entry/src/main/ets/vpn/ScenarioSession.ets', 'utf8');
  let attempts = 0, commits = 0, fail = true;
  kit.util = { generateRandomUUID: () => String(++serial) };
  kit.default = { selectScenario() {
    if (fail) throw Error('candidate');
    commits++;
  } };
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
  fail = false;
  const ticket = session.ticket;
  await pick(2);
  await Promise.resolve();
  assert.equal(session.view.selected, 2);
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
  const vpn = new api.default();
  vpn.context = { filesDir: '' };
  vpn.session = 'active';
  vpn.handle = 1;
  vpn.intent = { current: () => 'active', confirm() {}, retire() {} };
  vpn.vpn = { destroy() { order.push('destroy'); } };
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
  const closing = vpn.close();
  assert.deepEqual(order, []);
  release();
  await closing;
  await vpn.reconcile('retry');
  assert.equal(calls, 2);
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
