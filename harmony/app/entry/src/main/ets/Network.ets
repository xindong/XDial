import { bundleManager } from '@kit.AbilityKit';
import { deviceInfo } from '@kit.BasicServicesKit';
import { connection } from '@kit.NetworkKit';
import { hilog } from '@kit.PerformanceAnalysisKit';
import bridge from 'libxdialbridge.so';

const LOG_DOMAIN = 0x0000;
const LOG_TAG = 'XDialNetwork';

export function createCore(): number {
  let version = '';
  try {
    version = bundleManager.getBundleInfoForSelfSync(bundleManager.BundleFlag.GET_BUNDLE_INFO_DEFAULT).versionName;
  } catch {
    // Keep the platform and device type even if package metadata is unavailable.
  }
  return bridge.create(version, deviceInfo.osFullName, deviceInfo.deviceType);
}

class Link {
  mtu: number = 0;
  addresses: string[] = [];
}

export class Network {
  name: string = '';
  type: string = 'other';
  facts: Link = new Link();
  dns: string[] = [];
  index: number = 0;
  netId: number = 0;
  gateways: string = '';
  validated: boolean = false;
}

export function refresh(handle: number): Network {
  const s = new Network();
  if (!connection.hasDefaultNetSync()) {
    bridge.network(handle, '');
    return s;
  }
  const net = connection.getDefaultNetSync();
  const p = connection.getConnectionPropertiesSync(net);
  const caps = connection.getNetCapabilitiesSync(net);
  const types = caps.bearerTypes;
  s.validated = caps.networkCap?.includes(connection.NetCap.NET_CAPABILITY_VALIDATED) ?? false;
  s.netId = net.netId;
  s.name = p.interfaceName;
  if (types.includes(connection.NetBearType.BEARER_WIFI)) {
    s.type = 'wifi';
  } else if (types.includes(connection.NetBearType.BEARER_CELLULAR)) {
    s.type = 'cellular';
  } else if (types.includes(connection.NetBearType.BEARER_ETHERNET)) {
    s.type = 'ethernet';
  }
  s.facts.mtu = p.mtu;
  s.facts.addresses = p.linkAddresses.map(a => a.address.address.split('%')[0] + '/' + a.prefixLength);
  s.dns = p.dnses.map(d => d.address);
  s.index = bridge.network(handle, JSON.stringify(s));
  // Only for local scenario identity. Keep it outside the core snapshot.
  s.gateways = p.routes.filter(route => route.isDefaultRoute && route.hasGateway)
    .map(route => route.gateway.address).sort().join(',');
  return s;
}

// A notification is only a reason to sample. Its payload may belong to a
// network that is no longer the system default.
export class NetworkEvents {
  private listener = connection.createNetConnection();
  private registered: boolean = false;
  private closed: boolean = false;

  subscribe(read: (event: string) => void, fail: (message: string) => void): void {
    this.listener.on('netAvailable', () => read('available'));
    this.listener.on('netLost', () => read('lost'));
    this.listener.on('netCapabilitiesChange', () => read('capabilities'));
    this.listener.on('netConnectionPropertiesChange', () => read('properties'));
    this.listener.register(err => {
      if (err) {
        if (!this.closed) {
          this.stop();
          fail(err.message);
        }
        return;
      }
      this.registered = true;
      if (this.closed) {
        this.unregister();
        return;
      }
      read('initial');
    });
  }

  private unregister(): void {
    this.listener.unregister(() => {});
    this.registered = false;
  }

  stop(): void {
    this.closed = true;
    if (this.registered) this.unregister();
  }
}

export class Monitor {
  private events: NetworkEvents = new NetworkEvents();
  private handle: number = 0;

  start(update: (event: string, net: Network) => void, fail: (message: string) => void): void {
    this.handle = createCore();
    try {
      this.events.subscribe(event => {
        if (!this.handle) return;
        try {
          update(event, refresh(this.handle));
        } catch (e) {
          bridge.network(this.handle, '');
          fail(String(e));
        }
      }, message => {
        this.stop();
        fail(message);
      });
    } catch (e) {
      this.stop();
      fail(String(e));
    }
  }

  stop(): void {
    const id = this.handle;
    this.handle = 0;
    try {
      this.events.stop();
    } finally {
      if (id) bridge.release(id).catch(() => hilog.error(LOG_DOMAIN, LOG_TAG, 'release failed'));
    }
  }
}
