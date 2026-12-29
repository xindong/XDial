import { taskpool } from '@kit.ArkTS';
import bridge from 'libxdialbridge.so';
import { Monitor, createCore, Network, refresh } from '../Network';

@Concurrent
function verify(snapshot: string): string {
  bridge.verify(snapshot);
  return 'Direct · DNS/UDP · TCP/HTTPS 200';
}

async function lifecycle(): Promise<void> {
  for (let i = 0; i < 80; ++i) {
    const handle = createCore();
    let invalid = false;
    try {
      bridge.network(handle, '{');
    } catch {
      invalid = true;
    } finally {
      await bridge.release(handle);
    }
    let stale = false;
    try {
      await bridge.release(handle);
    } catch {
      stale = true;
    }
    if (!invalid || !stale) throw new Error('invalid input or stale handle accepted');
  }
}

const DIRECT_PROFILE = '{"lines":[{"id":"direct","type":"direct","enabled":true}],' +
  '"scenarios":[{"id":"d","default_line_id":"direct"}],"active_scenario_id":"d"}';

class Preparation {
  profile: string = DIRECT_PROFILE;
  dns: string[] = [];
  netId: number = 0;
  base: string = '';
}

class Tunnel {
  mtu: number = 0;
  addresses: string[] = [];
  routes: string[] = [];
  dns: string[] = [];
}

// Exercise the asynchronous prepare used by the VPN extension, without
// creating a tunnel: TUN parameters, one prepare per handle, and release
// racing a prepare on the real worker pool. Which side wins depends on
// scheduling; the native unit tests pin release during prepare and start.
async function preparation(base: string): Promise<string> {
  const request = new Preparation();
  request.base = base;
  let tunnel = new Tunnel();
  const id = createCore();
  try {
    const net = refresh(id);
    request.dns = net.dns;
    request.netId = net.netId;
    tunnel = JSON.parse(await bridge.prepare(id, JSON.stringify(request))) as Tunnel;
    if (!(tunnel.mtu > 0) || !tunnel.addresses.length || !tunnel.routes.length || !tunnel.dns.length) {
      throw new Error('unexpected TUN ' + JSON.stringify(tunnel));
    }
    let repeated = false;
    try {
      await bridge.prepare(id, JSON.stringify(request));
    } catch {
      repeated = true;
    }
    if (!repeated) throw new Error('prepared twice');
  } finally {
    await bridge.release(id);
  }
  const raced = createCore();
  refresh(raced);
  const pending = bridge.prepare(raced, JSON.stringify(request));
  await bridge.release(raced);
  let gone = false;
  try {
    bridge.traffic(raced);
  } catch {
    gone = true;
  }
  if (!gone) throw new Error('released handle kept its core');
  // Three valid outcomes depending on when the worker runs: not started
  // (invalid handle), running (released), or already finished.
  let race = '释放前已完成';
  try {
    await pending;
  } catch (e) {
    const message = String(e);
    if (message.includes('released')) {
      race = '准备中释放，已拒绝';
    } else if (message.includes('invalid VPN handle')) {
      race = '开始前释放，已拒绝';
    } else {
      throw new Error('unexpected race result ' + message);
    }
  }
  return '异步准备 · TUN ' + tunnel.addresses.join(' ') + ' · 路由 ' + tunnel.routes.join(' ') +
    ' · DNS ' + tunnel.dns.join(' ') + ' · MTU ' + tunnel.mtu + ' · ' + race;
}

@Entry
@Component
struct Index {
  private monitor: Monitor = new Monitor();
  private visible: boolean = true;
  private generation: number = 0;
  @State net: Network = new Network();
  @State history: string = '';
  @State busy: boolean = false;

  private record(line: string): void {
    this.history = (new Date().toLocaleTimeString() + ' ' + line + '\n' + this.history).slice(0, 6000);
  }

  aboutToAppear(): void {
    lifecycle().then(() => {
      this.record('80 次创建、异常返回和释放通过');
      if (!this.visible) return;
      this.monitor.start((event, net) => {
        if (JSON.stringify(this.net) !== JSON.stringify(net)) this.generation++;
        this.net = net;
        this.record(event + ' ' + (net.index ? net.type + ' ' + net.name + '#' + net.index : '离线'));
      }, message => {
        this.generation++;
        this.net = new Network();
        this.record(message);
      });
    }).catch((e: Error) => this.record(String(e)));
  }

  aboutToDisappear(): void {
    this.visible = false;
    this.monitor.stop();
  }

  private async run(): Promise<void> {
    const generation = this.generation;
    const snapshot = JSON.stringify(this.net);
    this.busy = true;
    try {
      const result = await taskpool.execute(verify, snapshot) as string;
      const id = createCore();
      try {
        const current = refresh(id);
        if (generation !== this.generation || JSON.stringify(current) !== snapshot) {
          this.record('网络已变化，请重测');
        } else {
          this.record(current.type + ' ' + result);
          this.record(await preparation(this.getUIContext().getHostContext()!.filesDir));
        }
      } finally {
        await bridge.release(id);
      }
    } catch (e) {
      this.record(String(e));
    } finally {
      this.busy = false;
    }
  }

  build() {
    Column({ space: 12 }) {
      Text('XDial · 真机验收').fontSize(24)
      Text(this.net.type + ' · MTU ' + this.net.facts.mtu + ' · DNS ' + this.net.dns.join(', '))
      Text(this.net.facts.addresses.join(', '))
      Button(this.busy ? '检测中' : '验证 Direct').enabled(!this.busy && this.net.index > 0)
        .onClick(() => { this.run(); })
      Scroll() {
        Text(this.history).width('100%').fontSize(14).copyOption(CopyOptions.LocalDevice)
      }.layoutWeight(1)
    }.width('100%').height('100%').padding(28)
  }
}
