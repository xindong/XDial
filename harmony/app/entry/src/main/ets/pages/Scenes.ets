import { common } from '@kit.AbilityKit';
import { appendSsid, readSsid, suggestedName, WifiShortcut } from '../AutoScene';
import { ScenePlace, locate, requestLocation } from '../LocationScenes';
import { url, util } from '@kit.ArkTS';
import { ResourceEditor } from './ResourceEditor';
import { ResourceDraft, StoredProfile } from './ResourceDraft';
import bridge from 'libxdialbridge.so';
import { OfflineRules } from './OfflineRules';
import { Catalog, Choice } from '../Catalog';
import { loadSessionProfile, storeProfile } from '../Profile';

class ResourceRowArgs {
  title: string = '';
  subtitle: string = '';
  icon: Resource | string = $r('sys.symbol.circle');
  tint: Resource = $r('app.color.accent');
  enabled: boolean = true;
  disclosure?: boolean;
}
interface RuleSummary extends Line { domains: number; cidrs: number; host: string }
interface Line extends Choice { enabled: boolean; type?: string }
interface Binding { rule_id: string; line_id: string; partial: number }
interface Scene extends Choice { line_id: string; bindings: Binding[]; source_order: boolean }
interface Editor { lines: Line[]; rules: Line[]; scenario?: Scene }
interface Conditions { ssids: string[]; countries: string[] }
interface Templates { overseas: boolean; domestic: boolean; domesticSS: boolean; blank: boolean }
interface TemplateRequest { kind: string; name: string }
interface WifiLink { id: string; name: string; ssid: string; line: string }
interface ConditionUpdate { id: string; ssids: string; countries: string; place?: ScenePlace }
interface Command { action: string; id: string; name?: string; line_id?: string; rule_id?: string }

@Component
export struct Scenes {
  @Consume lang: string;
  @Prop saved: Catalog;
  @Prop wifi: WifiShortcut = new WifiShortcut();
  wifiCurrent: () => boolean = () => false;
  @Prop idle: boolean;
  @Prop connected: boolean = false;
  @Link busy: boolean;
  @Link notice: string;
  reload: () => Promise<void> = async () => {};
  @Link @Watch('resetScroll') editing: boolean;
  @Prop selected: number;
  @State draft: ResourceDraft = new ResourceDraft();
  @State tab: string = 'lines';
  @State resources: RuleSummary[] = [];
  private scroller: Scroller = new Scroller();
  back: () => void = () => {};
  choose: (index: number) => Promise<void> = async () => {};
  @State templates: Templates = { overseas: false, domestic: false, domesticSS: false, blank: false };
  @State name: string = '';
  @State line: string = '';
  @State lines: Line[] = [];
  @State rules: Line[] = [];
  @State bindings: Binding[] = [];
  @State sceneID: string = '';
  @State ssids: string = '';
  @State countries: string = '';
  @State place: ScenePlace | undefined = undefined;
  private original?: Scene;
  private dir: string = '';

  private tr(zh: string, en: string): string { return this.lang === 'en' ? en : zh; }

  aboutToAppear(): void {
    this.dir = this.getUIContext().getHostContext()!.filesDir;
    if (this.wifi.ssid) this.tab = 'scenarios';
    this.open(this.wifi.owner, !this.wifi.owner);
  }

  private resetScroll(): void {
    if (!this.editing) this.draft = new ResourceDraft();
    this.scroller.scrollEdge(Edge.Top);
  }

  private current(): string {
    return this.saved.scenarios[this.selected - 1]?.id || this.saved.selected;
  }

  private protectedRule(id: string): boolean {
    return id === 'xdial-connectivity-direct' || id === 'xdial-connectivity-anyconnect';
  }

  private linking(): boolean {
    return !!this.wifi.ssid && !this.wifi.owner;
  }

  private canLink(): boolean {
    return this.linking() && (this.idle || (this.connected && this.selected > 0));
  }

  private readEditor(raw: string, id: string, selection: number): Editor {
    const view = JSON.parse(bridge.document(raw, 'editor', id, selection)) as Editor;
    const profile = JSON.parse(raw) as StoredProfile;
    for (const line of view.lines) line.type = profile.lines.find(item => item.id === line.id)?.type ?? 'direct';
    this.lines = view.lines;
    this.resources = view.rules.map((rule: Line): RuleSummary => {
      const source = profile.rule_sets?.find(item => item.id === rule.id);
      return { id: rule.id, name: rule.name || rule.id, enabled: rule.enabled, type: source?.type,
        domains: source?.domains?.length ?? 0, cidrs: source?.cidrs?.length ?? 0, host: this.resourceHost(source?.url) };
    });
    return view;
  }

  private async open(id: string, list: boolean = false): Promise<void> {
    if (this.busy || (!list && !id && !this.idle && !this.canLink())) return;
    this.busy = true;
    this.notice = '';
    try {
      const stored = await loadSessionProfile(this.dir);
      if (!stored.version.every((v, i) => v === this.saved.version[i])) throw new Error('Stale');
      const view = this.readEditor(stored.profile, id, stored.selection);
      if (list) {
        if (!this.wifi.ssid) this.loadTemplates(stored.profile);
        return;
      }
      const bound = view.scenario?.bindings ?? [];
      const rows: Line[] = [];
      for (const binding of bound) {
        const item = view.rules.find(rule => rule.id === binding.rule_id);
        if (item) rows.push(item);
      }
      if (!view.scenario?.source_order) {
        for (const rule of view.rules) {
          if (!this.protectedRule(rule.id) && !bound.some(b => b.rule_id === rule.id)) rows.push(rule);
        }
      }
      this.rules = rows;
      this.ssids = '';
      this.countries = '';
      this.place = undefined;
      if (id) {
        const cond = JSON.parse(bridge.document(stored.profile, 'conditions', id, 0)) as Conditions;
        this.ssids = cond.ssids.join('\n');
        this.countries = cond.countries.join(', ');
        this.place = this.saved.places.find(p => p.scenarioID === id);
      }
      this.original = view.scenario;
      this.sceneID = id;
      this.name = view.scenario?.name ?? '';
      this.line = view.scenario?.line_id ?? this.lines.find(l => l.enabled && l.id === 'direct')?.id ??
        this.lines.find(l => l.enabled)?.id ?? '';
      if (this.linking()) {
        if (!this.wifiCurrent()) {
          this.notice = this.wifiChanged();
          return;
        }
        if (!id) {
          const direct = this.lines.find(line => line.enabled && line.type === 'direct');
          if (!direct) {
            this.notice = this.tr('请先添加可用的直连线路。', 'Add a usable Direct line first.');
            return;
          }
          this.line = direct.id;
          this.name = suggestedName(this.tr('在家', 'At Home'), this.saved.scenarios.map(scene => scene.name));
        }
      }
      this.bindings = view.scenario?.bindings.slice() ?? [];
      this.editing = true;
    } catch {
      this.notice = this.tr('无法读取场景', 'Could not load scenario');
    } finally {
      this.busy = false;
    }
  }

  private loadTemplates(profile: string): void {
    this.templates = JSON.parse(bridge.document(profile, 'scenario_template', '', 0)) as Templates;
  }

  private templateItem(kind: string, label: string, enabled: boolean): MenuElement {
    return { value: label, enabled: enabled, action: () => this.createTemplate(kind, label) };
  }

  private templateMenu(): MenuElement[] {
    return [
      this.templateItem('overseas', this.tr('海外', 'Overseas'), this.templates.overseas),
      this.templateItem('domestic', this.tr('国内', 'Domestic'), this.templates.domestic),
      this.templateItem('domesticSS', this.tr('国内 + SS', 'Domestic + SS'), this.templates.domesticSS),
      this.templateItem('blank', this.tr('空白场景', 'Blank Scenario'), this.templates.blank)
    ];
  }

  private async createTemplate(kind: string, label: string): Promise<void> {
    if (!this.idle || this.busy || this.editing || this.wifi.ssid || this.tab !== 'scenarios') return;
    this.busy = true;
    this.notice = '';
    try {
      const stored = await loadSessionProfile(this.dir);
      const current = (): boolean => this.idle && stored.version.every((v, i) => v === this.saved.version[i]);
      if (!current()) throw new Error('Stale');
      const request: TemplateRequest = { kind: kind, name: suggestedName(label, this.saved.scenarios.map(scene => scene.name)) };
      const next = bridge.document(stored.profile, 'scenario_template', JSON.stringify(request), stored.selection);
      await storeProfile(this.dir, next, current);
      await this.reload();
      this.readEditor(next, '', 0);
      if (!this.notice) this.notice = this.tr('已创建', 'Created') + ' · ' + request.name;
    } catch {
      this.notice = this.tr('无法创建场景，请检查线路和规则。', 'Could not create the scenario. Check lines and rules.');
    } finally {
      this.busy = false;
    }
  }

  private async editResource(id: string): Promise<void> {
    if (!this.idle || this.busy || (this.tab === 'rules' && this.protectedRule(id))) return;
    const lines = this.tab === 'lines';
    const draft = new ResourceDraft();
    this.notice = '';
    if (!id) {
      draft.id = util.generateRandomUUID();
      draft.creating = true;
      draft.type = lines ? 'vpn' : 'manual';
      draft.enabled = !lines;
      draft.method = 'aes-256-gcm';
    } else {
      this.busy = true;
      try {
        const stored = await loadSessionProfile(this.dir);
        if (!stored.version.every((v, i) => v === this.saved.version[i])) throw new Error('Stale');
        const profile = JSON.parse(stored.profile) as StoredProfile;
        if (!draft.load(profile, lines, id)) return;
      } catch {
        this.notice = this.tr('无法读取配置', 'Cannot load configuration');
        return;
      } finally {
        this.busy = false;
      }
    }
    this.draft = draft;
    this.editing = true;
  }

  private async saveResource(remove: boolean): Promise<void> {
    if (this.busy || !this.editing || !this.idle || !this.draft.id) return;
    this.busy = true;
    this.notice = '';
    try {
      const stored = await loadSessionProfile(this.dir);
      const current = (): boolean => this.idle && stored.version.every((v, i) => v === this.saved.version[i]);
      if (!current()) throw new Error('Stale');
      const action = (this.tab === 'lines' ? 'line_' : 'rule_') + (remove ? 'delete' : 'edit');
      const next = bridge.document(stored.profile, action, JSON.stringify(this.draft), stored.selection);
      await storeProfile(this.dir, next, current);
      this.editing = false;
      await this.reload();
      this.readEditor(next, '', 0);
      this.loadTemplates(next);
      if (!this.notice) this.notice = remove ? this.tr('已删除', 'Deleted') : this.tr('已保存', 'Saved');
    } catch {
      this.notice = remove ? this.tr('无法删除，请先解除引用。', 'Remove references before deleting.') :
        this.tr('请检查名称和配置。更换服务器或账号后需重新输入密码。', 'Check the settings. Enter the password again after changing the server or account.');
    } finally {
      this.busy = false;
    }
  }

  private confirmDeleteResource(): void {
    this.getUIContext().showAlertDialog({
      title: this.tab === 'lines' ? this.tr('删除线路？', 'Delete Line?') : this.tr('删除规则？', 'Delete Rule?'),
      message: this.draft.name,
      primaryButton: { value: this.tr('取消', 'Cancel'), action: () => {} },
      secondaryButton: { value: this.tr('删除', 'Delete'), action: () => this.saveResource(true) }
    });
  }

  private commands(remove: boolean): Command[] {
    if (remove) return [{ action: 'delete', id: this.sceneID }];
    const edits: Command[] = [];
    if (this.name.trim() !== this.original?.name) edits.push({ action: 'rename', id: this.sceneID, name: this.name.trim() });
    if (this.line !== this.original?.line_id) edits.push({ action: 'default', id: this.sceneID, line_id: this.line });
    for (const row of this.bindings) {
      const old = this.original?.bindings.find(item => item.rule_id === row.rule_id);
      if (row.line_id !== (old?.line_id ?? '')) {
        edits.push({ action: row.line_id ? 'bind' : 'unbind', id: this.sceneID, rule_id: row.rule_id, line_id: row.line_id });
      }
    }
    return edits;
  }

  private wifiChanged(): string {
    return this.tr('当前 Wi-Fi 已变化或不可读，请返回首页重试。', 'Wi-Fi changed or is unavailable. Return home and try again.');
  }

  // This is the only edit available during a live session. No mutable route,
  // account, place or rule fields are read from the general editor.
  private async saveWifi(): Promise<void> {
    if (this.busy || !this.editing || !this.canLink()) return;
    const name = this.name.trim();
    if (!this.sceneID && (!name || this.saved.scenarios.some(scene => scene.name.trim() === name))) {
      this.notice = this.tr('请输入未使用的场景名称。', 'Enter an unused scenario name.');
      return;
    }
    const connected = this.connected;
    const selected = this.selected;
    this.busy = true;
    this.notice = '';
    try {
      const stored = await loadSessionProfile(this.dir);
      const current = (): boolean => this.canLink() && this.connected === connected && this.selected === selected &&
        this.wifiCurrent() && stored.version.every((v, i) => v === this.saved.version[i]);
      if (!current()) throw new Error('Stale');
      const link: WifiLink = { id: this.sceneID, name: name, ssid: this.wifi.ssid, line: this.line };
      const raw = bridge.document(stored.profile, 'link_wifi', JSON.stringify(link), connected ? selected : stored.selection);
      await storeProfile(this.dir, raw, current);
      this.editing = false;
      await this.reload();
    } catch {
      this.notice = !this.wifiCurrent() ? this.wifiChanged() :
        this.tr('未能关联，请检查连接状态和场景配置后重试。', 'Could not link this Wi-Fi. Check the connection and scenario.');
    } finally {
      this.busy = false;
    }
  }

  private async commit(remove: boolean): Promise<void> {
    if (this.busy || !this.idle || !this.editing || !this.sceneID || this.linking() || (remove && this.sceneID === this.current())) return;
    const commands = this.commands(remove);
    this.busy = true;
    this.notice = '';
    try {
      const stored = await loadSessionProfile(this.dir);
      const current = (): boolean => this.idle && stored.version.every((v, i) => v === this.saved.version[i]);
      if (!current()) throw new Error('Stale');
      let raw = stored.profile;
      // Apply the saved index exactly once. Deleting an earlier row shifts the indices.
      let selected = stored.selection;
      for (const cmd of commands) {
        raw = bridge.document(raw, 'edit', JSON.stringify(cmd), selected);
        selected = 0;
      }
      if (!remove) {
        const update: ConditionUpdate = { id: this.sceneID, ssids: this.ssids, countries: this.countries, place: this.place };
        raw = bridge.document(raw, 'set_conditions', JSON.stringify(update), selected);
      }
      await storeProfile(this.dir, raw, current);
      this.editing = false;
      await this.reload();
      if (!this.wifi.ssid && !this.notice) this.notice = remove ? this.tr('已删除', 'Deleted') : this.tr('已保存', 'Saved');
    } catch {
      this.notice = remove ? this.tr('无法删除，请检查自动选择条件。', 'Check automatic conditions before deleting.') :
        this.tr('请检查名称、出口及自动条件是否有效或重复。', 'Check the name, routes and conflicting automatic conditions.');
    } finally {
      this.busy = false;
    }
  }

  private remove(): void {
    this.getUIContext().showAlertDialog({
      title: this.tr('删除场景？', 'Delete scenario?'), message: this.name,
      primaryButton: { value: this.tr('取消', 'Cancel'), action: () => {} },
      secondaryButton: { value: this.tr('删除', 'Delete'), action: () => this.commit(true) }
    });
  }

  private route(rule: string): string {
    return rule ? this.bindings.find(item => item.rule_id === rule)?.line_id ?? '' : this.line;
  }

  private pick(rule: string, line: string): void {
    if (this.busy || !this.idle || this.protectedRule(rule)) return;
    if (!rule) { this.line = line; return; }
    const next = this.bindings.filter(item => item.rule_id !== rule);
    next.push({ rule_id: rule, line_id: line, partial: 0 });
    this.bindings = next;
  }

  private options(rule: string): MenuElement[] {
    const rows: MenuElement[] = [];
    if (rule) rows.push({ value: this.tr('跟随默认', 'Use Default'), action: () => this.pick(rule, '') });
    for (const line of this.lines) {
      if (line.enabled) rows.push({ value: line.name || line.id, action: () => this.pick(rule, line.id) });
    }
    return rows;
  }

  private summary(index: number): string {
    const card = this.saved.cards[index];
    if (!card?.target) return this.tr('还没有设置出口', 'No exit set yet');
    const target = card.target === '直连' ? this.tr('直连', 'Direct') : card.target;
    return card.bindingCount ? card.bindingCount.toString() + this.tr(' 条分流规则，其余走', ' rules, otherwise via ') + target :
      this.tr('全部流量走', 'All traffic via ') + target;
  }

  private async useScene(): Promise<void> {
    if (!this.idle || this.busy || !this.sceneID || this.current() === this.sceneID) return;
    const index = this.saved.scenarios.findIndex(s => s.id === this.sceneID);
    if (index >= 0) await this.choose(index + 1);
  }

  @Builder
  outlet(label: string, rule: string, active: boolean) {
    Button({ type: ButtonType.Normal }) {
      Row({ space: 8 }) {
        if (this.protectedRule(rule)) {
          SymbolGlyph($r('sys.symbol.lock_shield_fill')).fontSize(16).fontColor([$r('app.color.accent')])
        }
        Text(label).layoutWeight(1).fontSize(16).fontColor($r('app.color.ink'))
        Text(this.lines.find(item => item.id === this.route(rule))?.name || this.route(rule) || this.tr('跟随默认', 'Use Default'))
          .fontSize(15).fontColor($r('app.color.ink_secondary')).constraintSize({ maxWidth: '45%' }).textAlign(TextAlign.End)
        SymbolGlyph($r('sys.symbol.chevron_down')).fontSize(12).fontColor([$r('app.color.ink_secondary')])
      }.width('100%').constraintSize({ minHeight: 48 }).padding({ left: 16, right: 16, top: 8, bottom: 8 })
    }.width('100%').padding(0).backgroundColor(Color.Transparent)
      .enabled(this.idle && !this.busy && active && !this.protectedRule(rule)).bindMenu(this.options(rule), { placement: Placement.BottomRight })
  }

  private tabTitle(): string {
    if (this.tab === 'lines') return this.tr('线路', 'Lines');
    if (this.tab === 'rules') return this.tr('规则', 'Rules');
    return this.tr('场景', 'Scenes');
  }

  private editorTitle(create: boolean): string {
    if (this.tab === 'lines') return create ? this.tr('新建线路', 'New Line') : this.tr('编辑线路', 'Edit Line');
    if (this.tab === 'rules') return create ? this.tr('新建规则', 'New Rule') : this.tr('编辑规则', 'Edit Rule');
    return create ? this.tr('新建场景', 'New Scenario') : this.tr('编辑场景', 'Edit Scenario');
  }

  @Builder
  header() {
    Row() {
      Button({ type: ButtonType.Normal }) {
        Row({ space: 4 }) {
          SymbolGlyph($r('sys.symbol.chevron_left')).fontSize(16).fontColor([$r('app.color.accent')])
          Text(this.wifi.ssid ? (this.editing && !this.wifi.owner ? this.tr('返回', 'Back') : this.tr('取消', 'Cancel')) :
            this.editing ? this.tabTitle() : this.tr('设置', 'Settings')).fontSize(15).fontColor($r('app.color.accent'))
        }
      }.width(84).height(44).padding(0).backgroundColor(Color.Transparent).enabled(!this.busy).onClick(this.back)
      Text(this.editing ? (this.linking() && this.sceneID ? this.tr('关联已有场景', 'Link existing scenario') :
        this.editorTitle(this.tab === 'scenarios' ? !this.sceneID : this.draft.creating)) :
        this.wifi.ssid ? this.tr('选择场景', 'Choose Scenario') : this.tr('线路与规则', 'Lines & Rules')).fontSize(18).fontWeight(FontWeight.Bold).fontColor($r('app.color.ink'))
        .textAlign(TextAlign.Center).layoutWeight(1).maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis })
      Row() {
        if (this.editing) {
          Button(this.linking() ? (this.sceneID ? this.tr('关联', 'Link') : this.tr('创建', 'Create')) :
            this.tr('保存', 'Save')).type(ButtonType.Capsule).height(36)
            .backgroundColor($r('app.color.surface')).fontColor($r('app.color.accent'))
            .enabled(!this.busy && (this.linking() ? this.canLink() && (!!this.sceneID || !!this.name.trim()) :
              this.idle && (this.tab === 'scenarios' ? !!this.name.trim() && !!this.line : !!this.draft.name.trim())))
            .onClick(() => {
              if (this.linking()) this.saveWifi();
              else if (this.tab === 'scenarios') this.commit(false);
              else this.saveResource(false);
            })
        } else if (!this.wifi.ssid) {
          if (this.tab === 'scenarios') {
            Button({ type: ButtonType.Circle }) {
              SymbolGlyph($r('sys.symbol.plus')).fontSize(24).fontColor([$r('app.color.accent')]).accessibilityLevel('no')
            }.width(44).height(44).backgroundColor(Color.Transparent).accessibilityText(this.editorTitle(true))
              .enabled(this.idle && !this.busy).bindMenu(this.templateMenu(), { placement: Placement.BottomRight })
          } else {
            Button({ type: ButtonType.Circle }) {
              SymbolGlyph($r('sys.symbol.plus')).fontSize(24).fontColor([$r('app.color.accent')]).accessibilityLevel('no')
            }.width(44).height(44).backgroundColor(Color.Transparent).accessibilityText(this.editorTitle(true))
              .enabled(this.idle && !this.busy).onClick(() => this.editResource(''))
          }
        }
      }.width(84).justifyContent(FlexAlign.End)
    }.width('100%')
  }

  @Builder
  resourceTab(group: string, label: string) {
    Button(label).type(ButtonType.Normal).height(36).layoutWeight(1).padding(0).borderRadius(8)
      .backgroundColor(this.tab === group ? $r('app.color.surface') : Color.Transparent)
      .fontColor(this.tab === group ? $r('app.color.accent') : $r('app.color.ink'))
      .fontWeight(this.tab === group ? FontWeight.Medium : FontWeight.Normal)
      .accessibilityDescription(this.tab === group ? this.tr('已选择', 'Selected') : '')
      .enabled(!this.busy).onClick(() => { this.tab = group; this.notice = ''; this.resetScroll(); })
  }

  @Builder
  list() {
    Column() {
      ForEach(this.saved.scenarios, (item: Choice, index: number) => {
        if (index) { Divider().margin({ left: 50, right: 16 }) }
        Button({ type: ButtonType.Normal }) {
          this.resourceRow({ title: item.name || item.id, subtitle: this.summary(index),
            icon: this.current() === item.id ? $r('sys.symbol.checkmark_circle_fill') : $r('sys.symbol.circle'),
            tint: this.current() === item.id ? $r('app.color.success') : $r('app.color.ink_secondary'),
            enabled: true, disclosure: true })
        }.width('100%').padding(0).backgroundColor(Color.Transparent).enabled(!this.busy)
          .accessibilityDescription(this.current() === item.id ? this.tr('当前场景', 'Current Scenario') : '')
          .onClick(() => this.open(item.id))
      }, (item: Choice, index: number) => JSON.stringify([item, this.saved.cards[index], this.current()]))
    }.width('100%').backgroundColor($r('app.color.surface')).borderRadius(22)
  }

  @Builder
  heading(label: string) {
    Text(label).fontSize(14).fontColor($r('app.color.ink_secondary')).padding({ left: 14, right: 14 }).margin({ top: 12 })
  }

  @Builder
  action(destructive: boolean) {
    Button({ type: ButtonType.Normal }) {
      Row({ space: 10 }) {
        SymbolGlyph(destructive ? $r('sys.symbol.trash') : $r('sys.symbol.checkmark_circle')).fontSize(18)
          .fontColor([destructive ? $r('app.color.danger') : $r('app.color.accent')])
        Text(destructive ? this.tr('删除场景', 'Delete Scenario') :
          this.sceneID === this.current() ? this.tr('当前场景', 'Current Scenario') : this.tr('设为当前场景', 'Use This Scenario'))
          .layoutWeight(1).fontSize(16).fontColor(destructive ? $r('app.color.danger') : $r('app.color.accent'))
      }.width('100%')
    }.width('100%').height(48).padding({ left: 16, right: 16 }).backgroundColor($r('app.color.surface')).borderRadius(22)
      .enabled(!this.busy && this.sceneID !== this.current()).opacity(this.sceneID === this.current() ? 0.5 : 1)
      .onClick(() => { if (destructive) this.remove(); else this.useScene(); })
  }

  private addWifi(): void {
    const ssid = readSsid().ssid;
    if (!ssid || /[\r\n]/.test(ssid)) {
      this.notice = this.tr('无法读取当前 Wi-Fi，请手动填写', 'Enter your Wi-Fi name manually.');
      return;
    }
    this.notice = '';
    this.ssids = appendSsid(this.ssids, ssid);
  }

  private async savePlace(): Promise<void> {
    if (this.busy || !this.idle) return;
    const ctx = this.getUIContext().getHostContext() as common.UIAbilityContext;
    this.busy = true;
    const scene = this.sceneID;
    this.notice = '';
    try {
      if (!await requestLocation(ctx)) throw new Error('Permission');
      this.notice = this.tr('正在获取当前位置…', 'Getting current location…');
      const fix = await locate();
      if (!this.idle || !this.editing || scene !== this.sceneID) return;
      const place = new ScenePlace();
      place.latitude = fix.latitude;
      place.longitude = fix.longitude;
      this.place = place;
      this.notice = '';
    } catch {
      this.notice = this.tr('请检查定位权限和系统定位服务', 'Check location permissions and Location Services.');
    } finally {
      this.busy = false;
    }
  }

  @Builder
  automaticFields() {
    this.heading(this.tr('自动选择条件', 'Automatic selection'))
    Column({ space: 10 }) {
      TextArea({ text: this.ssids, placeholder: this.tr('Wi-Fi 名称，每行一个', 'Wi-Fi names, one per line') })
        .fontColor($r('app.color.ink')).backgroundColor($r('app.color.canvas')).onChange(v => this.ssids = v)
      Button(this.tr('加入当前 Wi-Fi', 'Add Current Wi-Fi')).type(ButtonType.Normal)
        .backgroundColor(Color.Transparent).fontColor($r('app.color.accent')).height(44).onClick(() => this.addWifi())
      TextInput({ text: this.countries, placeholder: this.tr('地区代码，如 CN, JP, *', 'Regions, e.g. CN, JP, *') })
        .fontColor($r('app.color.ink')).backgroundColor($r('app.color.canvas')).onChange(v => this.countries = v)
      Text(this.tr('连接后如已开启地点场景，优先匹配附近地点（约 300 米），再依次匹配 Wi-Fi、出口地区和其他已知地区（*）。无匹配时沿用当前场景。',
        'When connected, enabled places within 300 m take priority, followed by Wi-Fi, exit region and other known regions (*). No match keeps the current scenario.'))
        .width('100%').fontSize(13).fontColor($r('app.color.ink_secondary'))
      Button(this.place ? this.tr('移除地点', 'Remove Place') : this.tr('使用当前位置', 'Use Current Location'))
        .backgroundColor(Color.Transparent).fontColor(this.place ? $r('app.color.danger') : $r('app.color.accent'))
        .height(44).onClick(() => { if (this.place) this.place = undefined; else this.savePlace(); })
    }.width('100%').padding(16).backgroundColor($r('app.color.surface')).borderRadius(22).enabled(this.idle && !this.busy)
  }

  @Builder
  editor() {
    this.heading(this.tr('基本信息', 'Basics'))
    Column() {
      Row({ space: 12 }) {
        Text(this.tr('场景名称', 'Scenario name')).fontSize(16).fontColor($r('app.color.ink'))
        TextInput({ text: this.name }).height(48).layoutWeight(1).fontSize(16).textAlign(TextAlign.End)
          .padding(0).borderRadius(0).backgroundColor(Color.Transparent).fontColor($r('app.color.ink'))
          .accessibilityText(this.tr('场景名称', 'Scenario name')).enabled(this.idle && !this.busy)
          .onChange(value => { this.name = value; })
      }.width('100%').padding({ left: 16, right: 16 })
      Divider().margin({ left: 16, right: 16 })
      this.outlet(this.tr('默认出口', 'Default Exit'), '', true)
    }.width('100%').backgroundColor($r('app.color.surface')).borderRadius(22)
    this.automaticFields()
    this.heading(this.tr('分流绑定', 'Rule Bindings'))
    Column() {
      if (!this.rules.length) {
        Text(this.tr('暂无规则绑定', 'No rule bindings')).fontColor($r('app.color.ink_secondary')).padding(16)
      }
      ForEach(this.rules, (rule: Line, index: number) => {
        if (index) { Divider().margin({ left: 16, right: 16 }) }
        this.outlet((rule.name || rule.id) + (this.original?.bindings.find(row => row.rule_id === rule.id)?.partial ?
          this.tr('（部分条件）', ' (partial conditions)') : ''), rule.id, rule.enabled)
      }, (rule: Line) => rule.id)
    }.width('100%').backgroundColor($r('app.color.surface')).borderRadius(22)
    if (this.original?.source_order) { this.heading(this.tr('匹配顺序沿用导入配置', 'Match order follows the imported configuration')) }
    if (!this.idle) {
      this.heading(this.tr('断开连接后才能修改场景。', 'Disconnect to edit this scenario.'))
    } else if (this.sceneID && !this.wifi.ssid) {
      this.action(false)
      this.action(true)
    }
  }

  private resourceHost(address?: string): string {
    if (!address) return '';
    try { return url.URL.parseURL(address).host; } catch (e) { return ''; }
  }

  @Builder
  resourceRow(args: ResourceRowArgs) {
    Row({ space: 12 }) {
      Row() {
        if (typeof args.icon === 'string') {
          Shape() {
            Path().commands(args.icon).fill(Color.Transparent)
              .stroke(args.tint).strokeWidth('1.6px').strokeLineCap(LineCapStyle.Round).strokeLineJoin(LineJoinStyle.Round)
          }.width(20).height(20).viewPort({ width: '24px', height: '24px' }).accessibilityLevel('no')
        } else {
          SymbolGlyph(args.icon).fontSize(20).fontColor([args.tint]).accessibilityLevel('no')
        }
      }.width(22).justifyContent(FlexAlign.Center)
      Column({ space: 4 }) {
        Text(args.title).fontSize(16).fontColor($r('app.color.ink'))
        if (args.subtitle) { Text(args.subtitle).fontSize(13).fontColor($r('app.color.ink_secondary')) }
      }.alignItems(HorizontalAlign.Start).layoutWeight(1)
      if (!args.enabled) {
        Text(this.tr('停用', 'Off')).fontSize(13).fontColor($r('app.color.ink_secondary'))
      }
      if (args.disclosure) {
        SymbolGlyph($r('sys.symbol.chevron_right')).fontSize(13)
          .fontColor([$r('app.color.ink_secondary')]).accessibilityLevel('no')
      }
    }.width('100%').constraintSize({ minHeight: 56 }).padding({ left: 16, right: 16, top: 10, bottom: 10 })
      .accessibilityGroup(true)
  }

  @Builder
  resourceEmpty(icon: Resource, title: string) {
    Column({ space: 12 }) {
      SymbolGlyph(icon).fontSize(32).fontColor([$r('app.color.ink_secondary')]).accessibilityLevel('no')
      Text(title).fontSize(18).fontWeight(FontWeight.Bold).fontColor($r('app.color.ink'))
    }.width('100%').constraintSize({ minHeight: 176 }).justifyContent(FlexAlign.Center)
      .backgroundColor($r('app.color.surface')).borderRadius(22)
  }

  private lineIcon(type: string): Resource | string {
    switch (type) {
      case 'direct': return $r('sys.symbol.arrow_right');
      case 'vpn':
        return 'M3 21V3h11v18H3z M14 9h7v12h-7 M7 7h3 M7 11h3 M7 15h3 M17 13h1 M17 17h1';
      case 'tailscale': return $r('sys.symbol.arrowshape_3_triangle_path');
      default:
        return 'M12 2a10 10 0 1 0 0 20a10 10 0 1 0 0-20z ' +
          'M12 2c-3 2-4.5 5.7-4.5 10S9 20 12 22 M12 2c3 2 4.5 5.7 4.5 10s-1.5 8-4.5 10 M3 8h18 M3 16h18';
    }
  }

  private lineType(type: string): string {
    switch (type) {
      case 'direct': return 'Direct';
      case 'vpn': return 'AnyConnect';
      case 'shadowsocks': return 'Shadowsocks';
      case 'trojan': return 'Trojan';
      case 'tailscale': return 'Tailscale';
      case 'vmess': return 'VMess';
      default: return type;
    }
  }

  @Builder
  linesSettings() {
    Column({ space: 12 }) {
      if (this.lines.length) {
        Column() {
          ForEach(this.lines, (line: Line, index: number) => {
            if (index) { Divider().margin({ left: 50, right: 16 }) }
            if (line.type !== 'direct') {
              Button({ type: ButtonType.Normal }) {
                this.resourceRow({ title: line.name || line.id, subtitle: this.lineType(line.type ?? ''), icon: this.lineIcon(line.type ?? ''),
                  tint: line.type === 'tailscale' ? $r('app.color.warning') : $r('app.color.accent'),
                  enabled: line.enabled, disclosure: true })
              }.width('100%').padding(0).backgroundColor(Color.Transparent).enabled(this.idle && !this.busy)
                .onClick(() => { this.editResource(line.id); })
            } else {
              this.resourceRow({ title: line.type === 'direct' && (!line.name || line.name === 'direct') ? this.tr('直连', 'Direct') : line.name,
                subtitle: this.lineType(line.type ?? ''), icon: this.lineIcon(line.type ?? ''),
                tint: $r('app.color.accent'), enabled: line.enabled })
            }
          }, (line: Line) => JSON.stringify(line))
        }.width('100%').backgroundColor($r('app.color.surface')).borderRadius(22)
      } else {
        this.resourceEmpty($r('sys.symbol.arrowshape_3_triangle_path'), this.tr('暂无线路', 'No lines'))
      }
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  private ruleSummary(rule: RuleSummary): string {
    if (rule.type === 'url') return rule.host || this.tr('远程规则集', 'Remote rule set');
    return this.tr(rule.domains + ' 个域名 · ' + rule.cidrs + ' 个 CIDR',
      rule.domains + ' domains · ' + rule.cidrs + ' CIDRs');
  }

  @Builder
  rulesSettings() {
    Column({ space: 18 }) {
      if (this.resources.length) {
        Column() {
          ForEach(this.resources, (rule: RuleSummary, index: number) => {
            if (index) { Divider().margin({ left: 50, right: 16 }) }
            Button({ type: ButtonType.Normal }) {
              this.resourceRow({ title: rule.name, subtitle: this.ruleSummary(rule), icon: this.protectedRule(rule.id) ? $r('sys.symbol.lock_shield_fill') :
                  (rule.enabled ? $r('sys.symbol.checkmark_circle_fill') : $r('sys.symbol.circle')),
                tint: this.protectedRule(rule.id) ? $r('app.color.accent') :
                  (rule.enabled ? $r('app.color.success') : $r('app.color.ink_secondary')),
                enabled: rule.enabled, disclosure: !this.protectedRule(rule.id) })
            }.width('100%').padding(0).backgroundColor(Color.Transparent).enabled(this.idle && !this.busy && !this.protectedRule(rule.id))
              .onClick(() => { this.editResource(rule.id); })
          }, (rule: RuleSummary) => JSON.stringify(rule))
        }.width('100%').backgroundColor($r('app.color.surface')).borderRadius(22)
      } else {
        this.resourceEmpty($r('sys.symbol.list_bullet_square'), this.tr('暂无规则', 'No rules'))
      }
      OfflineRules({ idle: this.idle, busy: $busy, notice: $notice })
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  @Builder
  wifiField(label: string, value: string) {
    Row({ space: 12 }) {
      Text(label).fontSize(16).fontColor($r('app.color.ink'))
      Text(value).layoutWeight(1).textAlign(TextAlign.End).fontSize(16).fontColor($r('app.color.ink_secondary'))
    }.width('100%').constraintSize({ minHeight: 48 }).padding({ left: 16, right: 16, top: 8, bottom: 8 })
  }

  @Builder
  wifiConfirmation() {
    Column() {
      if (this.sceneID) {
        this.wifiField(this.tr('场景', 'Scenario'), this.name || this.sceneID)
      } else {
        Row({ space: 12 }) {
          Text(this.tr('场景名称', 'Scenario name')).fontSize(16).fontColor($r('app.color.ink'))
          TextInput({ text: this.name }).layoutWeight(1).height(48).fontSize(16).textAlign(TextAlign.End)
            .padding(0).backgroundColor(Color.Transparent).fontColor($r('app.color.ink'))
            .accessibilityText(this.tr('场景名称', 'Scenario name')).onChange(value => { this.name = value; })
        }.width('100%').padding({ left: 16, right: 16 })
      }
      Divider().margin({ left: 16, right: 16 })
      this.wifiField(this.tr('当前 Wi-Fi', 'Current Wi-Fi'), this.wifi.ssid)
      Divider().margin({ left: 16, right: 16 })
      this.wifiField(this.tr('上网方式', 'Routing'), this.sceneID ?
        this.summary(this.saved.scenarios.findIndex(scene => scene.id === this.sceneID)) :
        this.tr('全部直连', 'All traffic direct'))
    }.width('100%').backgroundColor($r('app.color.surface')).borderRadius(22).enabled(!this.busy)
    this.heading(this.sceneID ? this.tr('只添加当前 Wi-Fi，保留场景原有的条件和线路。', 'Only this Wi-Fi is added. Other conditions and routes stay unchanged.') :
      this.tr('新场景的流量全部直连，不会自动关闭 VPN。', 'All traffic in this scenario goes directly. The VPN stays on if connected.'))
    this.heading(this.tr('保存后会重新自动选择场景。其他地方的同名 Wi-Fi 也会匹配。', 'Auto will reevaluate after saving. Networks with the same name also match elsewhere.'))
  }

  @Builder
  wifiChoices() {
    this.heading(this.tr('当前 Wi-Fi', 'Current Wi-Fi'))
    Row({ space: 10 }) {
      SymbolGlyph($r('sys.symbol.wifi')).fontSize(18).fontColor([$r('app.color.accent')])
      Text(this.wifi.ssid).fontSize(17).fontWeight(FontWeight.Medium).fontColor($r('app.color.ink')).layoutWeight(1)
    }.width('100%').padding(16).backgroundColor($r('app.color.surface')).borderRadius(22)
    if (this.saved.scenarios.length) {
      this.heading(this.tr('关联已有场景', 'Link an existing scenario'))
      this.list()
    }
    Button({ type: ButtonType.Normal }) {
      this.resourceRow({ title: this.tr('新建场景', 'New Scenario'),
        subtitle: this.tr('自动填入当前 Wi-Fi，全部流量直连', 'Use this Wi-Fi and route all traffic directly.'),
        icon: $r('sys.symbol.plus'), tint: $r('app.color.accent'), enabled: this.canLink(), disclosure: true })
    }.width('100%').padding(0).backgroundColor($r('app.color.surface')).borderRadius(22)
      .enabled(this.canLink() && !this.busy).onClick(() => this.open(''))
    this.heading(this.tr('保存后，其他地方的同名 Wi-Fi 也会匹配。', 'Networks with this name will also match elsewhere.'))
  }

  build() {
    Column({ space: 8 }) {
      this.header()
      if (!this.editing && !this.wifi.ssid) {
        Row({ space: 3 }) {
          this.resourceTab('lines', this.tr('线路', 'Lines'))
          this.resourceTab('rules', this.tr('规则', 'Rules'))
          this.resourceTab('scenarios', this.tr('场景', 'Scenes'))
        }.width('100%').padding(3).borderRadius(11).backgroundColor($r('app.color.hairline'))
      }
      if (this.notice) { Text(this.notice).fontColor($r('app.color.warning')).fontSize(14) }
      Scroll(this.scroller) {
        Column({ space: 10 }) {
          if (this.editing && this.tab !== 'scenarios') {
            ResourceEditor({ resourceGroup: this.tab, resourceDraft: $draft, idle: this.idle, busy: this.busy,
              remove: () => this.confirmDeleteResource() })
          } else if (this.editing && this.linking()) {
            this.wifiConfirmation()
          } else if (this.editing) {
            this.editor()
          } else if (this.linking()) {
            this.wifiChoices()
          } else if (this.wifi.owner) {
            if (this.busy) { LoadingProgress().width(24).height(24) }
          } else if (this.tab === 'scenarios') {
            if (this.saved.scenarios.length) {
              this.list()
            } else {
              this.resourceEmpty($r('sys.symbol.square_grid_2x2'), this.tr('暂无场景', 'No scenes'))
            }
          } else if (this.tab === 'rules') {
            this.rulesSettings()
          } else {
            this.linesSettings()
          }
        }.width('100%').alignItems(HorizontalAlign.Start).padding({ top: 8, bottom: 28 })
      }.width('100%').layoutWeight(1).align(Alignment.Top)
    }.width('100%').height('100%').padding({ top: 8, left: 16, right: 16 })
  }
}
