import { DropDiagnostics } from '../DropDiagnostics';
import { bundleManager, common } from '@kit.AbilityKit';
import { deviceInfo } from '@kit.BasicServicesKit';
import { systemShare } from '@kit.ShareKit';
import { Catalog } from '../Catalog';
import { enabled, Option } from '../ConnectionSettings';
import { EgressReading, EgressResult, SessionEvent, SessionHistory } from '../Diagnostics';
import { localize } from '../Language';
import { diagnosticReport, ViewState } from '../SessionHost';

@Component
export struct DiagnosticSheet {
  @Consume lang: string;
  @Prop session: ViewState;
  @Prop saved: Catalog;
  @Prop egress: EgressResult;
  probe: () => void = () => {};
  history: SessionHistory = new SessionHistory();
  back: () => void = () => {};
  @State error: string = '';
  @State details: string = '';
  @State drops: string = '';
  private readonly refreshDrops = (): void => { this.drops = DropDiagnostics.report(this.lang); };

  aboutToDisappear(): void {
    DropDiagnostics.unsubscribe(this.refreshDrops);
  }

  private tr(zh: string, en: string): string { return this.lang === 'en' ? en : zh; }

  aboutToAppear(): void {
    DropDiagnostics.subscribe(this.refreshDrops);
    this.refreshDrops();
    const dir = this.getUIContext().getHostContext()!.filesDir;
    const app = bundleManager.getBundleInfoForSelfSync(bundleManager.BundleFlag.GET_BUNDLE_INFO_DEFAULT);
    const status = (key: Option): string => enabled(dir, key) ? this.tr('已开启', 'On') : this.tr('已关闭', 'Off');
    const counts = [this.saved.lineCount, this.saved.ruleCount, this.saved.scenarios.length].join(' / ');
    this.details = [
      this.tr('版本：', 'Version: ') + app.versionName + ' (' + app.versionCode + ')',
      this.tr('对象计数（线路／规则／场景）：', 'Object counts (lines / rules / scenes): ') + counts,
      '',
      this.tr('打开 XDial 后自动连接：', 'Connect when XDial opens: ') + status(Option.OnOpen),
      this.tr('掉线后自动重连：', 'Reconnect after a drop: ') + status(Option.OnDrop),
      this.tr('换网络后自动连回：', 'Reconnect after network changes: ') + status(Option.OnNetwork),
      '',
      this.tr('环境：', 'Environment: ') + (deviceInfo.osFullName || 'HarmonyOS') + ' · ' + deviceInfo.deviceType
    ].join('\n');
  }

  private egressSummary(view: ViewState, result: EgressResult): string {
    if (!view.connected) return this.tr('连接后可检测', 'Available when connected');
    if (result.pending) return this.tr('正在检测当前场景的线路…', 'Checking lines in the active scenario…');
    if (result.failed) return this.tr('检测失败，请重试', 'Check failed. Try again.');
    if (!result.at) return this.tr('未运行', 'Not run');
    if (!result.readings.length) return this.tr('当前没有可检测的线路', 'No lines available to probe');
    const rows = result.readings.map((reading: EgressReading) => {
      const name = reading.kind === 'direct' ? this.tr('直连', 'Direct') :
        reading.kind === 'vpn' ? 'AnyConnect' : 'Shadowsocks';
      return name + this.tr('：', ': ') + (reading.address || this.tr('未取得出口地址', 'No egress address')) +
        ' · ' + reading.elapsed_ms + ' ms';
    });
    if (result.omitted) rows.push(this.tr('另有 ' + result.omitted + ' 条线路未检测',
      result.omitted + ' more lines were not probed'));
    return new Date(result.at).toLocaleTimeString(this.lang === 'en' ? 'en-US' : 'zh-CN') + '\n' + rows.join('\n');
  }

  private report(view: ViewState, result: EgressResult): string {
    const events = this.history.recent().map((event: SessionEvent) =>
      new Date(event.time).toLocaleString(this.lang === 'en' ? 'en-US' : 'zh-CN') + '  ' + localize(event.title, this.lang));
    return [diagnosticReport(view, this.lang) + '\n' + this.tr('出口探针：', 'Egress probe: ') +
      this.egressSummary(view, result), this.drops, this.details,
      this.tr('最近连接时间线：', 'Recent connection timeline:') + '\n' +
        (events.length ? events.join('\n') : this.tr('暂无连接记录', 'No connection events recorded'))].join('\n\n');
  }

  private async shareDiagnostics(): Promise<void> {
    this.error = '';
    try {
      const ctx = this.getUIContext().getHostContext() as common.UIAbilityContext;
      const data = new systemShare.SharedData({ utd: 'general.plain-text',
        content: diagnosticReport(this.session, this.lang), title: this.tr('XDial 诊断', 'XDial Diagnostics') });
      await new systemShare.ShareController(data).show(ctx, {});
    } catch {
      this.error = this.tr('无法打开分享面板', 'Unable to open the share sheet');
    }
  }

  @Builder
  diagnosticsHeader() {
    Row() {
      Button({ type: ButtonType.Normal }) {
        Row({ space: 4 }) {
          SymbolGlyph($r('sys.symbol.chevron_left')).fontSize(16)
            .fontColor([$r('app.color.accent')]).accessibilityLevel('no')
          Text(this.tr('设置', 'Settings')).fontSize(15).fontColor($r('app.color.accent'))
        }
      }.width(84).height(44).padding(0).backgroundColor(Color.Transparent)
        .accessibilityText(this.tr('返回设置', 'Back to Settings'))
        .onClick(() => { this.back(); })
      Text(this.tr('诊断信息', 'Diagnostics')).fontSize(18).fontWeight(FontWeight.Bold)
        .fontColor($r('app.color.ink')).layoutWeight(1).textAlign(TextAlign.Center)
      Row() {
        Button({ type: ButtonType.Circle }) {
          Shape() {
            Path().commands('M8 8H5v13h14V8h-3 M12 15V3 M7.5 7.5 12 3l4.5 4.5')
              .fill(Color.Transparent).stroke($r('app.color.accent')).strokeWidth('1.6px')
              .strokeLineCap(LineCapStyle.Round).strokeLineJoin(LineJoinStyle.Round)
          }.width(23).height(23).viewPort({ width: '24px', height: '24px' }).accessibilityLevel('no')
        }.width(44).height(44).backgroundColor(Color.Transparent)
          .accessibilityText(this.tr('分享诊断', 'Share diagnostics')).onClick(() => { this.shareDiagnostics(); })
      }.width(84).justifyContent(FlexAlign.End)
    }.width('100%').padding({ left: 12, right: 12, top: 8, bottom: 2 })
  }


  build() {
    Column() {
      this.diagnosticsHeader()
      Scroll() {
        Column({ space: 12 }) {
          Button(this.egress.pending ? this.tr('正在检测…', 'Checking…') : this.tr('检测出口', 'Check Egress'))
            .type(ButtonType.Capsule).height(40).fontWeight(FontWeight.Medium)
            .fontColor($r('app.color.accent')).backgroundColor($r('app.color.surface'))
            .enabled(this.session.connected && !this.session.switching && !this.egress.pending)
            .onClick(this.probe)
          if (this.error) {
            Text(this.error).fontSize(14).fontColor($r('app.color.danger')).width('100%')
          }
          Text(this.report(this.session, this.egress)).fontSize(16).fontColor($r('app.color.ink'))
            .fontFamily('monospace').copyOption(CopyOptions.LocalDevice).width('100%')
          Text(this.tr('分享仅包含会话状态和运行统计，不含出口地址、配置、设备信息和时间线。',
            'Only session status and statistics are shared. Egress addresses, configuration, device details and history stay local.'))
            .fontSize(14).fontColor($r('app.color.ink_secondary')).width('100%')
        }.width('100%').constraintSize({ maxWidth: 620 }).alignItems(HorizontalAlign.Start)
          .padding({ left: 16, right: 16, top: 16, bottom: 28 })
      }.width('100%').layoutWeight(1).align(Alignment.Top)
    }.width('100%').height('100%')
  }
}
