import { util } from '@kit.ArkTS';
import { loadSessionProfile, saveSelection } from '../Profile';
import { Request, Scenarios } from '../Session';
import bridge from 'libxdialbridge.so';

interface SceneLabel { id: string; name: string }
interface SceneCatalog { scenarios: SceneLabel[] }

// A consumed ticket cannot select a second time, even after switching back.
export class ScenarioSession {
  view: Scenarios = new Scenarios();
  ticket: string = util.generateRandomUUID();
  message: string = '';
  reconnect: number = 0;
  version: Uint8Array = new Uint8Array(0);
  private timer: number = -1;
  private serial: number = 0;
  private saving: string = '';

  retireTicket(): void {
    this.ticket = util.generateRandomUUID();
    this.reconnect = 0;
  }

  async select(cmd: Request, handle: number, dir: string, current: () => boolean, changed: () => void): Promise<string> {
    const index = cmd.selection;
    if (cmd.ticket !== this.ticket || index === undefined || !Number.isSafeInteger(index) ||
        index < 1 || index > 256 || index === this.view.selected || !current()) return 'cancelled';
    this.retireTicket();
    try {
      // A Wi-Fi shortcut can append a Direct scenario while this tunnel is alive.
      // Read it locally; never send profile data through the event channel.
      const stored = await loadSessionProfile(dir);
      if (!current()) return 'cancelled';
      if (stored.version.every((v, i) => v === this.version[i])) {
        if (index > this.view.labels.length) throw new Error('Unknown scenario');
        await bridge.selectScenario(handle, index);
      } else {
        const raw = bridge.document(stored.profile, 'runtime_profile', '', 0);
        const view = JSON.parse(bridge.document(raw, 'editor', '', 0)) as SceneCatalog;
        if (index > view.scenarios.length) throw new Error('Unknown scenario');
        await bridge.selectScenario(handle, index, raw);
        if (!current()) return 'cancelled';
        this.view.labels = view.scenarios.map(scene => scene.name || scene.id);
        this.version = stored.version;
      }
      if (!current()) return 'cancelled';
    } catch (error) {
      if (!current()) return 'cancelled';
      if ((error as Error)?.message === 'scenario requires reconnect') {
        this.message = '';
        this.reconnect = index;
        return 'reconnect';
      }
      this.message = '切换失败，已保留原场景';
      return (error as Error)?.message === 'scenario temporarily unavailable' ? 'transient' : 'failed';
    }
    this.message = '';
    this.view.selected = index;
    clearTimeout(this.timer);
    const serial = ++this.serial;
    this.saving = '正在保存场景';
    const valid = (): boolean => serial === this.serial && current();
    const persist = async (): Promise<void> => {
      try {
        await saveSelection(dir, this.version, index, valid);
        if (!valid()) return;
        this.saving = '';
      } catch {
        if (!valid()) return;
        this.saving = '场景已切换，保存失败，将自动重试';
        this.timer = setTimeout(() => { if (valid()) persist(); }, 5000);
      }
      changed();
    };
    persist();
    return 'committed';
  }

  status(): string {
    return [this.message, this.saving].filter((value: string) => value.length > 0).join(' · ');
  }

  close(): void {
    ++this.serial;
    clearTimeout(this.timer);
  }
}
