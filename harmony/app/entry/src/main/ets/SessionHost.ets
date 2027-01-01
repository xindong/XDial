import { DropDiagnostics } from './DropDiagnostics';
import { Option, enabled } from './ConnectionSettings';
import { ExtensionBinding } from './ExtensionBinding';
import { SessionNotices } from './Notices';
import { localize } from './Language';
import { SessionKeepAlive, SessionStatus } from './SessionKeepAlive';
import { process } from '@kit.ArkTS';
import { appManager, common } from '@kit.AbilityKit';
import { connection, vpnExtension } from '@kit.NetworkKit';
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
  private binding: ExtensionBinding;
  private sentAt: number = 0;
  private update: (s: ViewState) => void;
  private generation: string = '';
  private pending: string = '';
  private selection?: Request;
  private suggestion?: SwitchReceipt;
  private approval: string = '';
  private visible: boolean = false;
  // Background auto-routing still requires a fresh extension ticket. It cannot
  // confirm a reconnect, start a VPN or dismiss a pending user decision.
  automatic: boolean = false;
  private disposed: boolean = false;
  private ready: boolean = false;
  private busy: boolean = false;
  private deadline: number = -1;
  private silentChecks: number = 0;
  private check: number = -1;
  private ticket: string = '';
  private view: ViewState = new ViewState();
  private confirmedScenarios: Scenarios = new Scenarios();
  private epoch: number = -1;
  private stopping: boolean = false;
  private afterStop?: () => void;
  private interrupted: boolean = false;
  private retrying: boolean = false;
  private backgroundRetry: string = '';
  private backgroundAttempted: boolean = false;

  constructor(dir: string, bundle: string, update: (s: ViewState) => void, ctx?: common.UIAbilityContext) {
    this.dir = dir;
    this.bundle = bundle;
    this.intent = new Intent(dir);
    this.bus = new SessionChannel(bundle);
    this.binding = new ExtensionBinding(ctx, (id: string): void => {
      // A broken binding alone does not establish that the extension exited.
      if (id === this.generation) this.query();
    });
    this.update = update;
  }

  async open(): Promise<void> {
    try {
      const stopping = this.intent.stopping();
      this.stopping = !!stopping;
      if (this.stopping) this.notices.stopped();
      this.generation = stopping || this.intent.current();
      this.interrupted = !this.generation && this.intent.interrupted();
      await this.bus.listen(REPLY, raw => this.receive(raw));
      if (this.disposed) return;
      this.ready = true;
      if (this.visible) this.reconcileVisible(false);
    } catch {
      this.render('无法核对会话', undefined, 'attention');
    }
  }

  private render(title: string, state?: Snapshot, phase: string = 'idle'): void {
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
    view.reconciling = !state && !!this.generation && !this.stopping;
    view.canStart = this.ready && !this.busy && !this.generation;
    view.canStop = !this.busy && !!this.generation;
    this.view = view;
    this.update(view);
  }

  private renderIdle(): void {
    if (this.interrupted) this.render('连接已中断，请手动重连', undefined, 'attention');
    else this.render('未连接');
  }

  networkAvailable(): void {
    if (this.visible || this.disposed || !this.ready || this.busy || this.stopping) return;
    if (this.generation) {
      // The extension owns live network changes. Only ask for its current state.
      if (!this.selection) this.query();
    } else {
      this.tryBackgroundRetry();
    }
  }

  private vpnSlotFree(): boolean {
    try {
      for (const net of connection.getAllNetsSync()) {
        const caps = connection.getNetCapabilitiesSync(net);
        if (caps.bearerTypes.includes(connection.NetBearType.BEARER_VPN)) return false;
      }
      return true;
    } catch {
      // An incomplete view of other VPNs cannot authorize automatic startup.
      return false;
    }
  }

  private tryBackgroundRetry(): void {
    const id = this.backgroundRetry;
    if (!id || this.visible || this.disposed || this.generation || this.busy || this.stopping) return;
    try {
      if (!enabled(this.dir, Option.OnDrop) || !connection.hasDefaultNetSync()) return;
      if (this.backgroundAttempted || !this.vpnSlotFree() || !this.intent.takeRetry(id)) return;
      this.backgroundAttempted = true;
      this.backgroundRetry = '';
      void this.start(0, true);
    } catch { /* No conclusive network or ownership facts. Keep the foreground fallback. */ }
  }

  private resumeAfterDrop(renew: boolean = false): void {
    if (!this.visible) {
      this.renderIdle();
      this.tryBackgroundRetry();
      return;
    }
    this.backgroundRetry = '';
    if (this.interrupted) {
      try {
        if (this.vpnSlotFree() && this.intent.takeRetry() && enabled(this.dir, Option.OnDrop)) {
          if (renew) this.renewReplies();
          void this.start(0, true);
          return;
        }
      } catch { /* Uncertain ownership must not initiate a connection. */ }
    }
    this.renderIdle();
  }

  show(): void {
    this.backgroundAttempted = false;
    this.visible = true;
    this.reconcileVisible(true);
  }

  private reconcileVisible(renew: boolean): void {
    this.invalidate();
    this.render('正在核对会话');
    if (!this.ready || this.busy) return;
    if (!this.generation) {
      this.resumeAfterDrop(renew);
      return;
    }
    if (this.stopping) {
      this.verifyStop();
      return;
    }
    if (!renew) {
      this.query();
      return;
    }
    // The frozen UI may have lost its subscription. Bound the wait in case
    // the platform never completes renewal, and ignore superseded callbacks.
    const queryOnce = (): void => {
      if (this.check !== timer || !this.visible || this.disposed) return;
      clearTimeout(timer);
      this.check = -1;
      this.query();
    };
    const timer = setTimeout(queryOnce, 2000);
    this.check = timer;
    this.renewReplies().then(queryOnce);
  }

  private renewReplies(): Promise<void> {
    return this.bus.listen(REPLY, raw => this.receive(raw)).catch((): void => {
      // The previous subscriber stays active on failure.
    });
  }

  hide(): void {
    this.visible = false;
    this.afterStop = undefined;
    // Keep the live ticket for automatic network changes while hidden.
    if (this.automatic && this.view.connected && !this.stopping) {
      this.watchProgress();
      return;
    }
    this.invalidate();
    this.render('正在核对会话');
    if (this.stopping) this.verifyStop();
    else this.query();
  }

  // A killed extension cannot publish a final event. After two missed
  // progress updates, inspect local process state without sending traffic.
  private watchProgress(delay: number = 75000): void {
    clearTimeout(this.check);
    if (this.pending || this.busy || !this.generation) return;
    const id = this.generation;
    this.check = setTimeout(() => {
      if (this.visible || this.stopping || this.busy || this.disposed || this.pending ||
          this.generation !== id) return;
      this.pending = command(id).request;
      this.missing(this.pending);
    }, delay);
  }

  private releaseBackground(): void {
    this.binding.release();
    SessionKeepAlive.release();
  }

  private background(state: Snapshot): void {
    if (state.phase === 'failed' || state.phase === 'closing' || state.phase === 'disconnected' ||
        this.intent.current() !== this.generation) {
      this.releaseBackground();
      return;
    }
    const status = new SessionStatus();
    status.phase = state.phase;
    status.connected = state.phase === 'connected';
    status.up = state.upload;
    status.down = state.download;
    SessionKeepAlive.sync(this.generation, status);
    if (status.connected && this.intent.confirmed(this.generation)) {
      this.binding.attach(this.generation, this.sentAt);
    }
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
    this.check = -1;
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
      if (state.progress) {
        if (!this.visible && !this.pending && !this.selection) this.query();
        return;
      }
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
    this.silentChecks = 0;
    this.epoch = state.epoch;
    if (!this.stopping) DropDiagnostics.observe(this.generation, state.phase, state.outages);
    if (state.phase === 'connected') this.retrying = false;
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
    // A manual selection can finish after Home. Consume its receipt even
    // with automatic routing off, or every poll will request it again.
    if (this.visible || this.automatic || this.selection) this.render(title, state);
    // Background changes arrive from the extension. Only visible traffic
    // counters and outstanding transactions need follow-up reads.
    if (!this.visible && !this.selection && state.phase !== 'closing' && state.phase !== 'failed') {
      this.watchProgress();
      return;
    }
    const fast = state.phase === 'connected' || state.phase === 'closing' || state.phase === 'failed';
    this.check = setTimeout(() => this.query(), fast ? 1000 : 10000);
  }

  private async missing(request: string): Promise<void> {
    if (this.pending !== request) return;
    this.render(this.stopping ? '正在断开' : '正在核对会话', undefined, 'working');
    // A slow process query cannot prove that the extension exited.
    this.deadline = setTimeout(() => this.uncertain(request), 2000);
    try {
      const list = await appManager.getRunningProcessInformation();
      if (this.pending !== request || this.disposed) return;
      // A process name is not a component identifier. Only a complete
      // self-only result excludes every independent extension process.
      if (list.length === 1 && list[0].pid === process.pid) {
        const lost = !this.stopping && (this.retrying || this.intent.confirmed(this.generation));
        const retry = lost && !this.retrying && enabled(this.dir, Option.OnDrop);
        if (!this.stopping && !DropDiagnostics.readFailure(this.dir, this.generation) && lost) {
          // A retry can itself connect and die before its first UI snapshot.
          // Never infer a successful connection from the retry flag alone.
          try {
            if (!this.retrying || this.intent.confirmed(this.generation)) {
              DropDiagnostics.observe(this.generation, 'missing');
            }
          } catch { /* Diagnostics must not delay recovery. */ }
        }
        if (lost) this.intent.interrupt(this.generation, retry);
        else this.intent.clear(this.generation);
        this.backgroundRetry = retry && !this.visible && SessionKeepAlive.canRecover(this.generation) ?
          this.generation : '';
        this.releaseBackground();
        if (!this.stopping) this.notices.lost(this.dir, retry && this.visible, retry);
        this.interrupted = lost;
        this.generation = '';
        this.stopping = false;
        this.invalidate();
        const confirmed = this.afterStop;
        this.afterStop = undefined;
        this.resumeAfterDrop();
        if (!lost) confirmed?.();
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
      if (this.visible || this.selection) this.check = setTimeout(() => this.query(), 5000);
      else if (this.silentChecks < 2) {
        // Only recheck local process ownership. Never wake or redial an
        // extension on an inconclusive lookup. A fresh snapshot resets this budget.
        this.watchProgress(++this.silentChecks === 1 ? 15000 : 60000);
      }
    }
  }

  private verifyStop(): void {
    if (!this.stopping || !this.visible || this.disposed || this.busy) return;
    this.invalidate();
    this.pending = command(this.generation).request;
    this.missing(this.pending);
  }

  private failedLaunch(id: string): void {
    this.releaseBackground();
    if (this.retrying) {
      this.notices.lost(this.dir, false);
      this.interrupted = true;
      if (id) this.intent.interrupt(id);
    } else {
      this.intent.clear(id);
    }
    this.generation = '';
  }

  async start(redialTarget: number = 0, retry: boolean = false): Promise<void> {
    if (this.disposed || !this.ready || this.busy || this.generation) return;
    const backgroundAttempt = retry && !this.visible;
    this.backgroundRetry = '';
    this.retrying = retry;
    if (!retry) this.notices.reset(redialTarget);
    this.busy = true;
    this.invalidate();
    this.silentChecks = 0;
    this.epoch = -1;
    this.render(retry ? '正在恢复连接' : '正在连接', undefined, 'working');
    let id = '';
    try {
      if (!retry) this.renewReplies();
      id = this.intent.begin();
      this.interrupted = false;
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
          this.failedLaunch(id);
          if (retry) this.renderIdle();
          else this.render('连接超时，请检查 VPN 授权', undefined, 'attention');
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
      try {
        // A rejected background launch never took ownership. Do not loop on
        // network events. Recheck the preference at the next foreground only.
        if (id && this.intent.confirmed(id)) {
          this.query();
          return;
        }
        if (backgroundAttempt && id) {
          this.releaseBackground();
          this.intent.interrupt(id, true);
          this.generation = '';
          this.interrupted = true;
          this.resumeAfterDrop();
          return;
        }
        this.failedLaunch(id);
      } catch {
        this.render('会话状态待确认', undefined, 'attention');
        return;
      }
      if (retry) this.renderIdle();
      else this.render('未获得 VPN 授权或启动失败', undefined, 'attention');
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
      // A timeout only hands off to process verification. It must never
      // authorize a new connection or clear the durable stop marker.
      let timeout = -1;
      try {
        const stop = vpnExtension.stopVpnExtensionAbility(vpnWant(this.bundle, command(id)));
        await Promise.race<void>([stop, new Promise<void>(resolve => {
          timeout = setTimeout(() => resolve(), 10000);
        })]);
      } finally {
        clearTimeout(timeout);
      }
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
