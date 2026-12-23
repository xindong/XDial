import { WifiShortcut } from '../AutoScene';
import { localize } from '../Language';
import { SpeedMode } from '../DisplaySettings';
import { ViewState } from '../SessionHost';
import { Accounts } from './Accounts';
import { dialSize, homeInset, spaciousHome } from '../HomeLayout';
import { Catalog, Choice, Account, Card } from '../Catalog';
import { RotaryDial } from './RotaryDial';

@Component
export struct Home {
  @Consume lang: string;
  private tr(zh: string, en: string): string { return this.lang === 'en' ? en : zh; }
  private local(value: string): string { return localize(value, this.lang); }
  @Prop session: ViewState;
  @Prop saved: Catalog;
  @Prop wide: boolean;
  @Prop mode: SpeedMode;
  @State expanded: boolean = false;
  @Prop @Watch('autoChanged') automatic: boolean = false;
  private autoChanged(): void { this.expanded = false; }
  @Prop autoHint: string = '';
  @Prop wifi: WifiShortcut = new WifiShortcut();
  openWifi: () => void = () => {};
  toggleAuto: (on: boolean) => void = () => {};
  @Prop hint: string;
  @Prop enabledDial: boolean;
  @Prop busy: boolean;
  @Prop message: string;
  dial: () => void = () => {};
  select: (index: number) => void = () => {};
  reconnect: (index: number, ticket: string) => void = () => {};
  settings: () => void = () => {};
  @Prop widthVp: number;
  @Prop heightVp: number;
  @Prop required: Account;
  account: (item: Account) => void = () => {};

  private diameter(): number {
    return dialSize(this.widthVp, this.heightVp);
  }

  private chooseScene(index: number, name: string): void {
    if (this.busy || this.session.switching || index === this.active()) return;
    if (!this.session.connected) {
      this.select(index);
      return;
    }
    const epoch = this.session.diagnostics?.epoch;
    this.getUIContext().showAlertDialog({
      title: this.tr('切换到「' + name + '」？', 'Switch to “' + name + '”?'),
      message: this.tr('准备期间保留当前连接。如果需要重新连接，会另行确认。',
        'Your current connection stays active during preparation. You’ll be asked before reconnecting.'),
      primaryButton: { value: this.tr('取消', 'Cancel'), action: () => {} },
      secondaryButton: { value: this.tr('切换', 'Switch'), action: () => {
        if (this.session.connected && this.session.diagnostics?.epoch === epoch) this.select(index);
      } }
    });
  }

  private active(): number {
    return this.session.scenarios.selected ||
      this.saved.scenarios.findIndex((s: Choice) => s.id === this.saved.selected) + 1;
  }

  private summary(card: Card): string {
    if (!card?.target) return this.tr('还没有设置出口', 'No exit set yet');
    const target = this.local(card.target);
    if (card.count) return card.count.toString() + this.tr(' 条分流规则，其余走', ' rules, otherwise via ') + target;
    return card.target === '直连' ? this.tr('全部流量直连', 'All traffic direct') : this.tr('全部流量走', 'All traffic via ') + card.target;
  }

  // Same 24-unit paths and icon keys as Android HomeCard and drawable/home_*.xml.
  private scenarioIcon(icon: string): Resource {
    switch (icon) {
      case 'office': return $r('app.media.home_office');
      case 'regional': return $r('app.media.home_regional');
      case 'travel': return $r('app.media.home_travel');
      case 'harbor': case 'hongkong': return $r('app.media.home_harbor');
      case 'home': return $r('app.media.home_house');
      default: return $r('app.media.home_wifi');
    }
  }

  @Builder
  speed(download: boolean) {
    Row({ space: 6 }) {
      Text(download ? '↓' : '↑').fontSize(14).fontWeight(FontWeight.Medium).fontColor($r('app.color.ink_secondary'))
      Text(this.mode === SpeedMode.Bits ? (download ? this.session.downBits : this.session.upBits) :
        (download ? this.session.down : this.session.up))
        .fontSize(14).fontColor($r('app.color.ink_secondary')).fontFeature('tnum on')
        .maxLines(1).minFontSize(11).maxFontSize(14)
    }
  }

  @Builder
  connection() {
    Column({ space: 18 }) {
      Column() {
        Button({ type: ButtonType.Circle, stateEffect: false }) {
          RotaryDial({ phase: this.session.dialPhase, diameter: this.diameter() })
        }.width(this.diameter()).height(this.diameter()).padding(0).backgroundColor(Color.Transparent)
        .enabled(this.enabledDial).onClick(this.dial)
        .accessibilityText(this.session.canStop ? this.tr('断开 VPN', 'Disconnect VPN') : this.tr('连接 VPN', 'Connect VPN'))
      }.padding({ top: this.diameter() < 200 ? 10 : 8, bottom: 0 })
      Column({ space: 6 }) {
        Text(this.local(this.session.title)).fontSize(30).fontWeight(FontWeight.Bold).fontColor($r('app.color.ink'))
          .textAlign(TextAlign.Center).maxLines(2).minFontSize(22).maxFontSize(30)
        Text(this.session.connected ? this.session.duration : this.local(this.hint)).fontSize(15)
          .constraintSize({ minHeight: 22 }).fontFeature('tnum on').fontColor($r('app.color.ink_secondary'))
          .textAlign(TextAlign.Center)
      }
      if (this.session.connected && this.mode !== SpeedMode.Hidden) {
        Row({ space: 14 }) {
          this.speed(true)
          this.speed(false)
        }.padding({ left: 14, right: 14, top: 6, bottom: 6 }).borderRadius(16)
        .backgroundColor($r('app.color.surface_muted')).accessibilityGroup(true)
      } else if (this.session.canStart && this.required.id && !this.required.user) {
        Button(this.tr('设置', 'Set up ') + (this.required.name || this.tr('VPN 账号', 'VPN Account'))).height(48).width('100%')
          .fontColor($r('app.color.surface')).backgroundColor($r('app.color.accent'))
          .onClick(() => this.account(this.required))
      }
    }.width('100%')
  }

  @Builder
  scenario(label: string, index: number, selected: boolean) {
    Row({ space: 14 }) {
      Stack() {
        if (!selected) {
          Row().width(44).height(44).borderRadius(13).backgroundColor($r('app.color.accent')).opacity(0.12)
        }
        Image(this.scenarioIcon(this.saved.cards[index - 1]?.icon || '')).width(18).height(18)
          .fillColor(selected ? $r('app.color.surface') : $r('app.color.accent')).accessibilityLevel('no')
      }.width(44).height(44).borderRadius(13).backgroundColor(selected ? $r('app.color.accent') : Color.Transparent)
      Column({ space: 3 }) {
        Text(label).fontSize(17).fontWeight(FontWeight.Bold).fontColor($r('app.color.ink'))
        Text(this.summary(this.saved.cards[index - 1])).fontSize(14).fontColor($r('app.color.ink_secondary'))
      }.alignItems(HorizontalAlign.Start).layoutWeight(1)
      if (index === this.session.switching) {
        LoadingProgress().width(22).height(22)
      } else {
        Image(selected ? $r('app.media.home_checked') : $r('app.media.home_circle'))
          .width(21).height(21).fillColor(selected ? $r('app.color.accent') : $r('app.color.hairline'))
          .accessibilityLevel('no').hitTestBehavior(HitTestMode.None)
      }
    }.width('100%').padding(16).backgroundColor($r('app.color.surface')).borderRadius(22)
    .border({ width: selected ? 1.5 : 0, color: $r('app.color.accent') })
    .accessibilityGroup(true).accessibilityRole(AccessibilityRoleType.RADIO).accessibilityChecked(selected)
    .enabled(!this.busy && this.session.switching === 0 && (this.session.connected || this.session.canStart))
    .onClick(() => this.chooseScene(index, label))
  }

  private currentScenarioName(): string {
    const scene = this.saved.scenarios[this.active() - 1];
    return scene?.name || scene?.id || this.tr('未选择场景', 'No scenario selected');
  }

  private selectionNote(): string {
    if (this.session.switching) return this.tr('正在切换上网方式…', 'Switching routing…');
    return this.autoHint || this.tr('沿用当前场景', 'Keeping the current scenario');
  }

  @Builder
  scenarioDisclosure() {
    Column({ space: 8 }) {
      Text(this.tr('当前选择', 'Current selection'))
        .fontSize(13).fontColor($r('app.color.ink_secondary'))
      Text(this.currentScenarioName())
        .fontSize(17).fontWeight(FontWeight.Bold).fontColor($r('app.color.ink'))
        .maxLines(2).textOverflow({ overflow: TextOverflow.Ellipsis })
      Text(this.selectionNote()).fontSize(14).fontColor($r('app.color.ink_secondary'))
      Row({ space: 8 }) {
        Text(this.expanded ? this.tr('收起场景', 'Hide scenarios') :
          this.tr('展开场景 · 手动调整', 'Show scenarios · Adjust manually'))
          .fontSize(14).fontWeight(FontWeight.Medium).fontColor($r('app.color.accent')).layoutWeight(1)
        SymbolGlyph($r('sys.symbol.chevron_down')).fontSize(16).fontColor([$r('app.color.accent')])
          .rotate({ angle: this.expanded ? 180 : 0 }).accessibilityLevel('no')
      }.width('100%')
    }.alignItems(HorizontalAlign.Start).width('100%').padding(16)
      .accessibilityGroup(true).accessibilityRole(AccessibilityRoleType.BUTTON)
      .accessibilityDescription(this.expanded ? this.tr('已展开', 'Expanded') : this.tr('已收起', 'Collapsed'))
      .onClick(() => {
        this.getUIContext().animateTo({ duration: 250, curve: Curve.EaseInOut }, () => {
          this.expanded = !this.expanded;
        });
      })
  }

  @Builder
  wifiRow() {
    Divider().margin({ left: 16, right: 16 })
    Button({ type: ButtonType.Normal }) {
      Row({ space: 10 }) {
        SymbolGlyph($r('sys.symbol.wifi')).fontSize(18).fontColor([$r('app.color.accent')]).accessibilityLevel('no')
        Text(this.wifi.ssid).fontSize(15).fontColor($r('app.color.accent')).layoutWeight(1)
          .maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis })
        Text(this.wifi.owner ? (this.session.canStart ? this.tr('编辑场景', 'Edit scenario') :
          this.tr('查看场景', 'View scenario')) : this.tr('新建场景', 'New Scenario'))
          .fontSize(14).fontWeight(FontWeight.Medium).fontColor($r('app.color.accent'))
        SymbolGlyph($r('sys.symbol.chevron_right')).fontSize(13).fontColor([$r('app.color.accent')]).accessibilityLevel('no')
      }.width('100%').constraintSize({ minHeight: 48 }).padding({ left: 16, right: 16, top: 8, bottom: 8 })
    }.width('100%').padding(0).backgroundColor(Color.Transparent).enabled(!this.busy && !this.session.switching)
      .onClick(this.openWifi)
  }

  @Builder
  routing() {
    Column({ space: this.wide && this.heightVp < 400 ? 12 : 22 }) {
      Column({ space: 10 }) {
        Row({ space: 8 }) {
          Text(this.tr('上网方式', 'Routing')).fontSize(15).fontWeight(FontWeight.Bold).fontColor($r('app.color.ink_secondary'))
          Blank()
          if (this.saved.scenarios.length) {
            Text(this.tr('自动', 'Auto')).fontSize(15).fontColor($r('app.color.ink'))
            Toggle({ type: ToggleType.Switch, isOn: this.automatic }).selectedColor($r('app.color.accent'))
              .accessibilityText(this.tr('自动选择场景', 'Automatic scenario selection'))
              .enabled(!this.busy && !this.session.switching).onChange(on => this.toggleAuto(on))
          }
        }.width('100%').height(44)
        if (this.automatic && this.saved.scenarios.length > 0) {
          if (this.busy && this.session.canStart) {
            Text(this.tr('正在核对场景…', 'Checking scenario…'))
              .fontSize(17).fontColor($r('app.color.ink_secondary')).width('100%').padding(16)
              .backgroundColor($r('app.color.surface')).borderRadius(22)
          } else {
            Column() {
              this.scenarioDisclosure()
              if (this.wifi.ssid) { this.wifiRow() }
            }.width('100%').backgroundColor($r('app.color.surface')).borderRadius(22).clip(true)
          }
        }
        if (!this.automatic || (this.expanded && !(this.busy && this.session.canStart))) {
          ForEach(this.saved.scenarios, (s: Choice, i: number) => {
            this.scenario(s.name || s.id, i + 1, i + 1 === this.active())
          }, (s: Choice, i: number) => JSON.stringify([s.id, s.name, i, this.active(), this.session.switching, this.saved.cards[i]]))
        }
        if (!this.saved.scenarios.length && !this.busy) {
          Column({ space: 10 }) {
            Text(this.tr('还没有场景', 'No scenarios yet')).fontSize(17).fontWeight(FontWeight.Bold).fontColor($r('app.color.ink'))
            Text(this.tr('场景决定哪些网站走哪条线路。请先在设置中导入配置。', 'Scenarios control how traffic is routed. Import a configuration in Settings.'))
              .fontSize(14).fontColor($r('app.color.ink_secondary'))
            Button(this.tr('配置上网方式', 'Configure routing')).height(44).fontColor($r('app.color.surface'))
              .backgroundColor($r('app.color.accent')).onClick(this.settings)
          }.width('100%').padding(16).borderRadius(22).alignItems(HorizontalAlign.Start)
          .backgroundColor($r('app.color.surface'))
        }
        if (this.session.reconnect && !this.busy) {
          Button(this.tr('断开并重连到「', 'Reconnect to “') +
            this.session.scenarios.labels[this.session.reconnect - 1] + this.tr('」', '”'))
            .width('100%').constraintSize({ minHeight: 48 }).backgroundColor($r('app.color.accent'))
            .fontColor($r('app.color.surface')).onClick(() => {
              this.reconnect(this.session.reconnect, this.session.reconnectTicket);
            })
        }
        if (this.session.notice || this.message) {
          Text(this.local(this.session.notice || this.message)).fontSize(14).fontColor($r('app.color.warning'))
        }
      }.width('100%').alignItems(HorizontalAlign.Start)
      if (this.saved.accounts.length) {
        Accounts({ items: this.saved.accounts, blocked: this.busy || !!this.session.switching, open: this.account })
      }
    }.width('100%')
  }

  build() {
    Scroll() {
      Column({ space: 12 }) {
        Row() {
          Text('XDial').fontSize(22).fontWeight(FontWeight.Bold).fontColor($r('app.color.ink')).layoutWeight(1)
          Button({ type: ButtonType.Circle }) {
            SymbolGlyph($r('sys.symbol.gearshape')).fontSize(20).fontColor([$r('app.color.accent')])
          }.width(44).height(44).backgroundColor($r('app.color.surface')).accessibilityText(this.tr('设置', 'Settings'))
          .enabled(!this.busy).onClick(this.settings)
        }.width('100%')
        Column() {
          if (this.wide) {
            Row({ space: this.widthVp >= 960 ? 44 : 32 }) {
              Column() { this.connection() }.layoutWeight(1)
              Column() { this.routing() }.layoutWeight(1)
                .padding({ top: spaciousHome(this.widthVp, this.heightVp) ? 34 : 26 })
            }.width('100%').alignItems(VerticalAlign.Top)
          } else {
            Column({ space: 22 }) {
              this.connection()
              this.routing()
            }.width('100%')
          }
        }.width('100%').justifyContent(FlexAlign.Center)
        .constraintSize({ minHeight: spaciousHome(this.widthVp, this.heightVp) ? this.heightVp - 108 : 0 })
      }.width('100%').constraintSize({ maxWidth: this.wide ? 1060 :
        (spaciousHome(this.widthVp, this.heightVp) ? 580 : 560) })
      .padding({ top: this.wide && this.heightVp < 400 ? 14 : 24, bottom: 28, left: homeInset(this.widthVp, this.heightVp),
        right: homeInset(this.widthVp, this.heightVp) })
    }.width('100%').height('100%').align(Alignment.Top)
  }
}
