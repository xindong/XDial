import { Enterprise } from './Enterprise';
import { initializeSeed } from '../Seed';
import { common } from '@kit.AbilityKit';
import { ENTERPRISE } from '../PackageMode';
import { SpeedMode, readMode, saveMode } from '../DisplaySettings';
import { networkName } from '../Diagnostics';
import { SettingsCard } from './SettingsCard';
import { ProfileCard } from './ProfileCard';
import bridge from 'libxdialbridge.so';
import { hasProfile, loadSessionProfile } from '../Profile';
import { SessionHost, ViewState } from '../SessionHost';
import { Monitor, Network } from '../Network';

@Entry
@Component
struct Index {
  @State saved: boolean = false;
  @State replacing: boolean = false;
  @State importing: boolean = false;
  @State notice: string = '';

  @State mode: SpeedMode = SpeedMode.Bytes;
  @State settingsError: string = '';

  private changeMode(mode: SpeedMode): void {
    try {
      saveMode(this.getUIContext().getHostContext()!.filesDir, mode);
      this.mode = mode;
      this.settingsError = '';
    } catch {
      this.settingsError = '保存失败，已保留原设置，请重试';
    }
  }

  private monitor: Monitor = new Monitor();
  @State net: Network = new Network();
  @State error: string = '';

  @State session: ViewState = new ViewState();
  private host?: SessionHost;

  onPageShow(): void { this.host?.show(); }
  onPageHide(): void { this.host?.hide(); }

  aboutToAppear(): void {
    const ctx = this.getUIContext().getHostContext()!;
    try {
      this.mode = readMode(ctx.filesDir);
    } catch {
      this.settingsError = '读取失败，暂用默认单位。重新选择即可保存';
    }
    this.saved = hasProfile(ctx.filesDir);
    if (ENTERPRISE && !this.saved) {
      this.importing = true;
      initializeSeed(ctx as common.UIAbilityContext).then(() => {
        this.saved = hasProfile(ctx.filesDir);
      }).catch(() => {
        this.notice = '企业预置初始化失败';
      }).finally(() => { this.importing = false; });
    }
    this.host = new SessionHost(ctx.filesDir, ctx.applicationInfo.name, state => this.session = state);
    this.host.open();
    this.monitor = new Monitor();
    this.monitor.start((_event, net) => {
      this.net = net;
      this.error = '';
    }, message => this.error = message);
  }

  aboutToDisappear(): void {
    this.host?.close();
    this.monitor.stop();
  }

  @State wide: boolean = false;

  private networkLabel(): string {
    if (this.error) return '无法读取网络状态';
    if (this.net.index <= 0) return '暂无默认网络';
    return networkName(this.net.type);
  }

  private canDial(): boolean {
    return this.session.canStop || (this.session.canStart && this.saved && !this.importing &&
      !this.error && this.net.index > 0);
  }

  private async dial(): Promise<void> {
    if (!this.canDial()) return;
    if (this.session.canStop) {
      this.host?.stop();
    } else {
      this.notice = '';
      this.importing = true;
      try {
        const stored = await loadSessionProfile(this.getUIContext().getHostContext()!.filesDir);
        if (bridge.document(stored.profile, 'account_status', '', stored.selection) === 'missing') {
          this.notice = '请先在企业 VPN 账号中保存当前线路的账号和密码';
          return;
        }
        if (this.session.canStart && this.net.index > 0) this.host?.start();
      } catch {
        this.notice = '读取配置失败，请检查加密配置';
      } finally {
        this.importing = false;
      }
    }
  }

  @Builder
  connectionPanel() {
    Column({ space: 16 }) {
      Stack() {
        Button({ type: ButtonType.Circle }) {
          SymbolGlyph($r('sys.symbol.power')).fontSize(46)
            .fontColor([this.session.connected ? '#10343B' : '#E2F3F2'])
        }.width(118).height(118).backgroundColor(this.session.connected ? '#63E2BE' : '#345861')
        .enabled(this.canDial()).onClick(() => this.dial())
        .accessibilityText(this.session.canStop ? '断开 VPN' : '连接 VPN')
      }.width(150).height(150).borderRadius(75).backgroundColor('#21444C')
      .border({ width: 2, color: this.session.connected ? '#63E2BE' : '#79969C' })
      Text(this.session.title).fontSize(24).fontWeight(FontWeight.Medium).fontColor(Color.White)
        .textAlign(TextAlign.Center)
      if (this.session.connected) {
        Text(this.session.duration).fontFamily('monospace').fontSize(16).fontColor('#BED4D8')
        if (this.mode !== SpeedMode.Hidden) {
          Row() {
            this.speed(true)
            Divider().vertical(true).height(36).color('#436069')
            this.speed(false)
          }.width('100%').padding({ top: 12, bottom: 12 }).borderRadius(18).backgroundColor('#21444C')
        }
      }
      Text(this.canDial() ? (this.session.canStop ? '轻触拨盘断开' : '轻触拨盘连接') :
        (this.session.canStart && !this.saved ? '请先导入 Profile' : this.networkLabel()))
        .fontSize(14).fontColor('#BED4D8')
    }.width('100%').padding({ top: 32, bottom: 28, left: 16, right: 16 })
    .borderRadius(30).backgroundColor('#15353D')
  }

  @Builder
  speed(download: boolean) {
    Column({ space: 6 }) {
      Text(download ? '↓ 下载' : '↑ 上传').fontSize(13).fontColor('#BED4D8')
      Text(this.mode === SpeedMode.Bits ? (download ? this.session.downBits : this.session.upBits) :
          (download ? this.session.down : this.session.up)).fontFamily('monospace').fontColor(Color.White)
        .maxLines(1).minFontSize(11).maxFontSize(17)
    }.layoutWeight(1)
  }

  @Builder
  scenarioCard() {
    Column({ space: 10 }) {
      Text('场景').fontSize(18).fontWeight(FontWeight.Medium).fontColor('#18333B')
      if (this.session.notice) {
        Text(this.session.notice).fontSize(14).fontColor('#865410')
      }
      ForEach(this.session.scenarios.labels, (label: string, i: number) => {
        Row({ space: 8 }) {
          Text(label).fontSize(16).fontColor('#18333B').layoutWeight(1)
          if (i + 1 === this.session.scenarios.selected) {
            Text('✓ 当前').fontSize(14).fontColor('#00685F')
          } else if (i + 1 === this.session.switching) {
            LoadingProgress().width(22).height(22).color('#00685F')
          }
        }.width('100%').constraintSize({ minHeight: 50 }).padding(12).borderRadius(14)
        .backgroundColor(i + 1 === this.session.scenarios.selected ? '#DCF4EE' : '#F1F6F6')
        .accessibilityGroup(true).accessibilityText(label + (i + 1 === this.session.scenarios.selected ?
          '，当前场景' : '，轻触切换'))
        .enabled(this.session.switching === 0)
        .onClick(() => this.host?.select(i + 1))
      }, (label: string, i: number) => i.toString() + ':' + label)
    }.width('100%').padding(18).borderRadius(22).backgroundColor(Color.White)
    .alignItems(HorizontalAlign.Start)
  }

  @Builder
  settingsPanel() {
    Column({ space: 16 }) {
      if (this.session.scenarios.selected > 0) {
        this.scenarioCard()
      }
      ProfileCard({ replacing: $replacing, saved: $saved, importing: $importing, notice: $notice })
      if (this.saved && !this.replacing) {
        Enterprise({ profileDir: this.getUIContext().getHostContext()!.filesDir,
          idle: this.session.canStart, busy: $importing, notice: $notice })
      }
      SettingsCard({ session: this.session, mode: this.mode, error: this.settingsError,
        choose: (mode: SpeedMode) => this.changeMode(mode) })
    }.width('100%')
  }

  build() {
    Scroll() {
      Column({ space: 22 }) {
        Row() {
          Text('XDial').fontSize(30).fontWeight(FontWeight.Bold).fontColor('#18333B')
          Blank()
          Text(this.networkLabel()).fontSize(14).fontColor('#546D75')
        }.width('100%')
        if (this.wide) {
          Row({ space: 24 }) {
            Column() { this.connectionPanel() }.layoutWeight(1)
            Column() { this.settingsPanel() }.layoutWeight(1)
          }.width('100%').alignItems(VerticalAlign.Top)
        } else {
          this.connectionPanel()
          this.settingsPanel()
        }
      }.width('100%').constraintSize({ maxWidth: 980 }).padding(this.wide ? 32 : 18)
    }.width('100%').height('100%').backgroundColor('#F1F6F6')
    .align(this.wide ? Alignment.Center : Alignment.Top)
    .onAreaChange((_, area) => { this.wide = Number(area.width) >= 720; })
  }
}
