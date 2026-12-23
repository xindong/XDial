// Run the ArkTS selection code with deterministic network and location observations.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const ts = require(process.argv[2]);
function load(name, imports = {}, clock = globalThis) {
  let source = fs.readFileSync('harmony/app/entry/src/main/ets/' + name + '.ets', 'utf8');
  if (name === 'pages/Index') {
    // Run the actual controller methods without ArkUI decorators or the view builder.
    source = source.split('  @Builder')[0].replace('@Entry\n@Component\nstruct Index', 'export class Index')
      .replace(/@(State|Provide|Watch\('[^']+'\)) /g, '') + '}';
  }
  const js = ts.transpileModule(source, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 }
  }).outputText;
  const output = {};
  new Function('exports', 'require', 'setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', js)(output, () => imports,
    clock.setTimeout, clock.clearTimeout, clock.setInterval ?? setInterval, clock.clearInterval ?? clearInterval);
  return output;
}
let ssid = 'Office', directCalls = 0, selections = [], delayed;
let wifiEvent;
const wifi = { on: (_, handle) => {wifiEvent = handle;}, off: () => {wifiEvent = undefined;},
  isWifiActive: () => true, isConnected: () => true, getLinkedInfoSync: () => ({ ssid }) };
const auto = load('AutoScene', {default: wifi});
assert.equal(auto.parseAppleReply(' JP\n'), 'JP');
assert.equal(auto.parseAppleReply('XX'), '');
assert.equal(auto.parseCloudflareTrace('ip=192.0.2.1\nloc=cn'), 'CN');
assert.equal(auto.parseCloudflareTrace('loc=XX'), '');
const location = load('LocationScenes');
const office = { scenarioID: 'B', latitude: 30, longitude: 120 };
const fix = { ...office, timeStamp: 1000, accuracy: 20 };
assert.equal(location.validFix(fix, 62000), false);
assert.equal(location.validFix(fix, 2000), true);
const boundary = {...fix, latitude: 30.0027};
const home = {...office, scenarioID: 'A', latitude: 30.001};
assert.equal(location.matchPlace([home, office], fix, ''), 'B', 'nearest eligible place');
assert.equal(location.matchPlace([office], boundary, ''), '');
assert.equal(location.matchPlace([office], boundary, 'B'), 'B', 'retain inside uncertainty band');
assert.equal(location.matchPlace([office], {...fix, latitude: 30.01}, 'B'), '');
assert.equal(location.validFix({...fix, accuracy: 101}, 2000), false);
assert.equal(location.validFix({...fix, timeStamp: 3000}, 2000), false);
assert.equal(auto.appendSsid('Office', 'Office'), 'Office');
assert.equal(auto.appendSsid('Office', 'office'), 'Office\noffice');
assert.equal(auto.appendSsid('', 'Guest'), 'Guest');
assert.equal(auto.suggestedName('在家', ['在家', '在家 2']), '在家 3');
for (ssid of [' Office', 'Office ', 'a\nb', 'a\rb', '<unknown ssid>']) assert.equal(auto.readSsid().ssid, '');
ssid = 'Office';
const memory = new auto.SsidMemory();
assert.equal(memory.read(1).ssid, 'Office');
ssid = '<unknown ssid>';
assert.equal(memory.read(15000).ssid, 'Office');
assert.equal(memory.read(15001).ssid, '', 'borrowed names cannot renew themselves');
ssid = 'Office';
memory.read(20000);
const read = wifi.getLinkedInfoSync;
wifi.getLinkedInfoSync = () => {throw {code: 201};};
assert.equal(memory.read(20001).denied, true);
wifi.getLinkedInfoSync = read;
ssid = '';
assert.equal(memory.read(20002).ssid, '');
ssid = 'Office';
const guard = new auto.SwitchGuard();
guard.note('B', 'network1', 10);
assert.equal(guard.allows('B', 'network1', true, 11), false);
assert.equal(guard.allows('B', 'network2', true, 11), true);
assert.equal(guard.allows('B', 'network1', true, 600011), true);
const cache = new auto.ExitRegion();
cache.record('CN', false, 10);
assert.equal(cache.needsProbe(false, 11), false);
assert.equal(cache.needsProbe(true, 11), true);
cache.record('', true, 12);
assert.equal(cache.value(13), 'CN');
assert.equal(cache.needsProbe(true, 13), false);
assert.equal(cache.needsProbe(true, 5012), true);
assert.equal(cache.value(300010), '', 'failure cannot extend cached evidence');
cache.record('US', true, 300011);
assert.equal(cache.needsProbe(true, 300012), false);
cache.disconnected();
assert.equal(cache.needsProbe(true, 300013), true);
const saved = {places: [office], version: new Uint8Array([1]), scenarios: [{id:'A'}, {id:'B'}]};
const modules = {
  ...auto, ...location, loadSessionProfile: async () => ({version: saved.version, profile:'fixture'}),
  default: {document(raw, action, json) {
    if (action === 'switch_retry') return String([2000,5000,10000][Number(json)] ?? 0);
    assert.equal(action, 'auto_pick');
    const seen = JSON.parse(json);
    if (seen.ssid === 'Third') return '{"scenario_id":"C","reason":"wifi"}';
    if (seen.ssid === 'Office') return '{"scenario_id":"B","reason":"wifi"}';
    if (seen.country === 'DE') return '{}';
    return seen.country ? '{"scenario_id":"A","reason":"country"}' : '{"needs_country":true}';
  }}
};
const {AutomaticRouting} = load('AutomaticRouting', modules);
async function testCountrySurvey() {
  const timers = new Map(), requests = [];
  const clock = {
    setTimeout(fn, ms) { timers.set(ms, fn); return ms; },
    clearTimeout(ms) { timers.delete(ms); }
  };
  const http = {
    RequestMethod: {GET: 0}, HttpDataType: {STRING: 0},
    createHttp() {
      return {
        request(url) {
          this.url = url;
          requests.push(this);
          return new Promise(resolve => {
            this.reply = result => resolve({responseCode: 200, result});
          });
        },
        destroy() { this.destroyed = true; }
      };
    }
  };
  const {CountrySurvey} = load('AutoScene', {http}, clock);
  const survey = new CountrySurvey();
  const start = () => survey.lookup(() => true);
  const flush = () => new Promise(resolve => setImmediate(resolve));
  const cf = 'https://www.cloudflare.com/cdn-cgi/trace';
  const apple = 'https://gspe1-ssl.ls.apple.com/pep/gcc';
  let result = start();
  requests[0].reply('loc=SG');
  assert.equal(await result, 'SG');
  assert.deepEqual(requests.map(r => r.url), [cf]);
  assert.equal(timers.size, 0);

  result = start();
  requests[1].reply('loc=XX');
  await flush();
  assert.equal(requests[2].url, apple);
  requests[2].reply('CN');
  assert.equal(await result, 'CN');

  result = start();
  timers.get(1500)();
  assert.equal(requests[4].url, apple);
  requests[4].reply('JP');
  assert.equal(await result, 'JP');
  assert.ok(requests[3].destroyed);

  result = start();
  timers.get(1500)();
  requests[6].reply('invalid');
  await flush();
  requests[5].reply('loc=US');
  assert.equal(await result, 'US', 'slow primary can still win');

  result = start();
  timers.get(1500)();
  timers.get(6000)();
  assert.equal(await result, '');
  assert.ok(requests.every(r => r.destroyed));

  const stale = start();
  result = start();
  requests[9].reply('loc=JP');
  assert.equal(await stale, '');
  requests[10].reply('loc=CN');
  assert.equal(await result, 'CN');
  assert.equal(timers.size, 0);
  result = start();
  requests.at(-1).reply('loc=XX');
  await flush();
  requests.at(-1).reply('XX');
  assert.equal(await result, '', 'both invalid replies leave the region unknown');
  assert.equal(timers.size, 0);
  assert.ok(requests.every(r => r.url === cf || r.url === apple));
}
async function testPageRouting() {
  const Pane = {Home: 0, General: 1};
  const SettingsSheet = {Resources: 1, Diagnostics: 2, Account: 3};
  const {Index} = load('pages/Index', {...modules, Pane, SettingsSheet, Option: {}, enabled: () => false, setOption() {}});
  const connected = {connected: true, scenarios: {selected: 1}};
  const ctx = {};
  const create = () => {
    const routing = new AutomaticRouting();
    const page = Object.assign(Object.create(Index.prototype), {
      routing, saved, session: connected, pane: Pane.General, automatic: true, visible: true,
      net: {type: 'wifi', index: 2, netId: 1}, networkRevision: 1, editingWifi: new auto.WifiShortcut(),
      history: {observe() {}}, context: () => ctx, host: {}, refresh() {}, tryLaunch() {},
      choose: async index => { page.sessionChanged({...connected, switching: index}); },
      scheduleSurvey() { this.networkRevision++; routing.invalidate(); }
    });
    return page;
  };
  // Exercise the page debounce and the real routing scheduler with a virtual clock.
  const now = Date.now;
  let time = 1000, serial = 0;
  const jobs = new Map();
  const clock = {
    setTimeout(fn, ms) { jobs.set(++serial, {at: time + ms, fn}); return serial; },
    clearTimeout(id) { jobs.delete(id); }
  };
  const advance = async ms => {
    const end = time + ms;
    for (;;) {
      const next = [...jobs].sort((a,b) => a[1].at - b[1].at)[0];
      if (!next || next[1].at > end) break;
      jobs.delete(next[0]);
      time = next[1].at;
      next[1].fn();
      await new Promise(resolve => setImmediate(resolve));
    }
    time = end;
  };
  const makeScheduled = () => {
    const page = create();
    page.routing = new (load('AutomaticRouting', modules, clock).AutomaticRouting)();
    delete page.scheduleSurvey;
    page.host = {clearSuggestion() { page.session.reconnect = 0; }, offerSuggestion(id) {
      page.session = {...page.session, autoSuggestion: true, reconnect: 2, reconnectTicket: id};
    }};
    page.saved = {...saved, scenarios: [...saved.scenarios, {id:'C'}]};
    page.session = {...connected};
    page.attempts = [];
    page.choose = async index => {
      page.attempts.push(index);
      page.sessionChanged({...connected, switching: index});
    };
    return page;
  };
  const finish = (page, outcome) => {
    page.sessionChanged({connected:false, reconciling:true});
    page.sessionChanged({...connected, completed:{id:'B', target:2, automatic:true, outcome}});
  };
  try {
    Date.now = () => time;
    for (const outcome of ['failed', 'transient']) {
      const page = makeScheduled();
      await page.survey();
      const delays = outcome === 'failed' ? [] : [2000,5000,10000];
      for (const [i, delay] of delays.entries()) {
        finish(page, outcome);
        await advance(800);
        assert.equal(page.session.scenarios.selected, 1);
        assert.equal(page.attempts.length, i+1, 'status reconciliation must not bypass backoff');
        await advance(delay);
        assert.equal(page.attempts.length, i+2);
      }
      finish(page, outcome);
      for (let n = 0; n < 8; n++) {
        page.sessionChanged({connected:false, reconciling:true});
        page.sessionChanged({...connected});
        await advance(60000);
      }
      assert.equal(page.attempts.length, delays.length+1, 'no new budget on repeated snapshots');
      assert.equal(page.session.scenarios.selected, 1);
      saved.version[0]++;
      await page.survey();
      assert.equal(page.attempts.length, delays.length+2, 'changed profile starts a fresh intent');
      page.routing.stop(ctx);
    }
    for (const stop of ['toggle', 'disconnect']) {
      const page = makeScheduled();
      await page.survey();
      finish(page, 'transient');
      if (stop === 'toggle') page.toggleAuto(false);
      else {
        page.canDial = () => true;
        page.session.canStop = true;
        page.host.stop = () => page.sessionChanged({connected:false,canStart:true});
        page.manualDial();
      }
      await advance(90000);
      assert.deepEqual(page.attempts, [2]);
      page.routing.stop(ctx);
    }
    const slow = makeScheduled();
    await slow.survey();
    const identity = slow.routing.pendingNetwork;
    slow.sessionChanged({connected:false, reconciling:true});
    slow.sessionChanged({...connected, switching:2});
    await advance(12000);
    assert.deepEqual(slow.attempts, [2], 'old snapshots do not resubmit a pending candidate');
    slow.sessionChanged({connected:true, scenarios:{selected:2}, completed:{automatic:true, id:'slow', outcome:'committed'}});
    assert.equal(slow.routing.guard.allows('A', identity, true, time+599999), false);
    assert.equal(slow.routing.guard.allows('A', identity, true, time+600001), true);
    slow.routing.stop(ctx);
    const page = makeScheduled();
    await page.survey();
    finish(page, 'reconnect');
    await advance(800);
    assert.equal(page.session.reconnect, 2);
    ssid = 'Third';
    page.scheduleSurvey();
    assert.equal(page.session.reconnect, 0);
    await advance(800);
    assert.deepEqual(page.attempts, [2,3], 'new Wi-Fi supersedes the unconfirmed B');
    page.routing.stop(ctx);
  } finally { Date.now = now; ssid = 'Office'; }
  for (const visible of [true, false]) {
    const page = create();
    page.visible = visible;
    await page.survey();
    assert.equal(page.session.switching, 2, 'connected settings allow foreground and background selection');
    const network = page.routing.pendingNetwork;
    page.sessionChanged({connected: false, reconciling: true});
    page.sessionChanged({connected: false, reconciling: true});
    page.sessionChanged({...connected, switching: 2});
    await page.survey();
    assert.equal(page.routing.pending, 2);
    page.sessionChanged({connected: true, scenarios: {selected: 2}, completed: {id:'pick', automatic:true, outcome:'committed'}});
    assert.equal(page.routing.guard.allows('A', network, true, Date.now()), false, 'late confirmation records departure');
    page.routing.stop(ctx);
  }
  for (const result of [{connected: false, canStart: true}, {...connected, completed: {id:'pick', automatic:true, outcome:'failed'}}]) {
    const page = create();
    await page.survey();
    const network = page.routing.pendingNetwork;
    page.sessionChanged({connected: false, reconciling: true});
    page.sessionChanged(result);
    page.sessionChanged({connected: true, scenarios: {selected: 2}});
    assert.equal(page.routing.guard.allows('A', network, true, Date.now()), true, 'failed or stopped switches do not count');
    page.routing.stop(ctx);
  }
  for (const paused of [{editing: true, sheetVisible: true}, {sheetVisible: true, sheet: SettingsSheet.Account},
    {sheetVisible: true, editingWifi: {ssid: 'Office'}}, {session: {connected: false, canStart: true}}]) {
    const page = Object.assign(create(), paused);
    await page.survey();
    assert.ok(!page.session.switching, 'editing and offline settings do not switch');
    page.routing.stop(ctx);
  }
}
// A confirmed extension exit while hidden must end every location activity.
async function testBackgroundExit() {
  const flush = () => new Promise(resolve => setImmediate(resolve));
  const now = Date.now;
  let time = 1000, serial = 0, reads = 0, tasks = 0;
  const jobs = new Map(), running = new Set(), listeners = new Set(), waiting = [];
  const clock = {
    setTimeout(fn, ms) { jobs.set(++serial, {at: time + ms, fn}); return serial; },
    clearTimeout(id) { jobs.delete(id); },
    setInterval(fn, ms) { jobs.set(++serial, {at: time + ms, every: ms, fn}); return serial; },
    clearInterval(id) { jobs.delete(id); }
  };
  const advance = async ms => {
    const end = time + ms;
    for (;;) {
      const next = [...jobs].sort((a,b) => a[1].at - b[1].at)[0];
      if (!next || next[1].at > end) break;
      time = next[1].at;
      if (next[1].every) next[1].at += next[1].every;
      else jobs.delete(next[0]);
      next[1].fn();
      await flush();
    }
    time = end;
  };
  const here = () => ({...office, timeStamp: time, accuracy: 20});
  const kit = load('LocationScenes', {
    abilityAccessCtrl: {GrantStatus: {PERMISSION_GRANTED: 0}, createAtManager: () => ({checkAccessTokenSync: () => 0})},
    geoLocationManager: {LocationRequestPriority: {ACCURACY: 1, FIRST_FIX: 2},
      on: (_, options, cb) => listeners.add(cb), off: (_, cb) => listeners.delete(cb),
      getCurrentLocation: () => { reads++; return new Promise(resolve => waiting.push(() => resolve(here()))); }},
    wantAgent: {OperationType: {}, WantAgentFlags: {}, getWantAgent: async () => ({})},
    backgroundTaskManager: {BackgroundTaskMode: {}, BackgroundTaskSubmode: {}, ContinuousTaskRequest: class {},
      startBackgroundRunning: async () => { running.add(++tasks); return {continuousTaskId: tasks}; },
      stopBackgroundRunning: async (_, id) => { assert.ok(running.delete(id), 'stop this monitor by its task id'); },
      on() {}, off() {}}
  }, clock);
  let locationEnabled = true;
  const all = {...modules, ...kit};
  const {AutomaticRouting} = load('AutomaticRouting', all, clock);
  const {Index} = load('pages/Index', {...all, Pane: {Home: 0}, SettingsSheet: {Account: 3},
    Option: {LocationScenes: 1}, enabled: () => locationEnabled});
  const connected = {connected: true, scenarios: {selected: 2}};
  const ctx = {applicationInfo: {name: 'app', accessTokenId: 1}};
  let dials = 0;
  const page = Object.assign(Object.create(Index.prototype), {
    routing: new AutomaticRouting(), saved, session: connected, pane: 0, automatic: true, visible: true,
    net: {type: 'wifi', index: 2, netId: 1}, networkRevision: 1, foreground: 0, editingWifi: new auto.WifiShortcut(),
    history: {observe() {}}, context: () => ctx, refresh() {}, tryLaunch() {}, choose() {},
    host: {clearSuggestion() {}, show() {}, hide() {}, start() { dials++; }}
  });
  const settle = async () => { waiting.splice(0).forEach(done => done()); await flush(); };
  try {
    Date.now = () => time;
    page.survey();
    await flush();
    await settle();
    assert.equal(page.routing.place, 'B');
    assert.equal(running.size, 1);
    page.onPageHide();
    await advance(1000);
    page.sessionChanged({connected: false, reconciling: true, scenarios: {selected: 2}});
    assert.equal(running.size, 1, 'an unresolved check keeps monitoring');
    await advance(120000);
    assert.equal(waiting.length, 1, 'a sample is in flight when the extension exits');
    const before = reads, late = [...listeners][0];
    page.sessionChanged({connected: false, reconciling: false, canStart: false, canStop: true, scenarios: {selected: 2}});
    await flush();
    assert.deepEqual([running.size, listeners.size, page.routing.place], [0, 0, '']);
    await settle();
    late(here());
    assert.equal(page.routing.place, '', 'late fixes are ignored');
    page.scheduleSurvey();
    await advance(600000);
    assert.deepEqual([reads, running.size, listeners.size, dials], [before, 0, 0, 0]);
    page.onPageShow();
    page.sessionChanged({connected: false, reconciling: true, scenarios: {selected: 2}});
    await advance(5000);
    assert.equal(reads, before, 'returning alone does not resume monitoring');
    page.sessionChanged({...connected});
    await advance(800);
    await settle();
    assert.equal(page.routing.place, 'B');
    assert.equal(running.size, 1, 'monitoring resumes after the VPN reconnects');

    // Disable location just before the first periodic sample of the new session.
    await advance(119000);
    const samples = reads, stale = [...listeners][0];
    page.routing.pending = 1;
    page.sessionChanged({connected: false, reconciling: true, scenarios: {selected: 2}});
    assert.deepEqual([running.size, listeners.size], [1, 1]);
    locationEnabled = false;
    page.locationChanged();
    assert.deepEqual([running.size, listeners.size, page.routing.place], [0, 0, '']);
    stale(here());
    assert.equal(page.routing.place, '', 'disabled location ignores late fixes');
    await advance(2000);
    assert.equal(reads, samples, 'no periodic sample while reconciling');
    assert.equal(page.routing.pending, 1, 'disabling location preserves the pending switch');
    page.sessionChanged({...connected, scenarios: {selected: 1},
      completed: {id: 'switch', automatic: true, outcome: 'committed'}});
    assert.equal(page.routing.pending, 0);
    await advance(121000);
    assert.deepEqual([reads, running.size, listeners.size, dials], [samples, 0, 0, 0]);
  } finally { page.routing.stop(ctx); Date.now = now; }
  await flush();
  assert.equal(running.size, 0);
}
async function run() {
  await testPageRouting();
  await testBackgroundExit();
  await testCountrySurvey();
  let permission = false, listener, changes = 0;
  const reads = [];
  const kit = load('LocationScenes', {
    abilityAccessCtrl: { GrantStatus: {PERMISSION_GRANTED: 0},
      createAtManager: () => ({checkAccessTokenSync: (_, key) => permission && !key.includes('BACKGROUND') ? 0 : -1}) },
    geoLocationManager: {LocationRequestPriority: {ACCURACY: 1, FIRST_FIX: 2},
      on: (_, options, cb) => {listener = cb;}, off: () => {listener = undefined;},
      getCurrentLocation: async options => {
        reads.push([options.priority, options.timeoutMs]);
        if (options.priority === 2) throw new Error('cold');
        return {...fix, timeStamp: Date.now()};
      }}
  });
  const ctx = {applicationInfo: {accessTokenId: 1}};
  const timers = new Map();
  const clock = {setTimeout(fn, ms) {timers.set(ms, fn); return ms;}, clearTimeout(ms) {timers.delete(ms);}};
  const tracker = new (load('AutomaticRouting', {...modules, ...kit}, clock).AutomaticRouting)();
  const observe = (connected, visible, enabled) => tracker.observe(ctx, saved, connected, visible, enabled,
    () => changes++, () => assert.fail('tracking failed'));
  observe(true, true, true);
  assert.equal(listener, undefined);
  permission = true;
  observe(false, true, true);
  observe(true, true, false);
  assert.equal(listener, undefined);
  observe(true, true, true);
  try {
    await tracker.location.initial;
    assert.deepEqual(reads, [[2,2000],[1,5000]]);
    assert.equal(tracker.place, 'B');
    ssid = 'Other';
    const picks = [];
    await tracker.evaluate('', saved, 1, true, async () => assert.fail('place skips Direct'),
      () => true, () => {}, async index => { picks.push(index); return true; }, {type:'wifi', netId:7});
    assert.deepEqual(picks, [2], 'live place beats exit region');
    ssid = 'Office';
    const expire = [...timers.keys()].find(ms => ms > 590000 && ms <= 600000);
    timers.get(expire)();
    assert.equal(tracker.place, '');
    assert.equal(changes, 2);
    const late = listener;
    observe(true, false, true);
    late({...fix, timeStamp: Date.now()});
    assert.equal(tracker.place, '');
    assert.equal(listener, undefined);
  } finally { tracker.stop(ctx); }

  const hints = [];
  const routing = new AutomaticRouting();
  routing.observe(ctx, saved, true, true, false, () => routing.invalidate(), () => assert.fail());
  const direct = async () => {directCalls++; return 'JP';};
  const net = {name:'wlan0', type:'wifi', netId:1, index:2, gateways:'gw'};
  const shortcuts = [];
  const check = (active, probe = direct, connected = true) => routing.evaluate('', saved, active, connected, probe,
    () => true, zh => hints.push(zh), async index => { selections.push(index); return true; }, net,
    wifi => shortcuts.push(wifi));
  await check(1);
  assert.equal(shortcuts.at(-1).owner, 'B');
  assert.ok(shortcuts.at(-1).current());
  assert.deepEqual(selections, [2]);
  assert.equal(directCalls, 0);
  assert.deepEqual(hints, [''], 'no target reason until commit');
  routing.confirm(2, 'committed', 'pick');
  assert.match(hints.at(-1), /Wi-Fi/);
  ssid = '';
  await check(2);
  assert.equal(shortcuts.length, 1, 'a remembered SSID never creates an edit shortcut');
  assert.equal(shortcuts[0].current(), false);
  assert.equal(directCalls, 0, 'transient loss keeps the Wi-Fi match');
  wifiEvent(0);
  wifiEvent(1);
  await check(2);
  assert.equal(directCalls, 1);
  assert.deepEqual(selections, [2,1], 'a different identity can return immediately');
  routing.confirm(1, 'committed', 'pick');
  routing.stop(ctx);
  net.netId++;
  const pending = check(2, () => new Promise(resolve => {delayed = resolve;}));
  await Promise.resolve();
  routing.invalidate();
  delayed('US');
  await pending;
  assert.deepEqual(selections, [2,1], 'stale network reply discarded');
  routing.survey.lookup = async () => 'CN';
  await check(1, direct, false);
  assert.match(hints.at(-1), /CN/);
  await check(1);
  assert.match(hints.at(-1), /JP/, 'Direct replaces the preflight result');
  await check(1);
  assert.equal(directCalls, 2, 'verified observation reused');
  net.gateways = 'gw2';
  await check(2, async () => '');
  assert.match(hints.at(-1), /无法确定/, 'a new gateway cannot reuse a cached region');
  routing.stop(ctx);
  ssid = 'Office';
  routing.tracking = true;
  routing.permitted = () => true;
  routing.placeTime = Date.now();
  routing.place = 'A';
  await check(2);
  assert.equal(shortcuts.at(-1).owner, 'B', 'Wi-Fi owner remains independent of the nearby place');
  assert.equal(selections.at(-1), 1, 'place beats conflicting Wi-Fi');
  routing.confirm(1, 'committed', 'pick');
  assert.match(hints.at(-1), /地点/);
  routing.stop(ctx);
  await check(1);
  routing.invalidate();
  routing.confirm(2, 'committed', 'pick');
  assert.equal(hints.at(-1), '', 'retired VPN reply cannot restore a reason');
  const offline = async select => routing.evaluate('', saved, 1, false, direct, () => true,
    zh => hints.push(zh), select, net);
  await offline(async () => false);
  assert.equal(hints.at(-1), '', 'failed save does not publish the target reason');
  let finish;
  const saving = offline(() => new Promise(resolve => {finish = resolve;}));
  await Promise.resolve();
  assert.equal(hints.at(-1), '', 'no premature match while reloading the catalog');
  finish(true);
  await saving;
  assert.match(hints.at(-1), /Wi-Fi/);
  ssid = 'Guest';
  await check(1);
  const guest = shortcuts.at(-1);
  assert.equal(guest.ssid, 'Guest');
  assert.equal(guest.owner, '', 'an exit region never owns the Wi-Fi');
  ssid = 'Office';
  assert.equal(guest.current(), false, 'recheck before saving');
  console.log('Harmony automatic selection, Direct region, stale replies and location boundaries passed');
}
run().catch(error => { console.error(error); process.exitCode = 1; });
