import { WifiShortcut } from '../AutoScene';
import { AutomaticRouting } from '../AutomaticRouting';
import { enabled, Option, setOption, takeColdLaunch } from '../ConnectionSettings';
import { Intent } from '../Session';
import { common } from '@kit.AbilityKit';
import { initializeSeed } from '../Seed';
import { readLanguage } from '../Language';
import { splitHome } from '../HomeLayout';
import { SpeedMode, readMode } from '../DisplaySettings';
import { Account, Catalog, catalog } from '../Catalog';
import { hasProfile, saveSelection } from '../Profile';
import { SessionHost, ViewState } from '../SessionHost';
import { Monitor, Network } from '../Network';
import { Home } from './Home';
import { AccountEditor } from './Accounts';
import { Scenes } from './Scenes';
import { DiagnosticSheet } from './DiagnosticSheet';
import { SessionHistory, EgressResult } from '../Diagnostics';
import { Settings, Pane, SettingsSheet } from './Settings';

@Entry
@Component
struct Index {
  @Provide @Watch('locationChanged') locationRevision: number = 0;
  private surveyDeferred: boolean = false;
  @Provide lang: string = 'zh';
  @State saved: Catalog = new Catalog();
  @State busy: boolean = false;
  @State notice: string = '';
  @State mode: SpeedMode = SpeedMode.Bytes;
  @State @Watch('sheetChanged') sheetVisible: boolean = false;
  @State sheet: SettingsSheet = SettingsSheet.Resources;
  @State egress: EgressResult = new EgressResult();
  private history: SessionHistory = new SessionHistory();
  @State @Watch('editingChanged') editing: boolean = false;
  @State pane: Pane = Pane.Home;
  @State widthVp: number = 390;
  @State heightVp: number = 800;
  @State account: Account = new Account();
  private autoStart: boolean = false;
  @State automatic: boolean = false;
  @State autoHint: string = '';
  @State wifi: WifiShortcut = new WifiShortcut();
  @State editingWifi: WifiShortcut = new WifiShortcut();
  private routing: AutomaticRouting = new AutomaticRouting();
  @State launchSurvey: boolean = false;
  private lastSurvey: number = 0;
  private networkRevision: number = 0;

  private accountVersion: Uint8Array = new Uint8Array(0);
  @State net: Network = new Network();
  @State error: string = '';
  @State session: ViewState = new ViewState();
  private monitor: Monitor = new Monitor();
  private host?: SessionHost;
  private dir: string = '';
  private visible: boolean = false;
  private revision: number = 0;
  private foreground: number = 0;

  private toggleAuto(on: boolean): boolean {
    if (on === this.automatic) return true;
    try {
      setOption(this.dir, Option.Automatic, on);
    } catch {
      this.notice = this.lang === 'en' ? 'Could not save preference' : '无法保存自动选择偏好';
      return false;
    }
    this.autoStart = false;
    this.automatic = on;
    this.autoHint = '';
    this.wifi = new WifiShortcut();
    if (this.host) this.host.automatic = on;
    if (!on) {
      ++this.networkRevision;
      this.host?.clearSuggestion();
    }
    if (on) this.scheduleSurvey(0);
    else this.routing.stop(this.context());
    return true;
  }

  private scheduleSurvey(delay: number = 800): void {
    if (!this.automatic) return;
    ++this.networkRevision;
    this.host?.clearSuggestion();
    if (this.session.autoSuggestion) {
      this.session.reconnect = 0;
      this.session.reconnectTicket = '';
      this.session.autoSuggestion = false;
    }
    // The VPN snapshot can disappear before the saved selection is reloaded.
    // Retire the old reason immediately.
    this.autoHint = '';
    this.wifi = new WifiShortcut();
    this.lastSurvey = 0;
    this.routing.schedule(() => {
      if (!this.launchSurvey) this.survey();
    }, delay);
  }

  private sheetChanged(): void {
    if (!this.sheetVisible) this.editingWifi = new WifiShortcut();
    // A network update while a sheet was open retired the old reason.
    if (!this.sheetVisible && (this.session.connected || this.pane === Pane.Home)) this.scheduleSurvey(0);
  }

  private editingChanged(): void {
    if (!this.editing && this.session.connected && this.sheetVisible && !this.editingWifi.ssid) this.scheduleSurvey(0);
  }

  private locationChanged(): void {
    // A pending session check can defer surveys, but never a location opt-out.
    if (!enabled(this.dir, Option.LocationScenes)) this.routing.stopLocation(this.context());
    this.scheduleSurvey(0);
  }

  private context(): common.UIAbilityContext {
    return this.getUIContext().getHostContext() as common.UIAbilityContext;
  }

  private async survey(): Promise<void> {
    if (!this.automatic || !this.host || this.busy || this.session.reconciling) return;
    if (!this.saved.scenarios.length) {
      this.autoHint = '';
      this.routing.stop(this.context());
      return;
    }
    const connected = this.session.connected;
    this.surveyDeferred = this.session.switching > 0;
    const revision = this.networkRevision;
    const current = (): boolean => this.networkRevision === revision && this.automatic && !this.busy && this.net.index > 0 && !this.error &&
      !this.session.switching && (!this.session.reconnect || this.session.autoSuggestion) &&
      (connected ? this.session.connected && !this.editing &&
        !(this.sheetVisible && (this.editingWifi.ssid !== '' || this.sheet === SettingsSheet.Account)) :
        this.visible && this.pane === Pane.Home && !this.sheetVisible && this.session.canStart);
    const hint = (zh: string, en: string): void => {
      if (current()) this.autoHint = this.lang === 'en' ? en : zh;
    };
    this.routing.observe(this.context(), this.saved, connected, this.visible, enabled(this.dir, Option.LocationScenes),
      () => this.scheduleSurvey(), () => {
        this.notice = this.lang === 'en' ? 'Location monitoring unavailable' : '地点监测不可用';
      });
    if (!current()) {
      if (this.net.index <= 0) this.autoHint = '';
      return;
    }
    hint('正在判断所在网络…', 'Checking network…');
    const active = this.session.scenarios.selected || this.saved.scenarios.findIndex(s => s.id === this.saved.selected) + 1;
    try {
      await this.routing.evaluate(this.dir, this.saved, active, connected,
        () => this.host?.probeCountry() ?? Promise.resolve(''), current, hint,
        async (index: number): Promise<boolean> => {
          await this.choose(index, true, revision);
          return connected ? this.session.switching === index || this.session.scenarios.selected === index :
            this.saved.scenarios[index - 1]?.id === this.saved.selected;
        }, this.net, wifi => { if (current()) this.wifi = wifi; },
        id => { if (current()) this.host?.offerSuggestion(id); });
      if (current()) this.lastSurvey = Date.now();
    } catch {
      hint('自动选择失败，保留当前场景', 'Could not select a scenario automatically.');
    }
  }

  private openWifi(): void {
    if (!this.automatic || this.busy || this.sheetVisible || this.session.switching || this.launchSurvey) return;
    if (this.net.type !== 'wifi' || !this.wifi.current()) {
      this.scheduleSurvey(0);
      return;
    }
    if (!this.session.canStart && (!this.session.connected || this.session.reconnect)) return;
    this.autoStart = false;
    this.notice = '';
    this.editingWifi = this.wifi;
    this.sheet = SettingsSheet.Resources;
    this.sheetVisible = true;
  }

  private openAccount(item: Account): void {
    this.autoStart = false;
    this.accountVersion = this.saved.version;
    this.account = item;
    this.sheet = SettingsSheet.Account;
    this.sheetVisible = true;
  }

  private back(): void {
    this.notice = '';
    if (this.sheetVisible) {
      if (this.editingWifi.owner) {
        this.editing = false;
        this.sheetVisible = false;
      } else if (this.editing) this.editing = false;
      else this.sheetVisible = false;
      return;
    }
    this.pane = this.pane === Pane.General ? Pane.Home : Pane.General;
    if (this.pane === Pane.Home) this.scheduleSurvey();
  }

  private required(): Account {
    const i = this.saved.scenarios.findIndex(s => s.id === this.saved.selected);
    const id = this.saved.cards[i]?.account;
    return this.saved.accounts.find(a => a.id === id) || new Account();
  }

  onPageShow(): void {
    this.visible = true;
    this.host?.show();
    this.scheduleSurvey();
  }

  onPageHide(): void {
    this.autoStart = false;
    this.visible = false;
    ++this.foreground;
    this.host?.hide();
    this.scheduleSurvey(0);
  }

  onBackPress(): boolean {
    if (this.pane === Pane.Home && !this.sheetVisible) return false;
    if (!this.busy) this.back();
    return true;
  }

  private async refresh(resurvey: boolean = true): Promise<void> {
    const revision = ++this.revision;
    this.busy = true;
    try {
      const data = hasProfile(this.dir) ? await catalog(this.dir) : new Catalog();
      if (revision === this.revision) this.saved = data;
    } catch {
      if (revision !== this.revision) return;
      this.saved = new Catalog();
      this.notice = '无法读取配置，请重新导入';
    } finally {
      if (revision === this.revision) {
        this.busy = false;
        if (resurvey) this.scheduleSurvey();
        this.tryLaunch();
      }
    }
  }

  private sessionChanged(state: ViewState): void {
    this.history.observe(state.title, Date.now());
    const connectedChanged = this.session.connected !== state.connected;
    const ready = !this.session.canStart && state.canStart;
    // A late switch reply can follow one or more snapshot-free status updates.
    const lost = (this.session.connected || this.session.reconciling) && !state.connected && !state.reconciling;
    if (ready || lost) this.routing.disconnected(this.context());
    this.session = state;
    const result = state.completed;
    if (result && result.automatic) this.routing.confirm(state.scenarios.selected, result.outcome, result.id);
    if (connectedChanged || ready || result?.outcome === 'reconnect' || (this.surveyDeferred && !state.switching)) {
      this.surveyDeferred = false;
      this.scheduleSurvey();
    }
    if (ready && !this.busy) this.refresh();
    this.tryLaunch();
  }

  aboutToAppear(): void {
    const ctx = this.getUIContext().getHostContext()!;
    this.dir = ctx.filesDir;
    const intent = new Intent(this.dir);
    try {
      this.autoStart = takeColdLaunch(this.dir) && !intent.current() && !intent.stopping() && !intent.interrupted();
    } catch {
      this.autoStart = false;
    }
    this.automatic = enabled(this.dir, Option.Automatic);
    this.lang = readLanguage(this.dir);
    try {
      this.mode = readMode(this.dir);
    } catch {
      this.notice = this.lang === 'en' ? 'Using the default speed unit' : '无法读取偏好，已使用默认速率单位';
    }
    this.host = new SessionHost(this.dir, ctx.applicationInfo.name, state => this.sessionChanged(state), this.context());
    this.host.automatic = this.automatic;
    this.host.onProbe = (result: EgressResult) => { this.egress = result; };
    this.busy = true;
    const revision = ++this.revision;
    initializeSeed(ctx as common.UIAbilityContext).catch(() => {
      this.notice = this.lang === 'en' ? 'Could not load the company preset' : '企业预置初始化失败';
    }).finally(() => {
      if (revision === this.revision) this.refresh();
    });
    this.host.open();
    this.monitor.start((_event, net) => {
      if (this.error || net.netId !== this.net.netId || net.type !== this.net.type || net.index !== this.net.index ||
        net.name !== this.net.name || net.gateways !== this.net.gateways) {
        this.routing.resetNetwork();
        this.scheduleSurvey();
      }
      const available = net.index > 0 && (this.error !== '' || this.net.index <= 0 ||
        net.netId !== this.net.netId || (!this.net.validated && net.validated));
      this.net = net;
      if (available) this.host?.networkAvailable();
      this.error = '';
      this.tryLaunch();
    }, () => {
      this.routing.resetNetwork();
      this.error = '无法读取网络状态';
      this.scheduleSurvey();
    });
  }

  aboutToDisappear(): void {
    ++this.revision;
    this.autoStart = false;
    this.visible = false;
    this.routing.stop(this.context());
    this.host?.close();
    this.monitor.stop();
  }

  private tryLaunch(): void {
    if (!this.autoStart || !this.visible || !this.session.canStart || this.busy || this.net.index <= 0) return;
    if (this.launchSurvey) return;
    if (this.automatic) {
      this.launchSurvey = true;
      const revision = this.networkRevision;
      this.routing.invalidate();
      this.survey().finally(() => {
        this.launchSurvey = false;
        if (revision !== this.networkRevision) {
          this.tryLaunch();
          return;
        }
        if (this.autoStart && this.visible && this.session.canStart) this.finishLaunch();
      });
    } else this.finishLaunch();
  }

  private manualDial(): void {
    if (this.launchSurvey) {
      this.autoStart = false;
      this.routing.invalidate();
      this.autoHint = '';
      return;
    }
    if (this.session.canStart && this.automatic && Date.now() - this.lastSurvey > 20000) {
      this.notice = '';
      this.autoStart = true;
      this.tryLaunch();
      return;
    }
    this.dial();
  }

  private finishLaunch(): void {
    this.autoStart = false;
    if (this.pane === Pane.Home && !this.notice && this.canDial()) this.dial();
  }

  private canDial(): boolean {
    const account = this.required();
    return this.session.canStop || (this.session.canStart && this.saved.scenarios.length > 0 &&
      !this.busy && (!account.id || !!account.user) && !this.error && this.net.index > 0);
  }

  private dial(redialTarget: number = 0): void {
    this.autoStart = false;
    if (!this.canDial()) return;
    if (this.session.canStop) this.routing.disconnected(this.context());
    this.routing.invalidate();
    this.notice = '';
    if (this.session.canStop) this.host?.stop();
    else this.host?.start(redialTarget);
  }

  private reconnect(index: number, ticket: string): void {
    const target = this.saved.scenarios[index - 1]?.id;
    if (!target || this.busy || !this.visible) return;
    const foreground = this.foreground;
    this.host?.reconnect(index, ticket, () => this.resumeScenario(index, target, foreground));
  }

  // Called only after the old VPN process is gone. Do not redial on a late
  // file write, a failed save or a background/foreground round trip.
  private async resumeScenario(index: number, target: string, foreground: number): Promise<void> {
    const revision = ++this.revision;
    const current = (): boolean => this.visible && this.session.canStart &&
      this.foreground === foreground && this.revision === revision;
    this.busy = true;
    try {
      await saveSelection(this.dir, this.saved.version, index, current);
      const stored = await catalog(this.dir);
      if (revision === this.revision) this.saved = stored;
      if (!current() || stored.selected !== target) return;
      this.busy = false;
      if (this.canDial()) this.dial(index);
    } catch {
      this.notice = '场景保存失败，请重试';
    } finally {
      if (revision === this.revision) this.busy = false;
    }
  }

  private async choose(index: number, automatic: boolean = false, survey: number = 0): Promise<void> {
    if (!automatic) {
      this.autoStart = false;
      if (!this.toggleAuto(false)) return;
    }
    if (this.busy || this.session.switching || index < 1 || index > this.saved.scenarios.length) return;
    this.notice = '';
    if (this.session.connected) {
      const id = this.saved.cards[index - 1]?.account;
      if (id && !this.saved.accounts.find(item => item.id === id)?.user) {
        this.notice = this.lang === 'en' ? 'Disconnect and set up the VPN account first.' : '请先断开连接并设置该场景的 VPN 账号';
        return;
      }
      this.host?.select(index, automatic, this.saved.scenarios.length);
      return;
    }
    if (!this.session.canStart || this.saved.scenarios[index - 1].id === this.saved.selected) return;
    this.busy = true;
    try {
      const revision = this.revision;
      await saveSelection(this.dir, this.saved.version, index, () =>
        this.session.canStart && revision === this.revision && (!automatic ||
          (this.automatic && this.visible && survey === this.networkRevision)));
      await this.refresh(!automatic);
    } catch {
      this.notice = '场景保存失败，请重试';
    } finally {
      this.busy = false;
    }
  }

  private hint(): string {
    if (this.launchSurvey) return this.lang === 'en' ? 'Checking network… Tap to cancel' : '正在判断网络，轻点取消';
    if (this.error) return this.error;
    if (this.net.index <= 0) return '暂无默认网络';
    if (this.session.canStart && !this.saved.scenarios.length && !this.busy) return this.lang === 'en' ? 'Import a configuration first' : '请先导入配置';
    if (this.session.canStart && this.required().id && !this.required().user) return '请先设置 VPN 账号';
    if (this.session.canStart) return '轻点拨盘连接';
    return this.session.canStop ? '轻点拨盘取消' : '';
  }

  @Builder
  settingsSheet() {
    if (this.sheet === SettingsSheet.Account) {
      AccountEditor({ item: this.account, version: this.accountVersion, idle: this.session.canStart,
        busy: $busy, cancel: () => this.back(), done: async () => {
          await this.refresh();
          this.sheetVisible = false;
        } })
    } else if (this.sheet === SettingsSheet.Diagnostics) {
      DiagnosticSheet({ session: this.session, saved: this.saved, history: this.history,
        egress: this.egress, probe: () => this.host?.probeEgress(), back: () => this.back() })
    } else if (this.sheet === SettingsSheet.Resources) {
      Scenes({ wifi: this.editingWifi, connected: this.session.connected && !this.session.switching && !this.session.reconnect,
        wifiCurrent: () => this.visible && this.automatic && this.sheetVisible && this.net.type === 'wifi' &&
        !this.error && this.editingWifi.current(), editing: $editing, back: () => this.back(), choose: (index: number) => this.choose(index),
        idle: this.session.canStart, selected: this.session.scenarios.selected, saved: this.saved,
        busy: $busy, notice: $notice, reload: async () => {
          await this.refresh();
          if (this.editingWifi.ssid) this.sheetVisible = false;
        } })
    }
  }

  private dismissSheet(action: DismissSheetAction): void {
    if (this.busy) return;
    this.notice = '';
    if (action.reason === DismissReason.PRESS_BACK && this.editing && !this.editingWifi.owner) {
      this.editing = false;
      return;
    }
    this.editing = false;
    this.sheetVisible = false;
    action.dismiss();
  }

  build() {
    Column() {
      if (this.pane === Pane.Home) {
        Home({ wifi: this.wifi, openWifi: () => this.openWifi(), automatic: this.automatic, autoHint: this.autoHint, toggleAuto: (on: boolean) => { this.toggleAuto(on); },
          session: this.session, saved: this.saved, wide: splitHome(this.widthVp, this.heightVp),
          widthVp: this.widthVp, heightVp: this.heightVp,
          account: (item: Account) => this.openAccount(item), required: this.required(), mode: this.mode, hint: this.hint(),
          enabledDial: this.canDial(), busy: this.busy, message: this.notice, dial: () => this.manualDial(),
          reconnect: (index: number, ticket: string) => this.reconnect(index, ticket),
          select: (index: number) => this.choose(index), settings: () => {
            this.autoStart = false;
            this.pane = Pane.General;
          } })
      } else {
        Settings({ sheet: this.sheetVisible ? this.sheet : SettingsSheet.None,
          openSheet: (sheet: SettingsSheet) => {
            this.sheet = sheet;
            this.sheetVisible = true;
          }, mode: $mode, pane: $pane, busy: $busy, notice: $notice,
          saved: this.saved, session: this.session, wide: this.widthVp >= 700, shortSettings: this.heightVp < 430,
          openAccount: (item: Account) => this.openAccount(item), back: () => this.back(),
          reload: () => this.refresh() })
      }
    }.width('100%').height('100%').backgroundColor($r('app.color.canvas'))
    .onAreaChange((_, area) => { this.widthVp = Number(area.width); this.heightVp = Number(area.height); })
      .bindSheet(this.sheetVisible, this.settingsSheet(), {
        height: '96%',
        preferType: SheetType.BOTTOM,
        backgroundColor: $r('app.color.canvas'),
        maskColor: '#66000000',
        showClose: false,
        dragBar: false,
        onWillDismiss: (action: DismissSheetAction) => { this.dismissSheet(action); }
      })
  }
}
