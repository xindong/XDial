import { hilog } from '@kit.PerformanceAnalysisKit';

// The acceptance build replaces this module to collect numeric traffic totals.
// Production never reads the bridge or formats arbitrary strings for logging.
export function record(_dir: string, event: string, _handle: number = 0, phase: string = '',
  epoch: number = 0, _network: string = ''): void {
  const failure = /^failed (session|vpn_create|process_protection|profile_read|core_create|network_snapshot|profile_prepare|tun_create|engine_start|network_listener|recovery|cancelled)( (huks_decrypt|cancelled|network_bind|profile_prepare|exit_readiness|engine_start|engine_stop))?$/;
  if (event === 'failed' || event === 'stop' || failure.test(event)) {
    hilog.info(0, 'XDialVPN', '%{public}s', event);
    return;
  }
  const phases = ['connecting', 'connected', 'waiting_network', 'backoff', 'closing', 'failed'];
  if (!phases.includes(phase) || !Number.isSafeInteger(epoch) || epoch < 0) return;
  hilog.info(0, 'XDialVPN', 'state %{public}s #%{public}d', phase, epoch);
}
