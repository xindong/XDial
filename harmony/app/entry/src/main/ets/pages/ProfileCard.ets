import { picker } from '@kit.CoreFileKit';
import { importProfile } from '../Profile';

@Component
export struct ProfileCard {
  @Link replacing: boolean;
  @Link saved: boolean;
  @Link importing: boolean;
  @Link notice: string;
  private async selectProfile(): Promise<void> {
    if (this.importing) return;
    this.importing = true;
    this.notice = '';
    try {
      const ctx = this.getUIContext().getHostContext()!;
      const files = await new picker.DocumentViewPicker(ctx).select({ maxSelectNumber: 1 });
      if (!files.length) return;
      this.replacing = true;
      await importProfile(ctx.filesDir, files[0]);
      this.saved = true;
      this.notice = '已加密保存，下次连接生效';
    } catch {
      this.notice = '导入失败，请检查文件、配置格式和大小（最多 64 KiB）';
    } finally {
      this.replacing = false;
      this.importing = false;
    }
  }

  build() {
    Column({ space: 10 }) {
      Row({ space: 12 }) {
        Column({ space: 4 }) {
          Text('Profile').fontSize(17).fontWeight(FontWeight.Medium).fontColor('#18333B')
          Text(this.saved ? '已加密保存' : '连接前请先导入配置').fontSize(14).fontColor('#546D75')
        }.alignItems(HorizontalAlign.Start).layoutWeight(1)
        Button(this.importing ? '导入中' : (this.saved ? '替换' : '导入'))
          .height(44).fontSize(16).fontColor('#00685F').backgroundColor('#DCF4EE')
          .enabled(!this.importing).onClick(() => this.selectProfile())
      }.width('100%')
      if (this.notice) { Text(this.notice).fontSize(14).fontColor('#546D75') }
    }.width('100%').padding(18).borderRadius(22).backgroundColor(Color.White)
    .alignItems(HorizontalAlign.Start)
  }
}
