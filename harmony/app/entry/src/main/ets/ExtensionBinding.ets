// The public service binding contract does not
// guarantee VPN support. Never use this channel to start or control a tunnel.
import { deviceInfo } from '@kit.BasicServicesKit';
import { hilog } from '@kit.PerformanceAnalysisKit';
import { bundleManager, common, Want } from '@kit.AbilityKit';
import { rpc } from '@kit.IPCKit';

export const BIND_ONLY_PARAM: string = 'bindOnly';

// Set false to restore Debug-only binding without changing tunnel recovery.
const RELEASE_BINDING_ENABLED: boolean = true;

export class ExtensionBinding {
  private ctx?: common.UIAbilityContext;
  private attempted: string = '';
  private revision: number = 0;
  private id: number = -1;
  private timeout: number = -1;

  private disconnected?: (session: string) => void;

  constructor(ctx?: common.UIAbilityContext, disconnected?: (session: string) => void) {
    this.disconnected = disconnected;
    if (!ctx) return;
    if (ctx.applicationInfo.debug || (RELEASE_BINDING_ENABLED && deviceInfo.sdkApiVersion === 26)) {
      this.ctx = ctx;
    }
  }

  // One attempt per confirmed session. An old reply must not wake a dead VPN.
  attach(session: string, sentAt: number): void {
    const ctx = this.ctx;
    const age = Date.now() - sentAt;
    if (!ctx || !session || this.attempted === session || sentAt <= 0 || age < 0 || age > 2000) return;
    this.release();
    this.attempted = session;
    const revision = ++this.revision;
    let bound = false;
    const options: common.ConnectOptions = {
      onConnect: (_element: bundleManager.ElementName, remote: rpc.IRemoteObject): void => {
        if (revision !== this.revision) return;
        if (!remote) {
          this.release();
          return;
        }
        bound = true;
        clearTimeout(this.timeout);
        hilog.info(0, 'XDialSession', 'VPN extension bound');
      },
      onDisconnect: (_element: bundleManager.ElementName): void => {
        if (revision !== this.revision) return;
        this.id = -1;
        this.release();
        if (bound) this.disconnected?.(session);
      },
      onFailed: (code: number): void => {
        if (revision !== this.revision) return;
        hilog.warn(0, 'XDialSession', 'VPN binding unavailable %{public}d', code);
        this.release();
      }
    };
    const parameters: Record<string, Object> = {};
    parameters[BIND_ONLY_PARAM] = true;
    parameters['generation'] = session;
    const want: Want = { bundleName: ctx.applicationInfo.name, abilityName: 'XDialVpnAbility', parameters: parameters };
    this.timeout = setTimeout(() => {
      if (revision !== this.revision) return;
      hilog.warn(0, 'XDialSession', 'VPN binding timed out');
      this.release();
    }, 3000);
    try {
      const id = ctx.connectServiceExtensionAbility(want, options);
      if (revision !== this.revision) {
        if (id >= 0) this.disconnect(id);
      } else if (id < 0) {
        this.release();
      } else {
        this.id = id;
      }
    } catch {
      if (revision === this.revision) this.release();
      hilog.warn(0, 'XDialSession', 'VPN binding unsupported');
    }
  }

  release(): void {
    ++this.revision;
    clearTimeout(this.timeout);
    const id = this.id;
    this.id = -1;
    if (id >= 0) this.disconnect(id);
  }

  private disconnect(id: number): void {
    try {
      this.ctx?.disconnectServiceExtensionAbility(id).catch((): void => {});
    } catch {
      // Either process may already have exited.
    }
  }
}
