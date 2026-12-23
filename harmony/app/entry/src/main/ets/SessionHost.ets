import { SessionNotices } from './Notices';
import { localize } from './Language';
import { Option, enabled } from './ConnectionSettings';
import { ExtensionBinding } from './ExtensionBinding';
import { SessionKeepAlive, SessionStatus } from './SessionKeepAlive';
import { appManager } from '@kit.AbilityKit';
import { vpnExtension } from '@kit.NetworkKit';
import { Diagnostics, trafficTotal, EgressResult, parseEgress } from './Diagnostics';
import { Scenarios, command, Intent, QUERY, REPLY, Snapshot, Request, SwitchReceipt, vpnWant } from './Session';
import { SessionChannel } from './SessionChannel';

export class ViewState {
  title: string = '正在核对会话';
  connected: boolean = false;
  // A status poll without a snapshot cannot establish that the VPN stopped.
  reconciling: boolean = false;
  dialPhase: string = 'idle';
  switching: number = 0;
  completed?: SwitchReceipt;
  autoSuggestion: boolean = false;
  reconnect: number = 0;
  reconnectTicket: string = '';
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
export function diagnosticReport(view: ViewState, lang: string = 'zh'): string {
  const en = lang === 'en';
  const lines = [en ? 'XDial Diagnostics' : 'XDial 诊断', (en ? 'Status: ' : '会话状态：') + localize(view.title, lang)];
  const info = view.diagnostics;
  if (info) {
    lines.push((en ? 'Network: ' : '网络：') + localize(info.network, lang),
      (en ? 'Generation: ' : '连接代次：') + info.epoch.toString());
    if (view.connected) {
      const selected = view.scenarios.selected;
      if (Number.isSafeInteger(selected) && selected > 0) lines.push((en ? 'Scenario #: ' : '场景序号：') + selected.toString());
      lines.push((en ? 'Duration: ' : '连接时长：') + (view.duration || '—'),
        (en ? 'Download: ' : '下载：') + info.downloaded, (en ? 'Upload: ' : '上传：') + info.uploaded);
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
  private notices: SessionNotices = new SessionNotices();
  private previous?: Snapshot;
  private probeRequest: string = '';
  private probeTimer: number = -1;
  onProbe: (result: EgressResult) => void = () => {};

  private countryRequest: string = '';
  private countryTimer: number = -1;
  private resolveCountry?: (code: string) => void;

  private endCountry(code: string = ''): void {
    clearTimeout(this.countryTimer);
    this.countryRequest = '';
    this.resolveCountry?.(code);
    this.resolveCountry = undefined;
  }

  probeCountry(): Promise<string> {
    this.endCountry();
    if (!this.automatic || !this.ticket || !this.view.connected || this.stopping || this.disposed ||
      this.busy || !this.generation) return Promise.resolve('');
    const cmd = command(this.generation);
    cmd.probe = true;
    cmd.country = true;
    cmd.ticket = this.ticket;
    cmd.epoch = this.epoch;
    return new Promise<string>((resolve) => {
      this.countryRequest = cmd.request;
      this.resolveCountry = resolve;
      this.countryTimer = setTimeout(() => this.endCountry(), 7500);
      this.bus.send(QUERY, JSON.stringify(cmd));
    });
  }

  private resetProbe(): void {
    this.endCountry();
    clearTimeout(this.probeTimer);
    this.probeRequest = '';
    this.onProbe(new EgressResult());
  }

  probeEgress(): void {
    if (!this.visible || this.disposed || this.busy || this.stopping || !this.generation ||
      !this.ticket || !this.view.connected || this.probeRequest) return;
    const cmd = command(this.generation);
    cmd.probe = true;
    cmd.ticket = this.ticket;
    cmd.epoch = this.epoch;
    this.probeRequest = cmd.request;
    const pending = new EgressResult();
    pending.pending = true;
    this.onProbe(pending);
    this.probeTimer = setTimeout(() => {
      if (this.probeRequest !== cmd.request) return;
      this.probeRequest = '';
      const timeout = new EgressResult();
      timeout.failed = true;
      this.onProbe(timeout);
    }, 10000);
    this.bus.send(QUERY, JSON.stringify(cmd));
  }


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

  private launchTimer: number = -1;
  private dir: string;
  private bundle: string;
  private intent: Intent;
  private bus: SessionChannel;
  private update: (s: ViewState) => void;
  private generation: string = '';
  private pending: string = '';
  private selection?: Request;
  private suggestion?: SwitchReceipt;
  private approval: string = '';
  private sentAt: number = 0;
  private visible: boolean = false;
  // Background auto-routing still requires a fresh extension ticket. It cannot
  // confirm a reconnect, start a VPN or dismiss a pending user decision.
  automatic: boolean = false;
  private disposed: boolean = false;
  private ready: boolean = false;
  private busy: boolean = false;
  private deadline: number = -1;
  private check: number = -1;
  private ticket: string = '';
  private view: ViewState = new ViewState();
  private confirmedScenarios: Scenarios = new Scenarios();
  private epoch: number = -1;
  private stopping: boolean = false;
  private afterStop?: () => void;
  private restarted: boolean = false;

  constructor(dir: string, bundle: string, update: (s: ViewState) => void) {
    this.dir = dir;
    this.bundle = bundle;
    this.intent = new Intent(dir);
    this.bus = new SessionChannel(bundle);
    this.update = update;
  }

  async open(): Promise<void> {
    try {
      const stopping = this.intent.stopping();
      this.stopping = !!stopping;
      if (this.stopping) this.notices.stopped();
      this.generation = stopping || this.intent.current();
      await this.bus.listen(REPLY, raw => this.receive(raw));
      if (this.disposed) return;
      this.ready = true;
      if (this.visible) this.show();
    } catch {
      this.render('无法核对会话', undefined, 'attention');
    }
  }

  private render(title: string, state?: Snapshot, phase: string = 'idle', exited: boolean = false): void {
    if (this.disposed) return;
    if (this.ticket && (state?.phase !== 'connected' || state.ticket !== this.ticket ||
      state.epoch !== this.view.diagnostics?.epoch)) this.resetProbe();
    const view = new ViewState();
    this.ticket = '';
    if (!this.generation) this.confirmedScenarios = new Scenarios();
    if (!this.generation || this.stopping || (state && state.phase !== 'connected')) {
      this.selection = undefined;
      this.suggestion = undefined;
      this.approval = '';
    }
    view.scenarios = this.confirmedScenarios;
    if (state?.phase === 'connected' && state.scenarios && state.ticket) {
      view.notice = state.notice;
      const receipt = state.receipt;
      if (this.selection && receipt?.id === this.selection.request && receipt.outcome !== 'pending') {
        view.completed = { id: receipt.id, target: this.selection.selection ?? 0,
          automatic: !!this.selection.automatic, outcome: receipt.outcome };
        this.selection = undefined;
      }
      view.switching = this.selection?.selection ?? (receipt?.outcome === 'pending' ? receipt.target : 0);
      const target = state.reconnect ?? 0;
      if (receipt?.id !== this.suggestion?.id) this.approval = '';
      this.suggestion = receipt?.automatic && receipt.outcome === 'reconnect' && receipt.target === target ? receipt : undefined;
      if (Number.isSafeInteger(target) && target > 0 && target <= state.scenarios.labels.length &&
          target !== state.scenarios.selected && !view.switching && (!this.suggestion || !!this.approval)) {
        view.reconnect = target;
        view.autoSuggestion = !!this.suggestion;
        view.reconnectTicket = this.suggestion ? this.approval : state.ticket;
      }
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
    view.dialPhase = phase;
    if (state?.phase === 'failed' || state?.phase === 'waiting_network' || state?.phase === 'backoff') {
      view.dialPhase = 'attention';
    } else if (state?.phase === 'connecting' || state?.phase === 'closing') {
      view.dialPhase = 'working';
    } else if (state?.phase === 'connected') {
      view.dialPhase = 'connected';
    }
    view.connected = state?.phase === 'connected';
    view.reconciling = !state && !exited && !!this.generation && !this.stopping;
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
    this.afterStop = undefined;
    // Keep the live ticket for automatic network changes while hidden.
    if (this.automatic && this.view.connected && !this.stopping) return;
    this.invalidate();
    this.render('正在核对会话');
    if (this.stopping) this.verifyStop();
    else this.query();
  }

  private releaseBackground(): void {
    ExtensionBinding.release();
    SessionKeepAlive.release();
  }

  private background(state: Snapshot): void {
    if (state.phase === 'failed' || state.phase === 'closing' || state.phase === 'disconnected' ||
        !this.intent.confirmed(this.generation) || this.intent.current() !== this.generation) {
      this.releaseBackground();
      return;
    }
    if (state.phase === 'connected') this.restarted = false;
    ExtensionBinding.sync(this.generation, this.sentAt);
    const status = new SessionStatus();
    status.connected = state.phase === 'connected';
    status.up = state.upload;
    status.down = state.download;
    SessionKeepAlive.sync(this.generation, status);
  }

  close(): void {
    this.endCountry();
    clearTimeout(this.probeTimer);
    this.disposed = true;
    clearTimeout(this.launchTimer);
    this.invalidate();
    this.releaseBackground();
    this.bus.close();
  }

  private invalidate(): void {
    this.pending = '';
    clearTimeout(this.deadline);
    clearTimeout(this.check);
  }

  select(index: number, automatic: boolean = false, savedCount: number = 0): void {
    const active = this.view;
    if (this.selection || this.view.switching || !this.ticket || this.busy || this.disposed ||
        (!this.visible && !(automatic && this.automatic)) ||
        !Number.isSafeInteger(index) || index < 1 || index > Math.max(active.scenarios.labels.length, savedCount) ||
        index === active.scenarios.selected) return;
    this.invalidate();
    this.resetProbe();
    this.query(index, automatic);
    this.ticket = '';
    const pending = new ViewState();
    pending.title = '正在切换场景';
    pending.connected = true;
    pending.dialPhase = 'connected';
    pending.duration = active.duration;
    pending.scenarios = active.scenarios;
    pending.switching = index;
    pending.canStop = true;
    this.view = pending;
    this.update(pending);
  }

  private query(index?: number, automatic: boolean = false): void {
    if (this.disposed || this.stopping || !this.ready || this.busy || !this.generation || this.pending) return;
    clearTimeout(this.check);
    const cmd = command(this.generation);
    if (index !== undefined) {
      cmd.ticket = this.ticket;
      cmd.selection = index;
      cmd.epoch = this.epoch;
      cmd.automatic = automatic;
      this.selection = cmd;
      this.approval = '';
      this.suggestion = undefined;
    } else if (this.selection) {
      cmd.checkingSwitch = this.selection.request;
      cmd.ticket = this.selection.ticket;
    }
    this.pending = cmd.request;
    this.sentAt = Date.now();
    this.deadline = setTimeout(() => this.missing(cmd.request), 2000);
    this.bus.send(QUERY, JSON.stringify(cmd));
  }

  private receive(raw: string): void {
    if (this.stopping || this.disposed || this.busy || !this.generation) return;
    let state: Snapshot;
    try { state = JSON.parse(raw) as Snapshot; } catch { return; }
    if (!state || state.generation !== this.generation) return;
    // Probe replies have their own request and timeout, independent of the status poll.
    if (state.probe && state.country) {
      if (this.countryRequest && state.request === this.countryRequest && state.epoch === this.epoch &&
        state.ticket === this.ticket && this.view.connected) {
        const code = state.egress ?? '';
        this.endCountry(/^[A-Z]{2}$/.test(code) && code !== 'XX' ? code : '');
      }
      return;
    }
    if (state.probe) {
      if (!this.probeRequest || state.request !== this.probeRequest || state.epoch !== this.epoch ||
        state.ticket !== this.ticket || !this.view.connected) return;
      clearTimeout(this.probeTimer);
      this.probeRequest = '';
      this.onProbe(parseEgress(state.egress || ''));
      return;
    }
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
    // The extension reports the committed profile even during network recovery.
    // Keep its selection across status-only renders, never its switch ticket.
    const scenes = state.scenarios;
    if ((state.phase === 'connected' || state.phase === 'waiting_network' || state.phase === 'backoff') &&
        scenes && Array.isArray(scenes.labels) && Number.isSafeInteger(scenes.selected) &&
        scenes.selected > 0 && scenes.selected <= scenes.labels.length) {
      this.confirmedScenarios = scenes;
    }
    try {
      this.background(state);
    } catch {
      // Background ownership may be unavailable on this system.
    }
    try {
      if (state.phase === 'connected') {
        this.notices.connected(this.dir, scenes && scenes === this.confirmedScenarios ? scenes.selected : 0,
          state.outages);
      } else if (state.phase === 'waiting_network' || state.phase === 'backoff') {
        this.notices.lost(this.dir, true);
      } else if (state.phase === 'failed' || state.phase === 'disconnected') {
        this.notices.lost(this.dir, false);
      }
    } catch {
      // A platform service failure must not interrupt session reconciliation.
    }
    if (this.visible || this.automatic) this.render(title, state);
    const fast = state.phase === 'connected' || state.phase === 'closing' || state.phase === 'failed';
    this.check = setTimeout(() => this.query(), fast ? (this.visible ? 1000 : 5000) : 10000);
  }

  private async missing(request: string): Promise<void> {
    if (this.pending !== request) return;
    this.render(this.stopping ? '正在断开' : '正在核对会话', undefined, 'working');
    // A slow process query cannot prove that the extension exited.
    this.deadline = setTimeout(() => this.uncertain(request), 2000);
    try {
      const list = await appManager.getRunningProcessInformation();
      if (this.pending !== request || this.disposed) return;
      if (list.some(p => p.processName === this.bundle) &&
          !list.some(p => p.processName === this.bundle + ':vpn')) {
        const recover = !this.stopping && this.intent.current() === this.generation &&
          this.intent.confirmed(this.generation) && !this.restarted && enabled(this.dir, Option.OnDrop);
        this.releaseBackground();
        if (!this.stopping) this.notices.lost(this.dir, recover && this.visible, recover);
        // Never open a permission prompt in the background. Keep the verified
        // intent for show() to reconcile when the user returns.
        if (recover && !this.visible) {
          this.invalidate();
          // The exit is confirmed. Publish the loss so location monitoring ends now.
          this.render('连接已中断', undefined, 'attention', true);
          return;
        }
        this.intent.clear(this.generation);
        this.generation = '';
        this.stopping = false;
        this.invalidate();
        if (recover) {
          this.restarted = true;
          await this.start(true);
        } else {
          const confirmed = this.afterStop;
          this.afterStop = undefined;
          this.render('未连接');
          confirmed?.();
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
      this.render('正在断开', undefined, 'working');
      this.check = setTimeout(() => this.verifyStop(), 1500);
    } else {
      this.render('会话状态待确认', undefined, 'attention');
      this.check = setTimeout(() => this.query(), 5000);
    }
  }

  private verifyStop(): void {
    if (!this.stopping || !this.visible || this.disposed || this.busy) return;
    this.invalidate();
    this.pending = command(this.generation).request;
    this.missing(this.pending);
  }

  async start(recover: boolean = false, redialTarget: number = 0): Promise<void> {
    if (this.disposed || !this.ready || this.busy || this.generation) return;
    if (!recover) {
      this.notices.reset(redialTarget);
      this.restarted = false;
    }
    this.busy = true;
    this.invalidate();
    this.epoch = -1;
    this.render(recover ? '正在恢复连接' : '正在连接', undefined, 'working');
    let id = '';
    try {
      id = this.intent.begin();
      this.generation = id;
      // A system authorization dialog may never settle its promise. A fresh
      // reply or a durable receipt wins over a late timeout.
      this.launchTimer = setTimeout(() => {
        if (this.disposed || this.generation !== id || this.stopping) return;
        this.busy = false;
        this.invalidate();
        try {
          if (this.intent.confirmed(id)) {
            this.query();
            return;
          }
          this.intent.clear(id);
          this.generation = '';
          if (recover) this.notices.lost(this.dir, false);
          this.render('连接超时，请检查 VPN 授权', undefined, 'attention');
        } catch {
          this.render('会话状态待确认', undefined, 'attention');
          this.query();
        }
      }, 45000);
      await vpnExtension.startVpnExtensionAbility(vpnWant(this.bundle, command(this.generation)));
    } catch {
      if (this.disposed || this.generation !== id || !this.busy) return;
      clearTimeout(this.launchTimer);
      this.busy = false;
      try { this.intent.clear(this.generation); this.generation = ''; } catch {}
      if (recover) this.notices.lost(this.dir, false);
      this.render('未获得 VPN 授权或启动失败', undefined, 'attention');
      return;
    }
    if (this.disposed || this.generation !== id || !this.busy || this.stopping) return;
    this.busy = false;
    clearTimeout(this.launchTimer);
    this.render('正在核对会话');
    this.query();
  }

  // Automatic proposals are hidden until the current observation matches again.
  // A new confirmation token prevents a stale tap from authorizing even the same target.
  clearSuggestion(): void {
    this.approval = '';
    if (this.view.autoSuggestion) {
      this.view.reconnect = 0;
      this.view.reconnectTicket = '';
      this.view.autoSuggestion = false;
    }
  }

  offerSuggestion(id: string): void {
    if (!this.automatic || !this.ticket || !this.view.connected || this.view.switching ||
      !this.suggestion || this.suggestion.id !== id) return;
    this.approval = command(this.generation).request;
    this.view.reconnect = this.suggestion.target;
    this.view.reconnectTicket = this.approval;
    this.view.autoSuggestion = true;
    this.view.completed = undefined;
    this.update(this.view);
  }

  async reconnect(index: number, ticket: string, confirmed: () => void): Promise<void> {
    if (!this.visible || !ticket || !this.ticket || this.view.reconnectTicket !== ticket ||
        (this.view.autoSuggestion && (!this.automatic || this.approval !== ticket)) || this.view.reconnect !== index ||
        !this.view.connected || !this.view.canStop || this.stopping) return;
    await this.stop(confirmed);
  }

  async stop(confirmed?: () => void): Promise<void> {
    if (this.disposed || this.busy || !this.generation) return;
    this.afterStop = confirmed;
    const id = this.generation;
    this.busy = true;
    this.invalidate();
    this.render('正在断开', undefined, 'working');
    try {
      this.intent.requestStop(id);
      this.notices.stopped();
      this.releaseBackground();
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
      this.afterStop = undefined;
      this.render('断开请求失败', undefined, 'attention');
      this.query();
    }
  }
}
