import bridge from 'libxdialbridge.so';
import { common } from '@kit.AbilityKit';
import { Network } from './Network';
import { Catalog } from './Catalog';
import { AutoPick, CountrySurvey, SsidReading, SsidMemory, ExitRegion, SwitchGuard, WifiShortcut, WifiWatcher } from './AutoScene';
import { canUseLocation, LocationMonitor, matchPlace, validFix } from './LocationScenes';
import { loadSessionProfile } from './Profile';

interface Observation { ssid: string; country: string }

export class AutomaticRouting {
  private wifi: WifiWatcher = new WifiWatcher();
  private location: LocationMonitor = new LocationMonitor();
  private survey: CountrySurvey = new CountrySurvey();
  private guard: SwitchGuard = new SwitchGuard();
  private revision: number = 0;
  private timer: number = -1;
  private place: string = '';
  private tracking: boolean = false;
  private cancelled: boolean = false;
  private pending: number = 0;
  private from: string = '';
  private expiry: number = -1;
  private locationRevision: number = 0;

  private path: string = '';
  private ssid: SsidMemory = new SsidMemory();
  private observedName: string = '';
  private region: ExitRegion = new ExitRegion();
  private pendingNetwork: string = '';
  private intentKey: string = '';
  private retries: number = 0;
  private retryAt: number = 0;
  private switchTimer: number = -1;
  private suggestionID: string = '';

  private onCommit?: () => void;
  private placeTime: number = 0;
  private placesKey: string = '';
  private permitted?: () => boolean;
  private changed?: () => void;
  private refreshTimer: number = -1;
  private retryTimer: number = -1;
  private retried: boolean = false;

  private resetIntent(key: string = ''): void {
    clearTimeout(this.switchTimer);
    this.intentKey = key;
    this.retries = 0;
    this.retryAt = 0;
    this.suggestionID = '';
  }

  resetNetwork(): void {
    clearTimeout(this.refreshTimer);
    this.observedName = '';
    this.path = '';
    this.ssid = new SsidMemory();
    this.resetRegion();
  }

  private resetRegion(): void {
    this.region = new ExitRegion();
    this.retried = false;
    clearTimeout(this.retryTimer);
  }

  disconnected(ctx: common.UIAbilityContext): void {
    this.pending = 0;
    this.onCommit = undefined;
    this.resetIntent();
    clearTimeout(this.retryTimer);
    this.retried = false;
    this.region.disconnected();
    this.cancelled = false;
    this.stopLocation(ctx);
  }

  invalidate(): void {
    ++this.revision;
    this.onCommit = undefined;
    clearTimeout(this.timer);
    this.survey.cancel();
  }

  schedule(run: () => void, delay: number): void {
    this.invalidate();
    this.timer = setTimeout(run, delay);
  }

  stop(ctx: common.UIAbilityContext): void {
    this.disconnected(ctx);
    this.resetNetwork();
    this.placesKey = '';
    this.pendingNetwork = '';
    this.changed = undefined;
    this.invalidate();
    this.wifi.stop();
    this.guard = new SwitchGuard();
  }

  private stopLocation(ctx: common.UIAbilityContext): void {
    ++this.locationRevision;
    clearTimeout(this.expiry);
    this.location.stop(ctx);
    this.place = '';
    this.tracking = false;
    this.permitted = undefined;
    this.placeTime = 0;
  }

  observe(ctx: common.UIAbilityContext, saved: Catalog, connected: boolean, visible: boolean, enabled: boolean,
    changed: () => void, unavailable: () => void): void {
    this.changed = changed;
    this.wifi.start(state => {
      // A disconnect can be followed by a new association before the debounce expires.
      if (state === 0) this.resetNetwork();
      changed();
    });
    const key = JSON.stringify(saved.places);
    if (this.placesKey !== key || (this.location.activeInBackground() && !canUseLocation(ctx, true))) {
      this.stopLocation(ctx);
      this.placesKey = key;
    }
    if (!connected) this.cancelled = false;
    if (!enabled || !connected || !saved.places.length || !canUseLocation(ctx) ||
      (!visible && !this.location.activeInBackground())) {
      this.stopLocation(ctx);
      return;
    }
    const generation = this.locationRevision;
    if (!this.tracking) {
      try {
        const allowed = (): boolean => generation === this.locationRevision &&
          canUseLocation(ctx, this.location.activeInBackground());
        this.location.start(allowed, fix => {
          if (!allowed() || !validFix(fix, Date.now()) || fix.timeStamp < this.placeTime) return;
          this.placeTime = fix.timeStamp;
          const next = matchPlace(saved.places, fix, this.place);
          clearTimeout(this.expiry);
          this.expiry = setTimeout(() => {
            if (this.place) { this.place = ''; changed(); }
          }, this.placeTime + 600000 - Date.now());
          if (next !== this.place) { this.place = next; changed(); }
        });
        this.permitted = allowed;
        this.tracking = true;
      } catch {
        unavailable();
        return;
      }
    }
    if (visible && !this.cancelled && canUseLocation(ctx, true)) {
      const cancelled = (): void => {
        if (generation !== this.locationRevision) return;
        this.cancelled = true;
        this.stopLocation(ctx);
        changed();
        unavailable();
      };
      this.location.enableBackground(ctx, cancelled).catch(() => {
        if (generation !== this.locationRevision) return;
        this.cancelled = true;
        unavailable();
      });
    }
  }

  // SessionHost delivers only the final receipt for the request it sent.
  confirm(selected: number, outcome: string, request: string): void {
    if (!this.pending) return;
    if (outcome === 'committed' && this.pending === selected) {
      this.guard.note(this.from, this.pendingNetwork, Date.now());
      this.onCommit?.();
      this.resetIntent();
    } else if (outcome === 'reconnect') {
      this.suggestionID = request;
    } else {
      // A dropped request and a typed transient error share the core budget.
      // A terminal error or exhausted budget stays blocked for this intent.
      this.retryAt = Number.POSITIVE_INFINITY;
      if (outcome === 'transient' || outcome === 'cancelled') {
        let delay = 0;
        try {
          delay = Number(bridge.document('', 'switch_retry', this.retries.toString(), 0));
        } catch { /* An unavailable budget must not allow unbounded retries. */ }
        if (delay > 0) {
          this.retries++;
          this.retryAt = Date.now() + delay;
          this.switchTimer = setTimeout(() => this.changed?.(), delay);
        }
      }
    }
    this.onCommit = undefined;
    this.pending = 0;
  }

  async evaluate(dir: string, saved: Catalog, active: number, connected: boolean,
    direct: () => Promise<string>, current: () => boolean, hint: (zh: string, en: string) => void,
    select: (index: number) => Promise<boolean>, net: Network, shortcut?: (wifi: WifiShortcut) => void,
    suggest?: (id: string) => void): Promise<void> {
    if (this.pending) return;
    const revision = this.revision;
    const valid = (): boolean => revision === this.revision && current();
    if (connected && this.tracking && !this.place) await this.location.initial;
    if (!valid()) return;
    const stored = await loadSessionProfile(dir);
    if (!valid()) return;
    if (!stored.version.every((v, i) => v === saved.version[i])) throw new Error('Stale profile');
    const physical = JSON.stringify([net.type, net.name, String(net.index), net.gateways]);
    const path = physical + ':' + net.netId;
    if (this.path !== path) {
      this.resetNetwork();
      this.path = path;
    }
    const wifi = net.type === 'wifi' ? this.ssid.read(Date.now()) : new SsidReading();
    if (this.observedName !== wifi.ssid) {
      this.resetRegion();
      this.observedName = wifi.ssid;
    }
    clearTimeout(this.refreshTimer);
    if (wifi.borrowed) {
      this.refreshTimer = setTimeout(() => this.changed?.(), this.ssid.remaining(Date.now()));
    }
    const place = connected && this.permitted?.() && Date.now() < this.placeTime + 600000 ? this.place : '';
    const network = JSON.stringify([physical, wifi.ssid, place]);
    const observation: Observation = { ssid: wifi.ssid, country: '' };
    const pick = (): AutoPick => JSON.parse(bridge.document(stored.profile, 'auto_pick',
      JSON.stringify(observation), 0)) as AutoPick;
    // The network can belong to another scenario even when a place takes priority.
    // A borrowed SSID may stabilize routing, but must never authorize an edit.
    let choice = pick();
    if (wifi.ssid && !wifi.borrowed) {
      shortcut?.(new WifiShortcut(wifi.ssid, choice.reason === 'wifi' ? choice.scenario_id : ''));
    }
    if (place) {
      choice = new AutoPick();
      choice.scenario_id = place;
      choice.reason = 'place';
    }
    if (choice.needs_country) {
      if (this.region.needsProbe(connected, Date.now())) {
        let code = '';
        try {
          code = connected ? await direct() : await this.survey.lookup(valid);
        } catch { /* A failed recheck cannot extend a cached observation. */ }
        if (!valid()) return;
        if (net.type === 'wifi' && this.ssid.read(Date.now()).ssid !== wifi.ssid) {
          this.resetRegion();
          this.changed?.();
          return;
        }
        this.region.record(code, connected, Date.now());
        clearTimeout(this.retryTimer);
        if (code) this.retried = false;
        else if (!this.retried && this.changed) {
          this.retried = true;
          this.retryTimer = setTimeout(() => this.changed?.(), 5000);
        }
      }
      observation.country = this.region.value(Date.now());
      if (!observation.country) {
        hint('无法确定出口地区，保留当前场景', 'Region unavailable. Keeping the current scenario.');
        return;
      }
      choice = pick();
    }
    const target = choice.scenario_id;
    const index = saved.scenarios.findIndex(s => s.id === target) + 1;
    if (!valid()) return;
    const key = JSON.stringify([path, network, observation.country, target, saved.version]);
    if (connected && key !== this.intentKey) this.resetIntent(key);
    if (!index) {
      if (wifi.denied) hint('无法读取 Wi-Fi 名称，沿用所选场景', 'Wi-Fi unavailable. Keeping the current scenario.');
      else hint('当前网络没有对应场景，沿用所选场景', 'No match. Keeping the current scenario.');
      return;
    }
    // A match explains the selected scene only after the VPN or local store confirms it.
    const matched = (): void => {
      if (!valid()) return;
      if (choice.reason === 'place') hint('已匹配附近地点', 'Nearby place matched');
      else if (choice.reason === 'wifi') hint('已连接 Wi-Fi「' + wifi.ssid + '」', 'Wi-Fi: ' + wifi.ssid);
      else hint('网络出口在 ' + observation.country, 'Network region: ' + observation.country);
    };
    if (active === index) {
      matched();
      return;
    }
    if (connected && this.suggestionID) {
      hint('', '');
      suggest?.(this.suggestionID);
      return;
    }
    if (connected && this.retryAt > Date.now()) {
      hint('自动切换失败，保留当前场景', 'Automatic switch failed. Keeping the current scenario.');
      return;
    }
    if (!this.guard.allows(target, network, connected, Date.now())) {
      hint('近期已从该场景切走，可手动切回', 'Recently left this scenario. Switch back manually.');
      return;
    }
    hint('', '');
    if (connected) {
      clearTimeout(this.switchTimer);
      this.pendingNetwork = network;
      this.pending = index;
      this.onCommit = matched;
      this.from = saved.scenarios[active - 1]?.id ?? '';
    }
    const accepted = await select(index);
    if (revision !== this.revision) return;
    if (!accepted) {
      this.pending = 0;
      this.onCommit = undefined;
    } else if (!connected) matched();
  }
}
