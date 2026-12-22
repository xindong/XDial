import { picker } from '@kit.CoreFileKit';
import { util } from '@kit.ArkTS';
import bridge from 'libxdialbridge.so';
import { loadSessionProfile, readBounded, storeProfile } from '../Profile';

class Account {
  id: string = '';
  name: string = '';
  user: string = '';
}

class Rule {
  id: string = '';
  name: string = '';
  cache_key: string = '';
  state: string = '';
}

@Component
export struct Enterprise {
  @Prop idle: boolean;
  @Link busy: boolean;
  @Link notice: string;
  @State accounts: Account[] = [];
  @State rules: Rule[] = [];
  @State editing: string = '';
  @State user: string = '';
  @State password: string = '';
  private version: Uint8Array = new Uint8Array(0);
  profileDir: string = '';

  aboutToAppear(): void { this.refresh(); }
  aboutToDisappear(): void { this.cancel(); }

  private cancel(): void {
    this.password = '';
    this.user = '';
    this.editing = '';
  }

  private async refresh(): Promise<void> {
    let failure = '读取加密配置失败';
    try {
      const stored = await loadSessionProfile(this.profileDir);
      failure = '读取企业账号失败';
      this.version = stored.version;
      this.accounts = JSON.parse(bridge.document(stored.profile, 'accounts', '', 0)) as Account[];
      failure = '读取离线规则失败';
      this.rules = JSON.parse(bridge.document(stored.profile, 'offline_rules', this.profileDir, 0)) as Rule[];
    } catch {
      this.notice = failure;
    }
  }

  private async save(id: string, clear: boolean): Promise<void> {
    if (this.busy || !this.idle || this.editing !== id) return;
    this.busy = true;
    try {
      const input = JSON.stringify({ id: id, username: clear ? '' : this.user.trim(), password: clear ? '' : this.password });
      const stored = await loadSessionProfile(this.profileDir);
      if (!this.idle || !stored.version.every((v, i) => v === this.version[i])) throw new Error('Profile changed');
      await storeProfile(this.profileDir, bridge.document(stored.profile, 'account', input, stored.selection));
      this.cancel();
      this.notice = clear ? '已清除该线路的本机账号' : '账号已加密保存，连接时验证';
      await this.refresh();
    } catch {
      this.notice = '账号保存失败，请检查配置后重试';
    } finally {
      this.busy = false;
    }
  }

  private async importRule(rule: Rule): Promise<void> {
    if (this.busy || !this.idle) return;
    this.busy = true;
    try {
      const files = await new picker.DocumentViewPicker(this.getUIContext().getHostContext()!).select({ maxSelectNumber: 1 });
      if (!files.length) return;
      const bytes = await readBounded(files[0], 1024 * 1024);
      const data = new util.Base64Helper().encodeToStringSync(bytes);
      const input = JSON.stringify({ base: this.profileDir, id: rule.id, key: rule.cache_key, data: data });
      const stored = await loadSessionProfile(this.profileDir);
      if (!this.idle) return;
      bridge.document(stored.profile, 'offline_import', input, 0);
      this.notice = '已校验并保存离线规则';
      await this.refresh();
    } catch {
      this.notice = '规则导入失败，请检查来源、格式和大小（最多 1 MiB）';
    } finally {
      this.busy = false;
    }
  }

  build() {
    Column({ space: 12 }) {
      if (this.accounts.length) {
        Text('企业 VPN 账号').fontSize(18).fontWeight(FontWeight.Medium)
        ForEach(this.accounts, (item: Account) => {
          Button((item.name || item.id) + ' · ' + (item.user || '设置账号')).width('100%')
            .backgroundColor('#DCF4EE').fontColor('#00685F').enabled(!this.busy && this.idle)
            .onClick(() => { this.cancel(); this.editing = item.id; this.user = item.user; })
          if (this.editing === item.id) {
            TextInput({ text: this.user, placeholder: '用户名' }).type(InputType.USER_NAME)
              .onChange((value: string) => this.user = value)
            TextInput({ text: this.password, placeholder: '密码' }).type(InputType.Password)
              .onChange((value: string) => this.password = value)
            Row({ space: 8 }) {
              Button('取消').onClick(() => this.cancel())
              Button('保存').enabled(this.idle && !!this.user.trim() && !!this.password)
                .onClick(() => this.save(item.id, false))
              if (item.user) {
                Button('退出账号').enabled(this.idle).onClick(() => this.getUIContext().showAlertDialog({
                  title: '退出账号？', message: '将清除这条线路的本机账号和密码。',
                  primaryButton: { value: '取消', action: () => {} },
                  secondaryButton: { value: '清除', action: () => this.save(item.id, true) }
                }))
              }
            }.enabled(!this.busy)
          }
        }, (item: Account) => JSON.stringify(item))
      }
      if (this.rules.length) {
        Text('离线规则').fontSize(18).fontWeight(FontWeight.Medium)
        ForEach(this.rules, (rule: Rule) => {
          Button((rule.name || rule.id) + ' · ' + (rule.state === 'valid' ? '已缓存' :
            rule.state === 'stale' ? '缓存已过期' : '待导入') + ' · 导入')
            .backgroundColor('#DCF4EE').fontColor('#00685F').width('100%')
            .enabled(this.idle && !this.busy).onClick(() => this.importRule(rule))
        }, (rule: Rule) => rule.cache_key + rule.state)
      }
      if (!this.idle) { Text('请先断开连接再编辑').fontSize(14) }
    }.width('100%').padding(18).borderRadius(22).backgroundColor(Color.White)
    .alignItems(HorizontalAlign.Start).visibility(this.accounts.length || this.rules.length ? Visibility.Visible : Visibility.None)
  }
}
