import bridge from 'libxdialbridge.so';
import { fileIo } from '@kit.CoreFileKit';
import { hilog } from '@kit.PerformanceAnalysisKit';

// Acceptance only. No network identifiers, destinations, payloads or secrets.
export function record(dir: string, event: string, handle: number = 0, phase: string = '',
  epoch: number = 0, network: string = ''): void {
  try {
    const state = phase ? ' ' + phase + ' #' + epoch + ' ' + network : '';
    const message = event + state + (handle ? ' ' + bridge.traffic(handle) : '');
    const file = fileIo.openSync(dir + '/recovery07.log',
      fileIo.OpenMode.CREATE | fileIo.OpenMode.WRITE_ONLY | fileIo.OpenMode.APPEND);
    try {
      fileIo.writeSync(file.fd, Date.now().toString() + ' ' + message + '\n');
    } finally {
      fileIo.closeSync(file);
    }
  } catch {
    hilog.warn(0, 'XDialVPN', 'cannot append acceptance record');
  }
}
