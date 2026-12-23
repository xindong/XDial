import { canUseLocation, requestLocation } from '../LocationScenes';
import { common } from '@kit.AbilityKit';
import { authorize } from '../Notices';
import { Option, enabled, setOption } from '../ConnectionSettings';
import { SpeedMode, saveMode } from '../DisplaySettings';

@Component
export struct Preferences {
  @BuilderParam connectionHeading: () => void;
  @BuilderParam notificationHeading: () => void;
  @BuilderParam footer: () => void;
  @Consume lang: string;
  @Prop status: string;
  @Prop wide: boolean;
  @Link mode: SpeedMode;
  @Link notice: string;
  @Consume locationRevision: number;
  @State backgroundAllowed: boolean = false;
  @State backgroundDenied: boolean = false;
  @State locationScenes: boolean = false;
  @State locationDenied: boolean = false;
  @State onOpen: boolean = false;
  @State reconnectDrop: boolean = true;
  @State onNetwork: boolean = true;
  @State notifyDrop: boolean = false;
  @State notifyScene: boolean = false;
  @State requesting: boolean = false;
  @State denied: boolean = false;
  private dir: string = '';

  private tr(zh: string, en: string): string { return this.lang === 'en' ? en : zh; }

  aboutToAppear(): void {
    this.dir = this.getUIContext().getHostContext()!.filesDir;
    this.read();
  }

  private read(): void {
    this.notifyDrop = enabled(this.dir, Option.NotifyDrop);
    this.notifyScene = enabled(this.dir, Option.NotifyScene);
    this.backgroundAllowed = canUseLocation(this.getUIContext().getHostContext() as common.UIAbilityContext, true);
    this.locationScenes = enabled(this.dir, Option.LocationScenes);
    this.onOpen = enabled(this.dir, Option.OnOpen);
    this.reconnectDrop = enabled(this.dir, Option.OnDrop);
    this.onNetwork = enabled(this.dir, Option.OnNetwork);
  }

  private save(change: () => void): void {
    try {
      change();
      this.notice = '';
    } catch {
      this.notice = '保存失败，已保留原设置';
    }
    this.read();
  }

  private async change(option: Option, value: boolean): Promise<void> {
    if (option === Option.LocationScenes) {
      if (this.requesting) return;
      this.locationDenied = false;
      if (value) {
        this.requesting = true;
        this.locationScenes = true;
        try {
          this.locationDenied = !await requestLocation(this.getUIContext().getHostContext() as common.UIAbilityContext);
        } catch {
          this.locationDenied = true;
        } finally {
          this.requesting = false;
        }
        if (this.locationDenied) {
          this.read();
          return;
        }
      }
    }
    if (option === Option.NotifyDrop || option === Option.NotifyScene) {
      if (this.requesting) return;
      this.denied = false;
      if (value) {
        this.requesting = true;
        // Reflect the pending switch so a rejected request visibly rolls back.
        if (option === Option.NotifyDrop) this.notifyDrop = true;
        else this.notifyScene = true;
        const allowed = await authorize(this.getUIContext().getHostContext() as common.UIAbilityContext);
        this.requesting = false;
        if (!allowed) {
          this.denied = true;
          this.read();
          return;
        }
      }
    }
    this.save(() => setOption(this.dir, option, value));
    if (option === Option.LocationScenes) this.locationRevision++;
  }

  private async allowBackground(): Promise<void> {
    this.requesting = true;
    try {
      this.backgroundAllowed = await requestLocation(this.getUIContext().getHostContext() as common.UIAbilityContext, true);
    } catch {
      this.backgroundAllowed = false;
    } finally {
      this.backgroundDenied = !this.backgroundAllowed;
      this.requesting = false;
      this.locationRevision++;
    }
  }

  private isOn(option: Option): boolean {
    switch (option) {
      case Option.LocationScenes: return this.locationScenes;
      case Option.OnOpen: return this.onOpen;
      case Option.OnDrop: return this.reconnectDrop;
      case Option.OnNetwork: return this.onNetwork;
      case Option.NotifyDrop: return this.notifyDrop;
      case Option.NotifyScene: return this.notifyScene;
      case Option.Automatic: return enabled(this.dir, option);
    }
  }

  // Read reactive values inside the builder. Positional arguments are snapshots.
  @Builder
  toggle(zh: string, en: string, option: Option) {
    Row({ space: 8 }) {
      Text(this.tr(zh, en)).fontColor($r('app.color.ink')).layoutWeight(1)
      Toggle({ type: ToggleType.Switch, isOn: this.isOn(option) }).selectedColor($r('app.color.accent')).accessibilityText(this.tr(zh, en))
        .enabled(!this.requesting || (option !== Option.NotifyDrop && option !== Option.NotifyScene && option !== Option.LocationScenes))
        .onChange(value => { this.change(option, value); })
    }.width('100%').constraintSize({ minHeight: 48 })
  }

  private speedLabel(): string {
    if (this.mode === SpeedMode.Hidden) return this.tr('隐藏', 'Hidden');
    return this.mode === SpeedMode.Bytes ? 'B/s' : 'bit/s';
  }

  @Builder
  connectionCard() {
    Column() {
      this.toggle('打开 XDial 后自动连接', 'Connect when XDial opens', Option.OnOpen)
      Divider()
      this.toggle('掉线后自动重连', 'Reconnect after a drop', Option.OnDrop)
      Divider()
      this.toggle('换网络后自动连回', 'Reconnect when the network changes', Option.OnNetwork)
      Divider()
      this.toggle('地点场景', 'Location scenarios', Option.LocationScenes)
      Text(this.locationDenied ? this.tr('请在系统设置中允许精确定位。', 'Allow precise location in system settings.') :
        this.tr('VPN 连接且自动选择开启时，附近地点优先于 Wi-Fi 和出口地区。后台切换需另行授权。', 'When connected with Auto on, nearby places take priority over Wi-Fi and exit region. Background use requires separate permission.'))
        .fontSize(13).fontColor($r('app.color.ink_secondary')).width('100%').padding({ bottom: 12 })
      if (this.locationScenes && !this.backgroundAllowed) {
        Button(this.backgroundDenied ? this.tr('请在系统设置中允许后台定位', 'Allow background location in Settings') :
          this.tr('允许后台定位', 'Allow background location')).type(ButtonType.Normal)
          .backgroundColor(Color.Transparent).fontColor($r('app.color.accent')).enabled(!this.requesting)
          .onClick(() => { this.allowBackground(); })
      }
      Divider()
      Row() {
        Text(this.tr('实时速率', 'Live speed')).layoutWeight(1).fontColor($r('app.color.ink'))
        Text(this.speedLabel()).fontColor($r('app.color.ink_secondary'))
        SymbolGlyph($r('sys.symbol.chevron_down')).fontSize(12).fontColor([$r('app.color.ink_secondary')])
      }.width('100%').constraintSize({ minHeight: 48 }).accessibilityGroup(true)
        .bindMenu([SpeedMode.Bytes, SpeedMode.Bits, SpeedMode.Hidden].map((mode: SpeedMode): MenuElement => ({
          value: mode === SpeedMode.Hidden ? this.tr('隐藏', 'Hidden') : mode === SpeedMode.Bytes ? 'B/s' : 'bit/s',
          action: () => this.save(() => { saveMode(this.dir, mode); this.mode = mode; })
        })), { placement: Placement.BottomRight })
      if (!this.wide) {
        Divider()
        Row({ space: 8 }) {
          Text(this.tr('当前状态', 'Current status')).layoutWeight(1).fontColor($r('app.color.ink'))
          Text(this.status).fontColor($r('app.color.ink_secondary'))
        }.width('100%').constraintSize({ minHeight: 48 })
      }
    }.width('100%').padding({ left: 16, right: 16 }).backgroundColor($r('app.color.surface')).borderRadius(this.wide ? 16 : 22)
  }

  @Builder
  notificationCard() {
    Column() {
      this.toggle('意外断线与重连时通知', 'Notify on unexpected disconnect and reconnect', Option.NotifyDrop)
      Divider()
      this.toggle('场景切换时通知', 'Notify on scenario change', Option.NotifyScene)
      if (this.denied) {
        Text(this.tr('请在系统通知设置中允许 XDial 发送通知。', 'Allow XDial in system notification settings.'))
          .fontSize(14).fontColor($r('app.color.ink_secondary')).width('100%').padding({ bottom: 12 })
      }
    }.width('100%').padding({ left: 16, right: 16 }).backgroundColor($r('app.color.surface')).borderRadius(this.wide ? 16 : 22)
  }

  build() {
    Column({ space: 18 }) {
      Column({ space: 8 }) {
        this.connectionHeading()
        this.connectionCard()
        this.footer()
      }.width('100%').alignItems(HorizontalAlign.Start)
      Column({ space: 8 }) {
        this.notificationHeading()
        this.notificationCard()
      }.width('100%').alignItems(HorizontalAlign.Start)
    }.width('100%')
  }
}
