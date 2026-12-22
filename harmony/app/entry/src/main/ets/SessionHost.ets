import { appManager } from '@kit.AbilityKit';
import { vpnExtension } from '@kit.NetworkKit';
import { Diagnostics, trafficTotal } from './Diagnostics';
import { Scenarios, command, Intent, QUERY, REPLY, Snapshot, vpnWant } from './Session';
import { SessionChannel } from './SessionChannel';

export class ViewState {
  title: string = '正在核对会话';
  connected: boolean = false;
  switching: number = 0;
  duration: string = '';
  down: string = '—';
  up: string = '—';
  downBits: string = '—';
  upBits: string = '—';
  diagnostics?: Diagnostics;
  scenarios: Scenarios = new Scenarios();
  notice: string = '';
  canStart: boolean = false;
  canStop: boolean = false;
}

// Only local status labels and measured counters are shareable. Never include
// scenario names, account fields, notices, paths or raw SDK errors.
export function diagnosticReport(view: ViewState): string {
  const lines = ['XDial', '会话状态：' + view.title];
  const info = view.diagnostics;
  if (info) {
    lines.push('网络：' + info.network, '连接代次：' + info.epoch.toString());
    if (view.connected) {
      const selected = view.scenarios.selected;
      if (Number.isSafeInteger(selected) && selected > 0) lines.push('场景序号：' + selected.toString());
      lines.push('连接时长：' + (view.duration || '—'), '下载：' + info.downloaded, '上传：' + info.uploaded);
    }
  }
  return lines.join('\n');
}

function rate(bytes: number, millis: number, bits: boolean = false): string {
  const base = bits ? 1000 : 1024;
  const units = bits ? ['bit/s', 'kbit/s', 'Mbit/s', 'Gbit/s'] : ['B/s', 'KB/s', 'MB/s', 'GB/s'];
  let value = bytes * (bits ? 8000 : 1000) / millis;
  let unit = 0;
  while (value >= base && unit < units.length - 1) {
    value /= base;
    unit++;
  }
  return value.toFixed(1) + ' ' + units[unit];
}

function clockPart(n: number): string {
  return Math.floor(n).toString().padStart(2, '0');
}

export class SessionHost {
  private previous?: Snapshot;

  private traffic(view: ViewState, state: Snapshot): void {
    const last = this.previous;
    this.previous = undefined;
    if (!Number.isSafeInteger(state.sampledAt) || !Number.isSafeInteger(state.connectedAt) ||
        state.connectedAt < 0 || state.sampledAt < state.connectedAt) return;
    const seconds = Math.floor((state.sampledAt - state.connectedAt) / 1000);
    view.duration = clockPart(seconds / 3600) + ':' + clockPart(seconds / 60 % 60) + ':' + clockPart(seconds % 60);
    if (!Number.isSafeInteger(state.upload) || !Number.isSafeInteger(state.download) ||
        state.upload < 0 || state.download < 0) return;
    this.previous = state;
    if (!last || last.epoch !== state.epoch || last.connectedAt !== state.connectedAt ||
        last.network !== state.network || last.ticket !== state.ticket ||
        state.upload < last.upload || state.download < last.download) return;
    const elapsed = state.sampledAt - last.sampledAt;
    if (elapsed < 250 || elapsed > 5000) return;
    view.down = rate(state.download - last.download, elapsed);
    view.up = rate(state.upload - last.upload, elapsed);
    view.downBits = rate(state.download - last.download, elapsed, true);
    view.upBits = rate(state.upload - last.upload, elapsed, true);
  }

  private bundle: string;
  private intent: Intent;
  private bus: SessionChannel;
  private update: (s: ViewState) => void;
  private generation: string = '';
  private pending: string = '';
  private visible: boolean = false;
  private disposed: boolean = false;
  private ready: boolean = false;
  private busy: boolean = false;
  private deadline: number = -1;
  private check: number = -1;
  private ticket: string = '';
  private view: ViewState = new ViewState();
  private epoch: number = -1;
  private stopping: boolean = false;
  private restarted: boolean = false;

  constructor(dir: string, bundle: string, update: (s: ViewState) => void) {
    this.bundle = bundle;
    this.intent = new Intent(dir);
    this.bus = new SessionChannel(bundle);
    this.update = update;
  }

  async open(): Promise<void> {
    try {
      const stopping = this.intent.stopping();
      this.stopping = !!stopping;
      this.generation = stopping || this.intent.current();
      await this.bus.listen(REPLY, raw => this.receive(raw));
      if (this.disposed) return;
      this.ready = true;
      if (this.visible) this.show();
    } catch {
      this.render('无法核对会话');
    }
  }

  private render(title: string, state?: Snapshot): void {
    if (this.disposed) return;
    const view = new ViewState();
    this.ticket = '';
    if (state?.phase === 'connected' && state.scenarios && state.ticket) {
      view.scenarios = state.scenarios;
      view.notice = state.notice;
      this.ticket = state.ticket;
    }
    if (state) {
      const info = new Diagnostics(state.network, state.epoch);
      if (state.phase === 'connected') {
        info.uploaded = trafficTotal(state.upload);
        info.downloaded = trafficTotal(state.download);
        this.traffic(view, state);
      }
      view.diagnostics = info;
    }
    if (state?.phase !== 'connected') this.previous = undefined;
    view.title = title;
    view.connected = state?.phase === 'connected';
    view.canStart = this.ready && !this.busy && !this.generation;
    view.canStop = !this.busy && !!this.generation;
    this.view = view;
    this.update(view);
  }

  show(): void {
    this.visible = true;
    this.invalidate();
    this.render('正在核对会话');
    if (!this.ready || this.busy) return;
    if (!this.generation) {
      this.render('未连接');
      return;
    }
    if (this.stopping) this.verifyStop();
    else this.query();
  }

  hide(): void {
    this.visible = false;
    this.invalidate();
    this.render('正在核对会话');
  }

  close(): void {
    this.disposed = true;
    this.hide();
    this.bus.close();
  }

  private invalidate(): void {
    this.pending = '';
    clearTimeout(this.deadline);
    clearTimeout(this.check);
  }

  select(index: number): void {
    const active = this.view;
    if (!this.ticket || !this.visible || this.busy || this.disposed ||
        !Number.isSafeInteger(index) || index < 1 || index > active.scenarios.labels.length ||
        index === active.scenarios.selected) return;
    this.invalidate();
    this.query(index);
    this.ticket = '';
    const pending = new ViewState();
    pending.title = '正在切换场景';
    pending.connected = true;
    pending.duration = active.duration;
    pending.scenarios = active.scenarios;
    pending.switching = index;
    pending.canStop = true;
    this.update(pending);
  }

  private query(index?: number): void {
    if (!this.visible || this.disposed || !this.ready || this.busy || !this.generation || this.pending) return;
    clearTimeout(this.check);
    const cmd = command(this.generation);
    if (index !== undefined) {
      cmd.ticket = this.ticket;
      cmd.selection = index;
      cmd.epoch = this.epoch;
    }
    this.pending = cmd.request;
    this.deadline = setTimeout(() => this.missing(cmd.request), 2000);
    this.bus.send(QUERY, JSON.stringify(cmd));
  }

  private receive(raw: string): void {
    if (this.stopping || !this.visible || this.disposed || this.busy || !this.generation) return;
    let state: Snapshot;
    try { state = JSON.parse(raw) as Snapshot; } catch { return; }
    if (!state || state.generation !== this.generation) return;
    // An unsolicited change can only request a fresh read, never set UI state.
    if (state.request === '') {
      this.invalidate();
      this.render('正在核对会话');
      this.query();
      return;
    }
    if (!this.pending || state.request !== this.pending ||
        !Number.isSafeInteger(state.epoch) || state.epoch < 0 || state.epoch < this.epoch) return;
    let title: string;
    switch (state.phase) {
      case 'connecting': title = '正在连接'; break;
      case 'disconnected': title = '未连接'; break;
      case 'connected': title = '已连接'; break;
      case 'waiting_network': title = '等待网络'; break;
      case 'backoff': title = '正在重试'; break;
      case 'closing': title = '正在断开'; break;
      case 'failed': title = '连接失败'; break;
      default: return;
    }
    this.invalidate();
    this.epoch = state.epoch;
    this.render(title, state);
    const fast = state.phase === 'connected' || state.phase === 'closing' || state.phase === 'failed';
    this.check = setTimeout(() => this.query(), fast ? 1000 : 10000);
  }

  private async missing(request: string): Promise<void> {
    if (this.pending !== request) return;
    this.render(this.stopping ? '正在断开' : '正在核对会话');
    // A slow process query cannot prove that the extension exited.
    this.deadline = setTimeout(() => this.uncertain(request), 2000);
    try {
      const list = await appManager.getRunningProcessInformation();
      if (this.pending !== request || this.disposed) return;
      if (list.some(p => p.processName === this.bundle) &&
          !list.some(p => p.processName === this.bundle + ':vpn')) {
        const recover = !this.stopping && this.intent.current() === this.generation &&
          this.intent.confirmed(this.generation) && !this.restarted;
        this.intent.clear(this.generation);
        this.generation = '';
        this.stopping = false;
        this.invalidate();
        if (recover) {
          this.restarted = true;
          await this.start(true);
        } else {
          this.render('未连接');
        }
        return;
      }
    } catch {
      // Failed enumeration is inconclusive, just like a timeout.
    }
    this.uncertain(request);
  }

  private uncertain(request: string): void {
    if (this.pending !== request) return;
    this.invalidate();
    if (this.stopping) {
      this.render('断开结果待确认');
      this.check = setTimeout(() => this.verifyStop(), 1500);
    } else {
      this.render('会话状态待确认');
      this.check = setTimeout(() => this.query(), 5000);
    }
  }

  private verifyStop(): void {
    if (!this.stopping || !this.visible || this.disposed || this.busy) return;
    this.invalidate();
    this.pending = command(this.generation).request;
    this.missing(this.pending);
  }

  async start(recover: boolean = false): Promise<void> {
    if (this.disposed || !this.ready || this.busy || this.generation) return;
    if (!recover) this.restarted = false;
    this.busy = true;
    this.invalidate();
    this.epoch = -1;
    this.render(recover ? '正在恢复连接' : '正在连接');
    try {
      this.generation = this.intent.begin();
      await vpnExtension.startVpnExtensionAbility(vpnWant(this.bundle, command(this.generation)));
    } catch {
      if (this.disposed) return;
      this.busy = false;
      try { this.intent.clear(this.generation); this.generation = ''; } catch {}
      this.render('未获得 VPN 授权或启动失败');
      return;
    }
    if (this.disposed) return;
    this.busy = false;
    this.render('正在核对会话');
    this.query();
  }

  async stop(): Promise<void> {
    if (this.disposed || this.busy || !this.generation) return;
    const id = this.generation;
    this.busy = true;
    this.invalidate();
    this.render('正在断开');
    try {
      this.intent.requestStop(id);
      this.stopping = true;
      await vpnExtension.stopVpnExtensionAbility(vpnWant(this.bundle, command(id)));
    } catch {
      // The system may already be tearing down the process. Verify it below.
    }
    if (this.disposed) return;
    this.busy = false;
    if (this.stopping) {
      this.verifyStop();
    } else {
      this.render('断开请求失败');
      this.query();
    }
  }
}
