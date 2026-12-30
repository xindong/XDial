import { DropDiagnostics } from '../DropDiagnostics';
import { rpc } from '@kit.IPCKit';
import { BIND_ONLY_PARAM } from '../ExtensionBinding';
import { Option, enabled } from '../ConnectionSettings';
import { systemDateTime } from '@kit.BasicServicesKit';
import { ScenarioSession } from './ScenarioSession';
import { Scenarios, Intent, QUERY, REPLY, Request, Snapshot, SwitchReceipt } from '../Session';
import { SessionChannel } from '../SessionChannel';
import { VpnExtensionAbility, vpnExtension, connection } from '@kit.NetworkKit';
import { Want } from '@kit.AbilityKit';
import { loadSessionProfile } from '../Profile';
import { seedRules } from '../BundledRules';
import { hilog } from '@kit.PerformanceAnalysisKit';
import bridge from 'libxdialbridge.so';
import { createCore, Network, NetworkEvents, refresh } from '../Network';
import { record } from './RecoveryLog';

interface Traffic {
  upload_bytes: number;
  download_bytes: number;
}

interface Lease {
  epoch: number;
  phase: string;
}

interface Recovery {
  state: Lease;
  scenarios: Scenarios;
  delay: number;
}

const LOG_DOMAIN = 0x0000;
const LOG_TAG = 'XDialVPN';
class Preparation {
  profile: string = '';
  selection: number = 0;
  dns: string[] = [];
  netId: number = 0;
  base: string = '';
}

// System TUN parameters the core derives from the compiled TUN inbound.
// Addresses and routes are CIDR strings already validated by the core.
class Tunnel {
  mtu: number = 0;
  addresses: string[] = [];
  routes: string[] = [];
  dns: string[] = [];
}

// connection.NetAddress.family values.
enum Family { IPv4 = 1, IPv6 = 2 }

function family(address: string): Family {
  return address.includes(':') ? Family.IPv6 : Family.IPv4;
}

function link(cidr: string): connection.LinkAddress {
  const parts = cidr.split('/');
  const address = parts[0];
  return { address: { address, family: family(address) }, prefixLength: Number(parts[1]) } as connection.LinkAddress;
}

function route(cidr: string): connection.RouteInfo {
  const destination = link(cidr);
  return {
    interface: '', destination, gateway: destination.address, hasGateway: false, isDefaultRoute: true
  } as connection.RouteInfo;
}

export default class XDialVpnAbility extends VpnExtensionAbility {
  private vpn?: vpnExtension.VpnConnection;
  private handle: number = 0;
  private closed: boolean = false;

  private events: NetworkEvents = new NetworkEvents();
  private timer: number = -1;
  private tick: number = -1;
  private generation: number = 0;
  private last: string = '';
  private want?: Want;

  private session: string = '';
  private intent?: Intent;
  private bus?: SessionChannel;
  private lease: Lease = { phase: 'connecting', epoch: 0 };
  private network: string = '';
  private receipt?: SwitchReceipt;
  private scenes: ScenarioSession = new ScenarioSession();
  private connectedAt: number = -1;
  private outages: number = 0;

  private startupStage: string = 'session';

  private bindingStub?: rpc.RemoteObject;

  onConnect(want: Want): rpc.RemoteObject | null {
    if (this.closed || !this.session || this.connectedAt < 0 ||
        want.parameters?.[BIND_ONLY_PARAM] !== true || want.parameters?.['generation'] !== this.session) return null;
    if (!this.bindingStub) this.bindingStub = new rpc.RemoteObject('com.xd.xdial.vpn.bind');
    return this.bindingStub;
  }

  onCreate(want: Want): void {
    // A racing bind may cold-start an empty instance. Do not open a TUN or
    // call stopVpnExtensionAbility, which could stop a newer session.
    if (want.parameters?.[BIND_ONLY_PARAM] === true) return;
    if (this.want || this.closed) return;
    this.want = want;
    this.open(want).catch((error: Error) => this.fail(this.startupStage, error));
  }

  private async open(want: Want): Promise<void> {
    this.intent = new Intent(this.context.filesDir);
    const id = String(want.parameters?.['generation'] ?? '');
    this.session = id;
    if (!id || !want.parameters?.['request'] || id !== this.intent.current()) {
      throw new Error('invalid session');
    }
    this.bus = new SessionChannel(this.context.applicationInfo.name);
    await this.bus.listen(QUERY, raw => this.answer(raw));
    if (this.closed) return;
    if (this.intent.current() !== id) throw new Error('session cancelled');
    this.changed();
    await this.connect();
  }

  private changed(progress: boolean = false): void {
    const notice: Request = { generation: this.session, request: '', progress: progress };
    this.bus?.send(REPLY, JSON.stringify(notice));
  }

  private probing: boolean = false;

  private async probe(cmd: Request): Promise<void> {
    const current = (): boolean => !this.closed && this.handle > 0 && this.intent?.current() === this.session &&
      this.lease.phase === 'connected' && cmd.epoch === this.lease.epoch && cmd.ticket === this.scenes.ticket;
    if (!current()) return;
    let egress = '';
    if (!this.probing && !this.working) {
      this.probing = true;
      try {
        egress = cmd.country ? await bridge.probeCountry(this.handle) : await bridge.probeEgress(this.handle);
      } catch {
        // A retired session or unavailable outbound must never leak a native error.
      } finally {
        this.probing = false;
      }
    }
    if (!current()) return;
    const response: Request = { generation: this.session, request: cmd.request, epoch: cmd.epoch,
      ticket: cmd.ticket, probe: true, country: cmd.country, egress: egress };
    this.bus?.send(REPLY, JSON.stringify(response));
  }

  private async answer(raw: string): Promise<void> {
    if (this.closed) return;
    try {
      const cmd = JSON.parse(raw) as Request;
      if (cmd.generation !== this.session || !cmd.request) return;
      if (cmd.probe) {
        await this.probe(cmd);
        return;
      }
      if (cmd.selection !== undefined && this.receipt?.outcome !== 'pending' && cmd.ticket === this.scenes.ticket &&
        this.lease.phase === 'connected' && cmd.epoch === this.lease.epoch) {
        // Publish ownership before waiting behind a network recovery. Polls still show the old route.
        const receipt: SwitchReceipt = { id: cmd.request, target: cmd.selection, automatic: !!cmd.automatic, outcome: 'pending' };
        this.receipt = receipt;
        try {
          await this.reconcile('selection', cmd);
        } finally {
          if (receipt.outcome === 'pending') {
            this.scenes.retireTicket();
            receipt.outcome = 'cancelled';
          }
          if (!this.closed) this.changed();
        }
        if (this.closed) return;
      } else if (cmd.checkingSwitch && cmd.checkingSwitch !== this.receipt?.id && cmd.ticket === this.scenes.ticket &&
        this.receipt?.outcome !== 'pending') {
        // The original event was lost or has not arrived. Fence any late delivery before cancelling it.
        this.scenes.retireTicket();
        this.receipt = { id: cmd.checkingSwitch, target: 0, automatic: false, outcome: 'cancelled' };
      }
      const traffic: Traffic = this.handle ? JSON.parse(bridge.traffic(this.handle)) as Traffic :
        { upload_bytes: 0, download_bytes: 0 };
      const reply: Snapshot = { generation: this.session, request: cmd.request,
        receipt: this.receipt, scenarios: this.scenes.view, ticket: this.scenes.ticket, reconnect: this.scenes.reconnect, notice: this.scenes.status(),
        phase: this.lease.phase, epoch: this.lease.epoch, network: this.network, outages: this.outages,
        sampledAt: systemDateTime.getUptime(systemDateTime.TimeType.STARTUP), connectedAt: this.connectedAt,
        upload: traffic.upload_bytes, download: traffic.download_bytes };
      this.bus?.send(REPLY, JSON.stringify(reply));
    } catch {
      hilog.warn(0, 'XDialVPN', 'snapshot unavailable');
    }
  }

  private async fail(stage: string, error?: Error): Promise<void> {
    if (this.closed) return;
    // Only emit local labels. SDK exceptions can contain paths or credentials.
    const message = error?.message ?? '';
    let reason = stage;
    if (message === 'Profile authentication failed') reason = 'huks_decrypt';
    if (message === 'session cancelled') reason = 'cancelled';
    if (message.startsWith('underlay bind failed')) reason = 'network_bind';
    if (message === 'VPN preparation failed') reason = 'profile_prepare';
    if (message === 'exit readiness failed') reason = 'exit_readiness';
    if (message === 'VPN session start failed') reason = 'engine_start';
    if (message === 'cannot retire VPN session') reason = 'engine_stop';
    if (this.connectedAt >= 0 && reason !== 'cancelled') {
      DropDiagnostics.failure(this.context.filesDir, this.session, reason);
    }
    record(this.context.filesDir, 'failed ' + stage + (reason === stage ? '' : ' ' + reason));
    await this.close(true).catch(() => hilog.error(0, 'XDialVPN', 'release failed'));
    try {
      const current = this.intent?.current();
      if (this.want && (!current || current === this.session)) {
        await vpnExtension.stopVpnExtensionAbility(this.want);
      }
    } catch {
      hilog.error(0, 'XDialVPN', 'extension stop failed');
    }
  }

  private sample(): Network {
    try {
      return refresh(this.handle);
    } catch {
      // A disappearing interface can invalidate a snapshot between SDK calls.
      bridge.network(this.handle, '');
      return new Network();
    }
  }

  private working?: Promise<void>;
  private queued: string = '';

  // Coalesce network notifications while the worker owns the core. Always
  // resample after it returns. Never replay a selection against a new epoch.
  private async reconcile(event: string, cmd?: Request): Promise<void> {
    if (this.closed) return;
    if (this.working) {
      if (!cmd) {
        this.queued = event;
        return;
      }
      await this.working;
      if (this.closed || cmd.epoch !== this.lease.epoch) return;
      return this.reconcile(event, cmd);
    }
    this.working = this.apply(event, cmd);
    try {
      await this.working;
    } finally {
      this.working = undefined;
      const next = this.queued;
      this.queued = '';
      if (next && !this.closed) this.reconcile(next);
    }
  }

  private async apply(event: string, cmd?: Request): Promise<void> {
    if (this.closed) return;
    const generation = ++this.generation;
    clearTimeout(this.timer);
    try {
      if (this.intent?.current() !== this.session) {
        await this.fail('cancelled');
        return;
      }
      const net = this.sample();
      const allow = this.connectedAt < 0 || enabled(this.context.filesDir, Option.OnNetwork);
      const result = JSON.parse(await bridge.recover(this.handle, allow)) as Recovery;
      if (result.state.phase === 'disconnected') {
        await this.fail('cancelled');
        return;
      }
      if (this.closed) return;
      const state = result.state.phase + ' #' + result.state.epoch + ' ' + net.type;
      // A brief outage can start and end between two UI queries.
      if (this.connectedAt >= 0 && (result.state.phase === 'waiting_network' || result.state.phase === 'backoff') &&
        this.lease.phase !== 'waiting_network' && this.lease.phase !== 'backoff') {
        this.outages++;
      }
      this.lease = result.state;
      this.scenes.view = result.scenarios;
      this.network = net.index > 0 ? net.type : '';
      if (cmd && !this.queued && this.lease.phase === 'connected' && cmd.epoch === this.lease.epoch) {
        const outcome = await this.scenes.select(cmd, this.handle, this.context.filesDir,
          () => !this.closed && this.intent?.current() === this.session, () => this.changed());
        if (this.receipt && this.receipt.id === cmd.request) this.receipt.outcome = outcome;
      }
      if (this.connectedAt < 0 && result.state.phase === 'connected') {
        this.intent?.confirm(this.session);
        this.connectedAt = systemDateTime.getUptime(systemDateTime.TimeType.STARTUP);
      }
      // Reuse the core health check for live-view progress. The UI does
      // not need a background poll or a second keepalive timer.
      if (state !== this.last) this.changed();
      else if (event === 'check') this.changed(true);
      if (state !== this.last || event === 'check') {
        record(this.context.filesDir, event, this.handle, result.state.phase, result.state.epoch, net.type);
        this.last = state;
      }
      if (result.delay >= 0) {
        this.timer = setTimeout(() => {
          if (!this.closed && generation === this.generation) this.reconcile('retry');
        }, result.delay);
      }
    } catch (error) {
      await this.fail('recovery', error as Error);
    }
  }

  private async connect(): Promise<void> {
    this.startupStage = 'vpn_create';
    const vpn = vpnExtension.createVpnConnection(this.context);
    this.vpn = vpn;
    this.startupStage = 'process_protection';
    await vpn.protectProcessNet();
    if (this.closed) return;
    if (this.intent?.current() !== this.session) throw new Error('session cancelled');
    const request = new Preparation();
    request.base = this.context.filesDir;
    this.startupStage = 'profile_read';
    const stored = await loadSessionProfile(request.base);
    // The VPN runtime needs routes, not the user's local place coordinates.
    request.profile = bridge.document(stored.profile, 'runtime_profile', '', 0);
    request.selection = stored.selection;
    this.scenes.version = stored.version;
    await seedRules(this.context, request.profile, request.base);
    if (this.closed || this.intent?.current() !== this.session) throw new Error('session cancelled');
    this.startupStage = 'core_create';
    this.handle = createCore();
    this.startupStage = 'network_snapshot';
    const net = refresh(this.handle);
    request.dns = net.dns;
    request.netId = net.netId;
    this.startupStage = 'profile_prepare';
    const tunnel = JSON.parse(await bridge.prepare(this.handle, JSON.stringify(request))) as Tunnel;
    if (this.closed) return;
    if (this.intent?.current() !== this.session) throw new Error('session cancelled');
    const routes = tunnel.routes.map(route);
    this.startupStage = 'tun_create';
    const fd = await vpn.create({
      addresses: tunnel.addresses.map(link), routes, dnsAddresses: tunnel.dns, mtu: tunnel.mtu,
      isIPv4Accepted: routes.some(r => r.destination.address.family === Family.IPv4),
      isIPv6Accepted: routes.some(r => r.destination.address.family === Family.IPv6)
    });
    if (this.closed) {
      await vpn.destroy();
      return;
    }
    // Creation is asynchronous. Re-sample before handing the TUN to the core.
    if (this.intent?.current() !== this.session) throw new Error('session cancelled');
    this.sample();
    this.startupStage = 'engine_start';
    await bridge.start(this.handle, fd);
    if (this.closed) return;
    if (this.intent?.current() !== this.session) throw new Error('session cancelled');
    this.startupStage = 'network_listener';
    this.events.subscribe(event => this.reconcile(event), () => this.fail('network_listener'));
    this.tick = setInterval(() => this.reconcile('check'), 30000);
    this.reconcile('start');
  }

  private async close(retireReceipt: boolean = false): Promise<void> {
    if (this.closed) return;
    this.closed = true;
    try {
      // Only external destruction of the current session may trigger drop recovery.
      // Retire terminal failures before notifying the host about the exit.
      if (retireReceipt || this.intent?.current() !== this.session) this.intent?.retire(this.session);
    } catch {
      hilog.warn(0, 'XDialVPN', 'receipt cleanup failed');
    }
    this.changed();
    this.scenes.close();
    this.bus?.close();
    ++this.generation;
    clearTimeout(this.timer);
    clearInterval(this.tick);
    try {
      this.events.stop();
    } catch {
      hilog.warn(0, 'XDialVPN', 'listener cleanup failed');
    }
    const id = this.handle;
    this.handle = 0;
    try {
      if (id) {
        try {
          record(this.context.filesDir, 'stop', id);
        } finally {
          // The core must stop reading the TUN before the system destroys it.
          await bridge.release(id);
        }
      }
    } finally {
      try {
        await this.vpn?.destroy();
        hilog.info(LOG_DOMAIN, LOG_TAG, 'destroyed');
      } catch {
        hilog.error(LOG_DOMAIN, LOG_TAG, 'destroy failed');
      }
    }
  }

  onDestroy(): void {
    this.close().catch(() => hilog.error(LOG_DOMAIN, LOG_TAG, 'release failed'));
  }
}
