// Drive the production background-task lifecycle without an OS scheduler.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const ts = require(process.argv[2]);

function load(name, kit) {
  const source = fs.readFileSync('harmony/app/entry/src/main/ets/' + name + '.ets', 'utf8');
  const js = ts.transpileModule(source, { compilerOptions: {
    module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020
  }}).outputText;
  const api = {};
  new Function('exports', 'require', 'Date', js)(api, () => kit, kit.clock || { now: () => 100000 });
  return api[name];
}

async function exercise(sdkApiVersion) {
  const events = {}, stopped = [], views = [], requests = [], active = new Set(), stopResolvers = new Map();
  let taskId = 0;
  let current = 'A';
  let stopping = '';
  let fail = false;
  let deferredResolve;
  let asyncStop = false;
  const kit = {
    deviceInfo: { sdkApiVersion }, hilog: { info() {}, warn() {} },
    fileIo: {
      accessSync(path) { return path.endsWith('/vpn-intent') ? !!current : path.endsWith('/vpn-stopping') && !!stopping; },
      readTextSync(path) { return path.endsWith('/vpn-intent') ? current : stopping; }
    },
    Intent: class {
      current() { return current; }
      stopping() { return stopping; }
    },
    wantAgent: { OperationType: { START_ABILITY: 1 }, WantAgentFlags: { UPDATE_PRESENT_FLAG: 1 },
      getWantAgent: async options => options },
    notificationManager: {
      SlotType: { LIVE_VIEW: 1 }, ContentType: { NOTIFICATION_CONTENT_SYSTEM_LIVE_VIEW: 1 },
      publish: async request => views.push(request)
    },
    backgroundTaskManager: {
      ContinuousTaskRequest: class {},
      BackgroundTaskMode: { MODE_DATA_TRANSFER: 1 },
      BackgroundTaskSubmode: { SUBMODE_LIVE_VIEW_NOTIFICATION: 3 },
      on: (name, callback) => { events[name] = callback; },
      off: name => { delete events[name]; },
      startBackgroundRunning: async (_, request) => {
        assert.deepEqual(request.backgroundTaskModes, [1]);
        assert.deepEqual(request.backgroundTaskSubmodes, [3]);
        requests.push(request);
        if (deferredResolve) return new Promise(resolve => { deferredResolve = () => {
          const task = { continuousTaskId: ++taskId, notificationId: taskId + 10 };
          active.add(task.continuousTaskId);
          resolve(task);
        }; });
        if (fail) throw new Error('request failed');
        const task = { continuousTaskId: ++taskId, notificationId: taskId + 10 };
        active.add(task.continuousTaskId);
        return task;
      },
      stopBackgroundRunning: async (_, id) => {
        stopped.push(id);
        if (asyncStop) {
          return new Promise(resolve => stopResolvers.set(id, () => {
            active.delete(id);
            resolve();
          }));
        }
        active.delete(id);
      }
    }
  };
  const ctx = { applicationInfo: { name: 'test' } };
  const trace = [];
  kit.DropDiagnostics = { task: (...args) => trace.push(args) };
  const task = load('SessionKeepAlive', kit);
  const flush = () => new Promise(resolve => setImmediate(resolve));
  const status = (phase = 'connected') => ({ phase, connected: phase === 'connected', up: 1500, down: 3 });

  task.attach(ctx);
  task.sync('A', status());
  await flush();
  assert.equal(requests.length, 0, 'API ' + sdkApiVersion + ' must not acquire while foreground');

  task.enterBackground('/files');
  await flush();
  assert.equal(requests.length, 1, 'API ' + sdkApiVersion + ' acquires on onBackground');
  assert.equal(task.canRecover('A'), true);
  assert.equal(task.canRecover('stale'), false);
  events.continuousTaskSuspend({ continuousTaskId: 1, suspendState: true, suspendReason: 4 });
  assert.equal(task.canRecover('A'), false);
  events.continuousTaskActive({ id: 1 });
  assert.equal(task.canRecover('A'), true);
  task.sync('A', status());
  task.enterBackground('/files');
  await flush();
  assert.equal(requests.length, 1, 'duplicate lifecycle/state callbacks do not duplicate acquisition');

  task.enterForeground();
  await flush();
  assert.equal(task.canRecover('A'), false);
  assert.deepEqual(stopped, [1], 'onForeground releases the task but leaves the intent alone');

  task.enterBackground('/files');
  await flush();
  assert.equal(requests.length, 2, 'a foreground/background cycle can acquire the same live session');
  active.delete(2);
  events.continuousTaskCancel({ id: 2, reason: 1 });
  events.continuousTaskCancel({ id: 2, reason: 1 });
  events.continuousTaskActive({ id: 2 });
  assert.deepEqual(trace, [['suspend', 4], ['active', 0], ['cancel', 1]]);
  task.sync('A', status());
  await flush();
  assert.equal(task.canRecover('A'), false);
  assert.equal(requests.length, 2, 'user cancellation blocks silent re-application for the session');
  task.enterForeground();

  current = 'B';
  task.enterBackground('/files');
  await flush();
  assert.equal(requests.length, 3, 'a new VPN generation clears the prior cancellation block');
  task.sync('B', status('disconnected'));
  await flush();
  assert.deepEqual(stopped.slice(-1), [3], 'disconnect releases the task');
  task.enterForeground();

  current = 'C';
  fail = true;
  task.enterBackground('/files');
  await flush();
  fail = false;
  task.sync('C', status());
  await flush();
  assert.equal(requests.length, 4, 'the failed request is recorded once');
  task.sync('C', status());
  await flush();
  assert.equal(requests.length, 4, 'a failed request does not silently retry');
  task.enterForeground();

  current = 'STOPPING';
  stopping = current;
  task.enterBackground('/files');
  await flush();
  assert.equal(requests.length, 4, 'a stopping transaction never acquires a background task');
  stopping = '';

  current = 'D';
  deferredResolve = () => {};
  task.enterBackground('/files');
  await flush();
  assert.equal(requests.length, 5, 'the first API request is in flight');
  task.enterForeground();
  task.enterBackground('/files');
  assert.equal(requests.length, 5, 're-entry waits for the first request instead of creating a second task');
  const resolveFirstRequest = deferredResolve;
  resolveFirstRequest();
  deferredResolve = undefined;
  await flush();
  await flush();
  await flush();
  assert.deepEqual(stopped.slice(-1), [4], 'late acquisition after release is cleaned up');
  assert.equal(requests.length, 6, 'the same background session acquires exactly one replacement task');
  assert.deepEqual([...active], [5], 'only the replacement task remains valid after the late result');
  asyncStop = true;
  task.enterForeground();
  task.enterBackground('/files');
  await flush();
  assert.equal(requests.length, 7, 're-entry does not wait on an unrelated asynchronous stop');
  assert.deepEqual([...active], [5, 6], 'the old stop is pending while the new task is already tracked');
  stopResolvers.get(5)?.();
  await flush();
  assert.deepEqual([...active], [6], 'the old asynchronous stop cannot stop the new task');
  task.enterForeground();
  stopResolvers.get(6)?.();
  await flush();
  assert.deepEqual([...active], [], 'the next foreground transition leaves no valid task');
  // Startup failed while the OS was still granting the task.
  asyncStop = false;
  current = 'E';
  deferredResolve = () => {};
  task.enterBackground('/files');
  await flush();
  task.release();
  current = '';
  deferredResolve();
  deferredResolve = undefined;
  await flush();
  assert.deepEqual([...active], [], 'a failed launch cannot keep its late task');
  assert.equal(requests.length, 8, 'no retry after the intent is cleared');

  // A new session must not wait for another progress update after the old task settles.
  current = 'F';
  deferredResolve = () => {};
  task.enterBackground('/files');
  await flush();
  task.release();
  current = 'G';
  task.enterBackground('/files');
  assert.equal(requests.length, 9);
  asyncStop = true;
  deferredResolve();
  deferredResolve = undefined;
  await flush();
  assert.equal(requests.length, 9, 'wait until the stale task is stopped');
  stopResolvers.get(8)();
  await flush();
  assert.equal(requests.length, 10, 'the latest session acquires immediately after cleanup');
  assert.deepEqual([...active], [9]);
  asyncStop = false;
  task.enterForeground();
  await flush();
  assert.deepEqual([...active], []);
  current = 'H';
  deferredResolve = () => {};
  task.enterBackground('/files');
  await flush();
  task.sync(current, status());
  deferredResolve();
  deferredResolve = undefined;
  await flush();
  assert.equal(views.at(-1).content.systemLiveView.title, 'XDial 已连接', 'publish fresh live status after acquisition');
  task.enterForeground();
  await flush();
  assert.deepEqual([...active], []);
  task.detach();
  assert.deepEqual(events, {});
}

(async () => {
  await exercise(22);
  await exercise(26);
  console.log('Harmony background lifecycle passed for API 22 and API 26');
})().catch(error => { console.error(error); process.exitCode = 1; });

// Recreate the UI process between delivery and reconciliation in either order.
function diagnostics() {
  let now = 10000, watcher, count = 0;
  const files = new Map();
  const kit = {
    clock: class extends Date { static now() { return now; } },
    hilog: { warn() {} },
    hiAppEvent: { domain: { OS: 'OS' }, event: { APP_KILLED: 'APP_KILLED' },
      addWatcher(w) { watcher = w; count++; } },
    fileIo: {
      OpenMode: {}, accessSync: p => files.has(p), statSync: p => ({ size: files.get(p).length }),
      readTextSync: p => files.get(p), openSync: fd => ({ fd }), closeSync() {},
      writeSync(p, value) { files.set(p, value); return value.length; },
      renameSync(a, b) { files.set(b, files.get(a)); files.delete(a); }
    }
  };
  function launch() {
    const log = load('DropDiagnostics', kit);
    log.attach('/files');
    log.attach('/files');
    return log;
  }
  function kill(time, reason) {
    watcher.onReceive('OS', [{ appEventInfos: [{ name: 'APP_KILLED',
      params: { time, reason, last_exit_detail_info: 'private-data' } }] }]);
  }
  let log = launch();
  assert.equal(count, 1);
  assert.deepEqual(watcher.appEventFilters, [{ domain: 'OS', names: ['APP_KILLED'] }]);
  log.observe('a', 'failed');
  log.observe('a', 'connected');
  log.task('suspend', 4);
  log.task('resume', 4);
  log.task('cancel', 3);
  assert.match(log.report('zh'), /暂无记录/);
  now += 1000;
  log = launch();
  log.observe('a', 'missing');
  kill(9000, 'UserRequest');
  assert.match(log.report('zh'), /退出原因未知/);
  kill(10500, 'LowMemoryKill');
  assert.match(log.report('zh'), /会话期间应用终止：.*系统内存不足/);
  log.observe('b', 'connected');
  now += 1000;
  kill(11500, 'UserRequest');
  log = launch();
  log.observe('b', 'missing');
  assert.match(log.report('en'), /App termination during session: .*Task cleared by user/);
  assert.match(log.report('zh'), /移除通知.*\n.*解除挂起.*\n.*传输速率过低/);
  log.observe('c', 'connected');
  log.observe('c', 'waiting_network');
  log.observe('c', 'backoff');
  log = launch();
  log.observe('c', 'missing');
  kill(11900, 'private-data');
  for (let i = 0; i < 15; i++) log.task('cancel', 2);
  log = launch();
  assert.match(log.report('zh'), /最近一次断线：.*等待可用网络/);
  assert.equal(log.report('zh').split('系统取消').length, 9);
  assert.doesNotMatch([...files.values()].join(''), /private-data/);
  // A prior session's start time must not link either early or late OS events.
  log.observe('old', 'connected');
  now += 1000;
  kill(now - 200, 'LowMemoryKill');
  log = launch();
  log.observe('receipt-only', 'missing');
  assert.match(log.report('zh'), /VPN 扩展已退出.*\n退出原因未知/);
  log = launch();
  kill(now - 100, 'UserRequest');
  assert.match(log.report('zh'), /退出原因未知/);
  assert.doesNotMatch(log.report('zh'), /会话期间应用终止/);
  assert.match(log.report('zh'), /最近应用终止：.*用户清理最近任务/);
  files.set('/files/vpn-diagnostics.json', '{');
  log = launch();
  assert.match(log.report('en'), /None recorded/);
  kit.fileIo.openSync = () => { throw Error('disk full'); };
  log.observe('d', 'connected');
  log.task('active');
}
diagnostics();
