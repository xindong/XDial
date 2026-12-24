import { fileIo } from '@kit.CoreFileKit';
import { util } from '@kit.ArkTS';
import { Want } from '@kit.AbilityKit';

export const QUERY = 'xdial.VPN_QUERY';
export const REPLY = 'xdial.VPN_REPLY';

export interface Request {
  generation: string;
  request: string;
  ticket?: string;
  selection?: number;
  automatic?: boolean;
  // A status query may overtake the original selection on the event bus.
  checkingSwitch?: string;
  progress?: boolean;
  probe?: boolean;
  country?: boolean;
  egress?: string;
  epoch?: number;
}

export class Scenarios {
  labels: string[] = [];
  selected: number = 0;
}

export interface SwitchReceipt {
  id: string;
  target: number;
  automatic: boolean;
  outcome: string;
}

export interface Snapshot extends Request {
  receipt?: SwitchReceipt;
  scenarios: Scenarios;
  notice: string;
  reconnect?: number;
  phase: string;
  epoch: number;
  network: string;
  sampledAt: number;
  connectedAt: number;
  outages?: number;
  upload: number;
  download: number;
}

export function command(generation: string): Request {
  return { generation: generation, request: util.generateRandomUUID() };
}

export function vpnWant(bundle: string, cmd: Request): Want {
  return { bundleName: bundle, abilityName: 'XDialVpnAbility',
    parameters: { generation: cmd.generation, request: cmd.request } };
}

// The UI alone writes desired intent. A per-generation receipt survives abrupt
// process loss, but a normal extension shutdown retires only its own receipt.
export class Intent {
  private dir: string;
  constructor(dir: string) { this.dir = dir; }

  current(): string { return this.read('/vpn-intent'); }
  stopping(): string { return this.read('/vpn-stopping'); }

  interrupted(): boolean { return !!this.read('/vpn-interrupted') || !!this.read('/vpn-retry'); }

  // Consume the one-shot retry before starting a new authorization transaction.
  takeRetry(expected: string = ''): boolean {
    const id = this.read('/vpn-retry');
    if (!id || (expected && id !== expected) || this.current() || this.stopping()) return false;
    fileIo.renameSync(this.dir + '/vpn-retry', this.dir + '/vpn-interrupted');
    return true;
  }

  interrupt(id: string, retry: boolean = false): void {
    if (!id || this.current() !== id) throw new Error('session changed');
    const marker = retry ? '/vpn-retry' : '/vpn-interrupted';
    fileIo.renameSync(this.dir + '/vpn-intent', this.dir + marker);
    this.retire(id);
  }

  private read(name: string): string {
    const path = this.dir + name;
    if (!fileIo.accessSync(path)) return '';
    const value = fileIo.readTextSync(path);
    return /^[0-9a-fA-F-]{36}$/.test(value) ? value : '';
  }

  begin(): string {
    const id = util.generateRandomUUID();
    const path = this.dir + '/vpn-intent';
    const tmp = path + '.' + id;
    try {
      const f = fileIo.openSync(tmp, fileIo.OpenMode.CREATE | fileIo.OpenMode.WRITE_ONLY);
      try {
        if (fileIo.writeSync(f.fd, id) !== id.length) throw new Error('intent write failed');
        fileIo.fsyncSync(f.fd);
      } finally { fileIo.closeSync(f); }
      const retry = this.dir + '/vpn-retry';
      if (fileIo.accessSync(retry)) fileIo.unlinkSync(retry);
      const interrupted = this.dir + '/vpn-interrupted';
      if (fileIo.accessSync(interrupted)) fileIo.unlinkSync(interrupted);
      fileIo.renameSync(tmp, path);
    } finally {
      if (fileIo.accessSync(tmp)) fileIo.unlinkSync(tmp);
    }
    return id;
  }

  // An accepted stop request can outlive the UI and the system call.
  // Move the intent atomically so it cannot trigger automatic recovery.
  requestStop(id: string): void {
    if (this.stopping() === id) return;
    if (!id || this.current() !== id) throw new Error('session changed');
    fileIo.renameSync(this.dir + '/vpn-intent', this.dir + '/vpn-stopping');
  }

  clear(id: string): void {
    if (id && this.stopping() === id) fileIo.unlinkSync(this.dir + '/vpn-stopping');
    if (id && this.current() === id) fileIo.unlinkSync(this.dir + '/vpn-intent');
    this.retire(id);
  }

  confirmed(id: string): boolean {
    return !!id && fileIo.accessSync(this.dir + '/vpn-active-' + id);
  }

  confirm(id: string): void {
    if (!id || this.current() !== id) throw new Error('session cancelled');
    const f = fileIo.openSync(this.dir + '/vpn-active-' + id, fileIo.OpenMode.CREATE | fileIo.OpenMode.WRITE_ONLY);
    fileIo.closeSync(f);
  }

  retire(id: string): void {
    if (!this.confirmed(id)) return;
    const path = this.dir + '/vpn-active-' + id;
    try {
      fileIo.unlinkSync(path);
    } catch {
      // A failed unlink must not authorize a redial. Move only this empty
      // receipt out of the active namespace, reusing one inert file.
      if (fileIo.accessSync(path)) fileIo.renameSync(path, this.dir + '/vpn-retired');
    }
  }
}
