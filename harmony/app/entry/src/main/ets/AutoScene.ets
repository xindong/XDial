import { http } from '@kit.NetworkKit';
import { BusinessError } from '@kit.BasicServicesKit';
import wifiManager from '@ohos.wifiManager';

// What the app can see of the current network: the Wi-Fi name and, when the
// decision needs it, the country the local network exits from. The decision
// itself is the shared Go policy (profile op `auto_pick`).
export class SsidReading {
  ssid: string = '';
  // The system refused the Wi-Fi permission, so "no name" does not mean "not on Wi-Fi".
  denied: boolean = false;
  linked: boolean = false;
  borrowed: boolean = false;
}

export class WifiShortcut {
  ssid: string;
  owner: string;

  constructor(ssid: string = '', owner: string = '') {
    this.ssid = ssid;
    this.owner = owner;
  }

  current(): boolean {
    return !!this.ssid && readSsid().ssid === this.ssid;
  }
}

export function appendSsid(names: string, ssid: string): string {
  if (!ssid || names.split('\n').some(name => name.trim() === ssid)) return names;
  return names ? names + '\n' + ssid : ssid;
}

export function suggestedName(base: string, names: string[]): string {
  let name = base;
  let suffix = 2;
  while (names.includes(name)) name = base + ' ' + suffix++;
  return name;
}

export class AutoPick {
  scenario_id: string = '';
  reason: string = '';
  needs_country: boolean = false;
}

const UNKNOWN_SSIDS: string[] = ['', '<unknown ssid>', '0x'];

export function readSsid(): SsidReading {
  const reading = new SsidReading();
  try {
    if (!wifiManager.isWifiActive() || !wifiManager.isConnected()) return reading;
    reading.linked = true;
    let name = wifiManager.getLinkedInfoSync().ssid;
    if (name.length >= 2 && name.startsWith('"') && name.endsWith('"')) name = name.substring(1, name.length - 1);
    // The editor normalizes line boundaries. Do not turn an ambiguous name into another network.
    if (name === name.trim() && !/[\r\n\x00]/.test(name) && !UNKNOWN_SSIDS.includes(name.toLowerCase())) {
      reading.ssid = name;
    }
  } catch (e) {
    reading.denied = (e as BusinessError).code === 201;
  }
  return reading;
}

// Apple's region service replies with a bare two-letter code in the body.
export function parseAppleReply(body: string): string {
  for (const line of body.split(/\r?\n/)) {
    const text = line.trim();
    if (/^[A-Z]{2}$/.test(text) && text !== 'XX') return text;
  }
  return '';
}

// Cloudflare's trace has a `loc=XX` line; XX and T1 mean "unknown".
export function parseCloudflareTrace(body: string): string {
  for (const line of body.split(/\r?\n/)) {
    if (!line.startsWith('loc=')) continue;
    const code = line.substring(4).trim().toUpperCase();
    if (/^[A-Z]{2}$/.test(code) && code !== 'XX' && code !== 'T1') return code;
  }
  return '';
}

// Match the Direct probe's shared deadline and stagger. Each lookup owns
// its requests so a late reply cannot cancel the next network's survey.
const COUNTRY_TIMEOUT_MS = 6000;
const COUNTRY_STAGGER_MS = 1500;

export class CountrySurvey {
  private abort?: () => void;

  cancel(): void {
    this.abort?.();
  }

  private async fetch(url: string, requests: http.HttpRequest[]): Promise<string> {
    try {
      const request = http.createHttp();
      requests.push(request);
      const response = await request.request(url, {
        method: http.RequestMethod.GET, expectDataType: http.HttpDataType.STRING,
        connectTimeout: COUNTRY_TIMEOUT_MS, readTimeout: COUNTRY_TIMEOUT_MS, usingCache: false
      });
      return response.responseCode === 200 ? String(response.result) : '';
    } catch {
      return '';
    }
  }

  lookup(current: () => boolean): Promise<string> {
    this.cancel();
    if (!current()) return Promise.resolve('');
    return new Promise<string>((resolve) => {
      const requests: http.HttpRequest[] = [];
      let done = false;
      let fallbackStarted = false;
      let failures = 0;
      let stagger = -1;
      let deadline = -1;
      const finish = (code: string): void => {
        if (done) return;
        done = true;
        this.abort = undefined;
        clearTimeout(stagger);
        clearTimeout(deadline);
        for (const request of requests) {
          try { request.destroy(); } catch { /* Already released by the OS. */ }
        }
        resolve(code);
      };
      const accept = (code: string): boolean => {
        if (done) return true;
        if (!current()) finish('');
        else if (code) finish(code);
        else if (++failures === 2) finish('');
        return done;
      };
      const fallback = (): void => {
        if (done || fallbackStarted) return;
        if (!current()) return finish('');
        fallbackStarted = true;
        this.fetch('https://gspe1-ssl.ls.apple.com/pep/gcc', requests).then(body => {
          accept(parseAppleReply(body));
        });
      };
      this.abort = () => finish('');
      deadline = setTimeout(() => finish(''), COUNTRY_TIMEOUT_MS);
      stagger = setTimeout(fallback, COUNTRY_STAGGER_MS);
      this.fetch('https://www.cloudflare.com/cdn-cgi/trace', requests).then(body => {
        if (!accept(parseCloudflareTrace(body))) fallback();
      });
    });
  }
}

// Don't bounce back to a scenario we just left automatically while connected:
// two conflicting observations (for example a probe that slipped through the
// tunnel) must stop and suggest, not drop and reconnect over and over. Mirrors
// the cooldown in core/mobile ScenarioController (10 minutes).
const DEPARTURE_WINDOW_MS = 600000;

class Departure {
  network: string = '';
  from: string = '';
  at: number = 0;
}

export class SwitchGuard {
  private departures: Departure[] = [];

  note(from: string, network: string, now: number): void {
    const entry = new Departure();
    entry.network = network;
    entry.from = from;
    entry.at = now;
    this.departures = this.departures.filter((item: Departure) => now - item.at <= DEPARTURE_WINDOW_MS);
    this.departures.push(entry);
  }

  allows(target: string, network: string, connected: boolean, now: number): boolean {
    if (!connected) return true;
    return !this.departures.some((item: Departure) => item.from === target && item.network === network && now - item.at <= DEPARTURE_WINDOW_MS);
  }
}

// The default network monitor also runs during a VPN session. Listen for
// SSID changes separately because two access points can share the same route.
export class WifiWatcher {
  private handler?: (state: number) => void;
  start(change: (state: number) => void): void {
    if (this.handler) return;
    try {
      this.handler = change;
      wifiManager.on('wifiConnectionChange', this.handler);
    } catch {
      this.handler = undefined;
    }
  }
  stop(): void {
    try { if (this.handler) wifiManager.off('wifiConnectionChange', this.handler); } catch {}
    this.handler = undefined;
  }
}

// Both observations are scoped to one live network. Missing reads never renew
// a lease, and a permission denial must not resurrect a previously read name.
export class SsidMemory {
  private name: string = '';
  private until: number = 0;

  read(now: number): SsidReading {
    const reading = readSsid();
    if (reading.denied || !reading.linked) this.name = '';
    else if (reading.ssid) {
      this.name = reading.ssid;
      this.until = now + 15000;
    } else if (this.name && now < this.until) {
      reading.ssid = this.name;
      reading.borrowed = true;
    }
    return reading;
  }

  remaining(now: number): number {
    return this.name ? Math.max(0, this.until - now) : 0;
  }
}

export class ExitRegion {
  private code: string = '';
  private until: number = 0;
  private verified: boolean = false;
  private retry: number = 0;
  private failedDirect: boolean = false;

  needsProbe(connected: boolean, now: number): boolean {
    if (connected === this.failedDirect && now < this.retry) return false;
    return now >= this.until || (connected && !this.verified);
  }

  value(now: number): string {
    return now < this.until ? this.code : '';
  }

  record(code: string, connected: boolean, now: number): void {
    if (!/^[A-Z]{2}$/.test(code) || code === 'XX') {
      this.failedDirect = connected;
      this.retry = now + 5000;
      return;
    }
    this.code = code;
    this.until = now + 300000;
    this.verified = connected;
    this.retry = 0;
  }

  disconnected(): void {
    this.verified = false;
    this.retry = 0;
  }
}
