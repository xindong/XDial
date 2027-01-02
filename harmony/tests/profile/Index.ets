import { fileIo as fs } from '@kit.CoreFileKit';
import { hilog } from '@kit.PerformanceAnalysisKit';
import { importProfile, loadProfile, loadSessionProfile, saveSelection } from '../Profile';
import { BusinessError } from '@kit.BasicServicesKit';

let stage = 'init';
const fixture = '{"lines":[{"id":"ss","type":"shadowsocks","enabled":true,"ss_server":"192.0.2.7",' +
  '"ss_port":18085,"ss_password":"fixture-only","ss_method":"aes-128-gcm"}],' +
  '"scenarios":[{"id":"split","default_line_id":"ss"}],"active_scenario_id":"split"}';

function write(path: string, data: string | ArrayBuffer): void {
  const file = fs.openSync(path, fs.OpenMode.CREATE | fs.OpenMode.WRITE_ONLY | fs.OpenMode.TRUNC);
  try { fs.writeSync(file.fd, data); } finally { fs.closeSync(file); }
}

async function check(dir: string): Promise<void> {
  fs.mkdirSync(dir);
  const source = dir + '/input';
  const path = dir + '/profile.v1.gcm';
  try {
    const full = fixture.padEnd(65536);
    write(source, full);
    stage = 'import';
    await importProfile(dir, source);
    stage = 'load';
    if (await loadProfile(dir) !== full) throw new Error('roundtrip');
    stage = 'selection';
    const version = (await loadSessionProfile(dir)).version;
    await saveSelection(dir, version, 1, () => true);
    await saveSelection(dir, version, 2, () => false);
    if ((await loadSessionProfile(dir)).selection !== 1) throw new Error('selection');
    stage = 'reject';
    for (const bad of [full + ' ', fixture.replace('fixture-only', ''), '{']) {
      write(source, bad);
      let rejected = false;
      try { await importProfile(dir, source); } catch { rejected = true; }
      if (!rejected || await loadProfile(dir) !== full) throw new Error('invalid replacement');
    }
    if ((await loadSessionProfile(dir)).selection !== 1) throw new Error('lost selection on failed import');
    write(source, full);
    stage = 'interrupted replacement';
    const choice = dir + '/scenario.v1.gcm';
    const staged = path + '.replace';
    const previous = choice + '.previous';
    write(staged, 'unfinished');
    fs.renameSync(choice, previous);
    if ((await loadSessionProfile(dir)).selection !== 1) throw new Error('pending choice lost');
    await importProfile(dir, source);
    if ((await loadSessionProfile(dir)).selection !== 0) throw new Error('pending choice reused');
    // A leftover after the commit must be ignored even when unreadable.
    write(previous, 'truncated');
    if (await loadProfile(dir) !== full) throw new Error('committed choice reused');
    stage = 'corrupt choice';
    write(dir + '/scenario.v1.gcm', 'truncated');
    let blocked = false;
    try { await loadSessionProfile(dir); } catch { blocked = true; }
    if (!blocked) throw new Error('corrupt choice must not silently switch routes');
    write(source, fixture);
    stage = 'import';
    await importProfile(dir, source);
    stage = 'load';
    if (await loadProfile(dir) !== fixture) throw new Error('replacement');
    if ((await loadSessionProfile(dir)).selection !== 0) throw new Error('stale selection');
    stage = 'cipher';
    const bytes = new Uint8Array(fs.statSync(path).size);
    const file = fs.openSync(path);
    try { fs.readSync(file.fd, bytes.buffer); } finally { fs.closeSync(file); }
    if (String.fromCharCode(...bytes).includes('fixture-only')) throw new Error('plaintext');
    stage = 'tamper';
    for (const index of [0, 12, bytes.length - 1]) {
      bytes[index] ^= 1;
      write(path, bytes.buffer);
      let rejected = false;
      try { await loadProfile(dir); } catch { rejected = true; }
      if (!rejected) throw new Error('tamper');
      bytes[index] ^= 1;
    }
  } finally {
    fs.rmdirSync(dir);
  }
}

@Entry
@Component
struct Index {
  @State status: string = 'Running';
  async aboutToAppear(): Promise<void> {
    try {
      await check(this.getUIContext().getHostContext()!.cacheDir + '/profile-test-' + Date.now());
      this.status = 'PROFILE_OK';
    } catch (err) {
      this.status = 'PROFILE_FAILED ' + stage + ' ' + (err as BusinessError).code;
    }
    hilog.info(0, 'XDialProfile', '%{public}s', this.status);
  }
  build() {
    Column() { Text(this.status) }
  }
}
