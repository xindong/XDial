import { fileIo } from '@kit.CoreFileKit';
import { hiAppEvent, hilog } from '@kit.PerformanceAnalysisKit';

// Single writer in the UI process. Never persist raw event parameters, process
// names, messages, profile fields or network identifiers.
class Entry {
  at: number;
  kind: string;
  code: number;
  constructor(at: number, kind: string, code: number = 0) {
    this.at = at;
    this.kind = kind;
    this.code = code;
  }
}

class Journal {
  active: string = '';
  since: number = 0;
  outages?: number;
  drop?: Entry;
  dropStart: number = 0;
  dropSession?: string;
  killed?: Entry;
  related?: Entry;
  tasks: Entry[] = [];
}

interface TerminalFailure {
  id: string;
  at: number;
  kind: string;
}

const failureKinds = ['huks_decrypt', 'network_bind', 'profile_prepare', 'exit_readiness',
  'engine_start', 'engine_stop', 'network_listener', 'profile_read', 'vpn_create', 'process_protection',
  'core_create', 'network_snapshot', 'tun_create', 'recovery', 'session'];

interface KillParams {
  time?: number;
  reason?: string;
}

function validTime(at: number): boolean {
  return Number.isSafeInteger(at) && at > 0 && at <= 8640000000000000;
}

function category(reason: string): string {
  if (reason.startsWith('ResourceLeak(')) return 'ResourceLeak';
  return ['LowMemoryKill', 'SwapFull', 'ResourceLeak', 'UserRequest', 'aaForceStop',
    'KillApplication', 'ThreadBlock6S'].includes(reason) ? reason : 'unknown';
}

function describe(event: Entry, en: boolean): string {
  switch (event.kind) {
    case 'UserRequest': return en ? 'Task cleared by user' : '用户清理最近任务';
    case 'LowMemoryKill': return en ? 'Low system memory' : '系统内存不足';
    case 'SwapFull': return en ? 'Swap full' : '交换空间已满';
    case 'ResourceLeak': return en ? 'Resource limit exceeded' : '资源占用超限';
    case 'aaForceStop': return en ? 'Forced stop (aa)' : '通过 aa 强制停止';
    case 'KillApplication': return en ? 'App exited' : '应用主动退出';
    case 'ThreadBlock6S': return en ? 'Thread blocked' : '线程阻塞';
    case 'missing': return en ? 'VPN extension exited' : 'VPN 扩展已退出';
    case 'waiting_network': return en ? 'Waiting for network' : '等待可用网络';
    case 'backoff': return en ? 'Connection interrupted, retrying' : '连接中断，进入重试';
    case 'brief': return en ? 'Brief outage, reconnected' : '短暂断线，已恢复';
    case 'huks_decrypt': return en ? 'Profile authentication failed' : '配置认证失败';
    case 'network_bind': return en ? 'Network binding failed' : '网络绑定失败';
    case 'profile_prepare': return en ? 'VPN preparation failed' : 'VPN 准备失败';
    case 'exit_readiness': return en ? 'Outbound unavailable' : '出口不可用';
    case 'engine_start': return en ? 'Core startup failed' : '核心启动失败';
    case 'engine_stop': return en ? 'Core shutdown failed' : '核心停止失败';
    case 'network_listener': return en ? 'Network monitoring failed' : '网络监听失败';
    case 'profile_read': return en ? 'Profile read failed' : '配置读取失败';
    case 'vpn_create': return en ? 'VPN creation failed' : 'VPN 创建失败';
    case 'process_protection': return en ? 'Process protection failed' : '进程网络保护失败';
    case 'core_create': return en ? 'Core creation failed' : '核心创建失败';
    case 'network_snapshot': return en ? 'Network snapshot failed' : '网络状态读取失败';
    case 'tun_create': return en ? 'Tunnel creation failed' : '隧道创建失败';
    case 'recovery': return en ? 'VPN recovery failed' : 'VPN 恢复失败';
    case 'session':
    case 'failed': return en ? 'VPN session failed' : 'VPN 会话失败';
    case 'disconnected': return en ? 'Unexpected disconnect' : '会话意外断开';
    case 'active': return en ? 'Resumed (system activation)' : '已恢复（系统激活）';
    case 'resume': return en ? 'Resumed (suspension lifted)' : '已恢复（系统解除挂起）';
    case 'cancel':
    case 'suspend': {
      const title = event.kind === 'cancel' ? (en ? 'Cancelled' : '取消') : (en ? 'Suspended' : '挂起');
      const code = event.code;
      if (code === 4) return title + (en ? ' · low transfer rate' : ' · 传输速率过低');
      if (event.kind === 'cancel') {
        if (code === 1) return title + (en ? ' · user request' : ' · 用户取消');
        if (code === 2) return title + (en ? ' · system request' : ' · 系统取消');
        if (code === 3) return title + (en ? ' · notification removed' : ' · 用户移除通知');
      }
      return title + (Number.isSafeInteger(code) && code > 0 ? ' · #' + code : (en ? ' · unknown' : ' · 原因未知'));
    }
    default: return en ? 'Unknown cause' : '原因未知';
  }
}

export class DropDiagnostics {
  private static path: string = '';
  private static data: Journal = new Journal();
  private static watching: boolean = false;

  private static listener?: () => void;

  static subscribe(listener: () => void): void { DropDiagnostics.listener = listener; }

  static unsubscribe(listener: () => void): void {
    if (DropDiagnostics.listener === listener) DropDiagnostics.listener = undefined;
  }

  static attach(dir: string): void {
    if (!DropDiagnostics.path) {
      const path = dir + '/vpn-diagnostics.json';
      DropDiagnostics.path = path;
      try {
        if (fileIo.accessSync(path) && fileIo.statSync(path).size <= 8192) {
          const saved = JSON.parse(fileIo.readTextSync(path)) as Journal;
          if (typeof saved.active === 'string' && saved.active.length <= 64 && Array.isArray(saved.tasks) &&
            saved.tasks.length <= 8 && saved.tasks.every((e: Entry) => !!e && validTime(e.at)) &&
            (!saved.drop || validTime(saved.drop.at)) && (!saved.killed || validTime(saved.killed.at)) &&
            (!saved.related || validTime(saved.related.at))) DropDiagnostics.data = saved;
        }
      } catch { hilog.warn(0, 'XDial', 'diagnostics unavailable'); }
    }
    if (DropDiagnostics.watching) return;
    try {
      hiAppEvent.addWatcher({
        name: 'xdialTermination',
        appEventFilters: [{ domain: hiAppEvent.domain.OS, names: [hiAppEvent.event.APP_KILLED] }],
        onReceive: (domain: string, groups: hiAppEvent.AppEventGroup[]): void => {
          if (domain !== hiAppEvent.domain.OS) return;
          for (const group of groups) {
            for (const event of group.appEventInfos) {
              if (event.name !== hiAppEvent.event.APP_KILLED) continue;
              const params = event.params as KillParams;
              if (params && typeof params.time === 'number' && typeof params.reason === 'string') {
                DropDiagnostics.terminated(params.time, category(params.reason));
              }
            }
          }
        }
      });
      DropDiagnostics.watching = true;
    } catch { hilog.warn(0, 'XDial', 'termination watcher unavailable'); }
  }

  private static save(): void {
    try { DropDiagnostics.listener?.(); } catch { /* A closing sheet cannot block persistence. */ }
    const path = DropDiagnostics.path;
    if (!path) return;
    try {
      const file = fileIo.openSync(path + '.tmp', fileIo.OpenMode.CREATE | fileIo.OpenMode.WRITE_ONLY |
        fileIo.OpenMode.TRUNC);
      try {
        const text = JSON.stringify(DropDiagnostics.data);
        if (fileIo.writeSync(file.fd, text) !== text.length) return;
      } finally { fileIo.closeSync(file); }
      fileIo.renameSync(path + '.tmp', path);
    } catch { hilog.warn(0, 'XDial', 'diagnostics write failed'); }
  }

  // APP_KILLED may arrive after a cold launch, before or after reconciliation.
  // It describes an app termination, not necessarily the extension's own death.
  private static terminated(at: number, reason: string): void {
    if (!validTime(at) || at > Date.now()) return;
    const data = DropDiagnostics.data;
    const event = new Entry(at, reason);
    if (!data.killed || at > data.killed.at) data.killed = event;
    if (data.drop?.kind === 'missing' && validTime(data.dropStart) && at >= data.dropStart &&
      at <= data.drop.at && (!data.related || at > data.related.at)) data.related = event;
    DropDiagnostics.save();
  }

  static task(kind: string, code: number = 0): void {
    const tasks = DropDiagnostics.data.tasks;
    tasks.unshift(new Entry(Date.now(), kind, Number.isSafeInteger(code) ? code : 0));
    if (tasks.length > 8) tasks.pop();
    DropDiagnostics.save();
  }

  // The extension owns one bounded handoff file. It never writes the UI journal
  // or modifies the receipts used to decide whether automatic redial is safe.
  static failure(dir: string, id: string, kind: string): void {
    if (!dir || !/^[0-9a-fA-F-]{36}$/.test(id) || !failureKinds.includes(kind)) return;
    const path = dir + '/vpn-failure.json';
    try {
      const event: TerminalFailure = { id, at: Date.now(), kind };
      const text = JSON.stringify(event);
      const file = fileIo.openSync(path + '.tmp', fileIo.OpenMode.CREATE | fileIo.OpenMode.WRITE_ONLY |
        fileIo.OpenMode.TRUNC);
      try {
        if (fileIo.writeSync(file.fd, text) !== text.length) return;
        fileIo.fsyncSync(file.fd);
      } finally { fileIo.closeSync(file); }
      fileIo.renameSync(path + '.tmp', path);
    } catch { /* Failure to log must not prevent teardown. */ }
  }

  static readFailure(dir: string, id: string): boolean {
    const path = dir + '/vpn-failure.json';
    try {
      if (!fileIo.accessSync(path) || fileIo.statSync(path).size > 512) return false;
      const event = JSON.parse(fileIo.readTextSync(path)) as TerminalFailure;
      if (!id || event.id !== id || !validTime(event.at) || event.at > Date.now() ||
        !failureKinds.includes(event.kind)) return false;
      const data = DropDiagnostics.data;
      data.drop = new Entry(event.at, event.kind);
      data.dropSession = id;
      data.active = '';
      data.related = undefined;
      DropDiagnostics.save();
      return true;
    } catch { return false; }
  }

  static observe(id: string, phase: string, outages?: number): void {
    if (!id) return;
    const data = DropDiagnostics.data;
    if (phase === 'connected') {
      const count = outages !== undefined && Number.isSafeInteger(outages) && outages >= 0 ? outages : undefined;
      if (data.active === id) {
        if (count === undefined || (data.outages !== undefined && count <= data.outages)) return;
        if (data.outages !== undefined) {
          // Both edges occurred between snapshots. This is the observation time.
          data.drop = new Entry(Date.now(), 'brief');
          data.related = undefined;
        }
        data.outages = count;
        DropDiagnostics.save();
        return;
      }
      data.outages = count;
      data.active = id;
      data.since = Date.now();
    } else {
      if (!['missing', 'waiting_network', 'backoff', 'failed', 'disconnected'].includes(phase)) return;
      // Only SessionHost can report 'missing', after checking the durable
      // connection receipt. Keep a more specific outage already observed for it.
      const tracked = data.active === id;
      if (!tracked && (phase !== 'missing' || data.dropSession === id)) return;
      data.drop = new Entry(Date.now(), phase);
      data.dropSession = id;
      // Without a matching snapshot there is no safe APP_KILLED time window,
      // including for events delivered after another cold start.
      data.dropStart = tracked && validTime(data.since) ? data.since : 0;
      data.related = phase === 'missing' && validTime(data.dropStart) && data.killed && data.killed.at >= data.dropStart &&
        data.killed.at <= data.drop.at ? data.killed : undefined;
      data.active = '';
    }
    DropDiagnostics.save();
  }

  static report(lang: string): string {
    const data = DropDiagnostics.data;
    const en = lang === 'en';
    const line = (e: Entry): string => new Date(e.at).toLocaleString(en ? 'en-US' : 'zh-CN') +
      ' · ' + describe(e, en);
    const lines = [(en ? 'Last connection drop: ' : '最近一次断线：') +
      (data.drop ? line(data.drop) : (en ? 'None recorded' : '暂无记录'))];
    if (data.drop?.kind === 'missing') {
      lines.push(data.related ? (en ? 'App termination during session: ' : '会话期间应用终止：') +
        line(data.related) : (en ? 'Exit cause unknown' : '退出原因未知'));
    }
    if (data.killed && data.related?.at !== data.killed.at) {
      lines.push((en ? 'Last app termination: ' : '最近应用终止：') + line(data.killed));
    }
    if (data.tasks.length) lines.push(en ? 'Recent background tasks' : '最近长时任务');
    for (const task of data.tasks) lines.push(line(task));
    return lines.join('\n');
  }
}
