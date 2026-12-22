import { systemShare } from '@kit.ShareKit';
import { common } from '@kit.AbilityKit';
import { SpeedMode } from '../DisplaySettings';
import { ViewState, diagnosticReport } from '../SessionHost';

// Bind each value as a prop so an expanded row follows every session reply.
@Component
struct DiagnosticRow {
  label: string = '';
  @Prop value: string;

  build() {
    Row({ space: 12 }) {
      Text(this.label).fontSize(14).fontColor('#546D75')
      Text(this.value).fontSize(15).fontColor('#18333B').layoutWeight(1).textAlign(TextAlign.End)
    }.width('100%').accessibilityGroup(true)
  }
}

@Component
export struct SettingsCard {
  @Prop session: ViewState;
  @Prop mode: SpeedMode;
  @Prop error: string;
  choose: (mode: SpeedMode) => void = () => {};
  @State expanded: boolean = false;

  @State shareError: string = '';

  private async shareDiagnostics(): Promise<void> {
    this.shareError = '';
    try {
      const data = new systemShare.SharedData({ utd: 'general.plain-text',
        content: diagnosticReport(this.session), title: 'XDial 诊断' });
      const ctx = this.getUIContext().getHostContext() as common.UIAbilityContext;
      await new systemShare.ShareController(data).show(ctx, {});
    } catch {
      this.shareError = '无法打开分享面板';
    }
  }

  @Builder
  option(label: string, value: SpeedMode) {
    Button(label).layoutWeight(1).height(44).fontSize(14)
      .backgroundColor(this.mode === value ? '#00685F' : '#F1F6F6')
      .fontColor(this.mode === value ? Color.White : '#18333B')
      .accessibilityText(label + (this.mode === value ? '，已选中' : ''))
      .onClick(() => this.choose(value))
  }

  build() {
    Column({ space: 12 }) {
      Text('设置').fontSize(18).fontWeight(FontWeight.Medium).fontColor('#18333B')
      Text('首页实时速率').fontSize(14).fontColor('#546D75')
      Row({ space: 6 }) {
        this.option('字节/秒', SpeedMode.Bytes)
        this.option('比特/秒', SpeedMode.Bits)
        this.option('隐藏', SpeedMode.Hidden)
      }.width('100%')
      if (this.error) {
        Text(this.error).fontSize(14).fontColor('#865410')
      }
      Divider().color('#DCE8E8')
      Row() {
        Text('基础诊断').fontSize(18).fontWeight(FontWeight.Medium).fontColor('#18333B')
        Blank()
        Text(this.expanded ? '收起  −' : '展开  +').fontSize(14).fontColor('#00685F')
      }.width('100%').constraintSize({ minHeight: 44 }).accessibilityGroup(true)
      .onClick(() => this.expanded = !this.expanded)
      if (this.expanded) {
        Button('分享诊断').onClick(() => this.shareDiagnostics())
        if (this.shareError) { Text(this.shareError).fontSize(14).fontColor('#865410') }
        DiagnosticRow({ label: '会话状态', value: this.session.title })
        if (this.session.diagnostics) {
          DiagnosticRow({ label: '扩展所见网络', value: this.session.diagnostics.network })
          DiagnosticRow({ label: '连接代次', value: this.session.diagnostics.epoch.toString() })
          if (this.session.connected) {
            DiagnosticRow({ label: '当前场景', value: this.session.scenarios.selected > 0 ?
              '第 ' + this.session.scenarios.selected.toString() + ' 个' : '—' })
            DiagnosticRow({ label: '连接时长', value: this.session.duration || '—' })
            DiagnosticRow({ label: '核心下载计数', value: this.session.diagnostics.downloaded })
            DiagnosticRow({ label: '核心上传计数', value: this.session.diagnostics.uploaded })
            Text('计数从当前核心创建时开始累计，包含切换前的流量。')
              .fontSize(13).fontColor('#546D75')
          }
        } else {
          Text('暂无已核对的 VPN 会话数据').fontSize(14).fontColor('#546D75')
        }
      }
    }.width('100%').padding(18).borderRadius(22).backgroundColor(Color.White)
    .alignItems(HorizontalAlign.Start)
  }
}
