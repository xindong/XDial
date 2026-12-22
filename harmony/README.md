# HarmonyOS 客户端

用 OHOS Clang 和 Go 的 `android/arm64` 目标构建共享核心的动态库，经 Node-API 桥接到 ArkTS 主应用和 VPN 扩展。支持系统 VPN、Direct、Shadowsocks、公司 VPN（AnyConnect）、会话恢复和手动场景切换。首页展示会话、速率、场景与脱敏诊断。

## 环境

macOS arm64，安装以下工具，可用 `OHOS_SDK`、`ANDROID_NDK_HOME` 和 `DEVECO`（指向 `DevEco-Studio.app/Contents`）指定路径。

| 工具 | 版本 | 用途 |
|---|---|---|
| Go | [go.mod](../go.mod) 指定的版本 | 依赖准备、鸿蒙动态库和 Android 对照 |
| OpenHarmony SDK（DevEco Studio） | 26.0.1 | OHOS Clang、`hdc`、hvigor、Node |
| Android NDK | 27.1.12297006 | 提供 `jni.h` 和 Android 对照编译器 |

脚本通过 `GOTOOLCHAIN` 使用 `go.mod` 指定的版本。无法取得该版本或 SDK 版本不符时，脚本在编译前失败。

## 目录

| 路径 | 内容 |
|---|---|
| `native/` | Go 适配层：实例句柄、网络事实、VPN 准备与启动、系统 TUN 打开回调；Android log ABI 的静默 shim |
| `bridge/` | Node-API 模块 `libxdialbridge.so`，只做参数校验和 C ABI 转发；`prepare`、`start`、`recover`、`selectScenario` 和 `release` 在工作线程执行并返回 Promise |
| `app/` | ArkTS 主应用与 `XDialVpnAbility` 扩展 |
| `scripts/` | 动态库、HAP 构建和宿主 / 模拟器检查 |
| `tests/` | 验收入口和测试服务，不进入普通包 |

## 构建与检查

- `bash harmony/scripts/build-core.sh [check|app|device|egress|recovery]`：经 `prepare-patched-go-mod.sh --harmony` 在 `build/harmony/compat.XXXXXX` 临时工作区应用[鸿蒙依赖补丁](../patches/harmony/)。`check`（默认）生成 `build/harmony/libcheck.so`，其他模式生成对应 HAP 用的 `libxdialcore.so`。根模块依赖和其他平台的构建参数不变。
- `bash harmony/scripts/check-host.sh`：Apple Silicon 宿主检查，不需要设备、网络或签名。运行适配层和验收探针的单元测试，覆盖双出口编译和本机 DNS / HTTPS 的 Direct 回环；再用 DevEco 自带的 Node 加载桥接模块，检查句柄和错误返回。
- `bash harmony/scripts/check-compat.sh <hdc 目标>`：在 arm64 模拟器上验证，不需要真机。依次执行以下步骤。
  1. 运行宿主上的 config、mobile、libbox 筛选测试。
  2. 按 `scripts/build-android-core.sh` 的 API 级别和构建标签，构建 Android arm64 的 libbox 测试程序作为对照。
  3. 构建鸿蒙动态库，推送到目标设备。加载器在 4 个原生线程中各执行 20 次实例创建、状态检查和停止，输出 `XDIAL_CHECK_OK`。
  4. 再次构建 Android 对照程序，要求与第 2 步逐字节一致。
- `bash harmony/scripts/build-hap.sh [app|enterprise|profile|device|egress|recovery]`：构建 Debug HAP，包名 `com.xd.xdial.debug`，production 产品沿用 `com.xd.xdial`。脚本检查包名、桥接依赖和导出符号；只有 `device` 包含验收入口，只有 `egress` 包含 DNS 追踪。

CI 的 `make test-harmony-core` 只检查共享核心，不编译本目录。修改共享编译器后需在本机运行 `check-host.sh`。

## 签名与安装

本地调试签名需匹配包名和目标设备。在 DevEco 中为 `harmony/app` 配置，签名文件放在忽略的 `.sign/` 下，不要提交 DevEco 写入 `build-profile.json5` 的个人 `signingConfigs`。没有签名时只能构建 unsigned HAP。

```sh
hdc list targets -v
hdc -t "$target" install -r harmony/app/entry/build/default/outputs/default/entry-default-signed.hap
hdc -t "$target" shell aa start -b com.xd.xdial.debug -a EntryAbility
```

`device` 和 `egress` 包分别在 `build/harmony/device/app/` 和 `build/harmony/egress-test/app/` 下独立组装，输出相对目录同上。`recovery` 包在 `build/harmony/recovery/app/` 下组装。这些 Debug 包使用同一包名，会相互覆盖。验收结束后覆盖安装对应渠道的候选包。

## 原生桥接验收

安装 `device` 包。启动时页面完成 80 次创建、错误返回和释放检查。点「验证 Direct」：经临时本机 SOCKS5 入站到 sing-box Direct，通过系统 DNS 发 UDP 查询，再对返回地址建立 TCP 连接，验证 example.com 的 TLS 证书和 HTTP 200。只测 IPv4 目标，切网期间的结果作废。随后检查异步准备：返回的 TUN 地址、路由、DNS 和 MTU 均由编译结果推导，同一句柄不能重复准备，准备途中释放句柄时 Promise 以「已释放」拒绝。不创建隧道。

真机上分别在 Wi-Fi 和蜂窝验证，对照系统默认接口、索引、地址、MTU 和 DNS；关闭全部网络后核对 lost 事件和离线状态，恢复后再次验证转发。

## 系统 VPN 与 Direct

需要真机：模拟器没有系统 VPN 授权组件，`startVpnExtensionAbility` 不会弹出授权。应用最低系统版本为 API 22，扩展用到该版本起提供的进程保护能力。普通包首次使用时从首页选择 Profile 文件。导入会先校验内容，成功后以 HUKS 加密保存。上限为 64 KiB，导入失败保留原配置。第 5 期验收用明文文件不再读取。

1. 记录默认网络和已有 VPN。点连接后取消授权，确认没有新增 `vpn-tun`。再次连接并允许。
2. 用 `hdc -t "$target" shell hilog -T XDialVPN -z 20` 核对启动结果，用 `hdc -t "$target" shell ifconfig vpn-tun` 核对地址、MTU 与编译出的 TUN 入站一致，以及收发计数。
3. 在其他应用打开新网址，对照收发计数。断开后检查核心流量增量、接口消失、另一个新网址可用。重复连接与断开。
4. 仅在独立验收副本中把准备参数 `netId` 改成与实际网络不同的正数，确认绑定报错且未创建隧道，再覆盖安装原始包。不要在业务设备上注入故障。

扩展先保护进程并采集默认网络，再经共享核心准备配置（系统 DNS 中不是地址的项由适配层滤掉，例如模拟器上报的 `*`）并验证套接字绑定，最后才创建隧道。系统隧道的参数全部由适配层从编译出的 TUN 入站推导，宿主不写任何地址或 MTU：地址和 MTU 原样使用，每个地址族一条默认路由，DNS 取 IPv4 隧道地址的下一个地址（与引擎 DNS 接管和 sing-box libbox 的约定相同），由引擎按协议接管。MTU 与 Android 一样跟随编译器，同一 Profile 后续编译的候选设置不变。TLS 使用 Go 默认查找到的系统根证书，不指定证书目录。准备、启动和释放在 Node-API 工作线程上运行，扩展的 ArkTS 线程仍能处理销毁。断开时先等核心停止，再销毁系统隧道。准备或启动途中释放句柄时，释放会等该调用结束才返回：调用以「已释放」返回，已启动的引擎会再次停止，句柄释放后不再打开系统隧道的描述符。系统保留原始描述符，适配层为 sing-tun 复制一份。仅系统 VPN 提供的设备允许读取接口名返回 `EACCES`，gVisor 只对标记明确且 `Fstat` 返回 `EACCES` 的描述符按非套接字处理。

## Direct 与 Shadowsocks 双出口

沿用上一节的安装和授权步骤。验收只用临时配置，支持 Direct、Shadowsocks 和手动规则，配置含明文测试密钥，请使用独立测试设备。在同一 Wi-Fi 下设置 `lan` 为 Mac 的局域网 IPv4 地址，启动只允许测试目的地的服务，服务运行 15 分钟，退出时删除临时配置。

```sh
GOTOOLCHAIN="go$(awk '$1 == "go" { print $2; exit }' go.mod)" GOWORK="$PWD/build/patched-go/xdial.work" \
    go build -tags harmony,http2legacy -o build/harmony/egress ./harmony/tests/egress
build/harmony/egress "$lan" build/harmony/split.json
```

将临时的 `build/harmony/split.json` 传到测试设备，通过文件选择器导入并连接。

- 用系统浏览器打开 `http://<lan>:18086/probe` 和 `http://192.0.2.6:18086/probe`，后者只有测试代理会转到同一接收端。核对 TCP 对端分别为手机和 Mac，页面上两个 WebRTC 连接的 STUN 探测均成功，代理端记录解密后的 TCP 和 UDP 目标。
- DNS 核验安装 `egress` 包。访问 `http://xdial-trace-<新编号>.example.org/` 和 `http://xdial-trace-<新编号>.example.net/`，取回日志，核对 org 经系统 DNS（传输 `xdial-underlay`）、net 经 HTTPS 且代理端出现 `1.1.1.1:443`。返回码 -1 表示交换失败。

```sh
hdc -t "$target" file recv -b com.xd.xdial.debug /data/storage/el2/base/haps/entry/files/xdial-trace.log build/harmony/dns.log
```

把临时副本中的 `ss_port` 改为未监听端口，重新导入并重连。更换编号，确认 net 失败且未改走 UDP，org 仍可解析。最后断开、停止服务、覆盖安装普通包，并用无密钥的 Direct Profile 覆盖设备上的配置。

## 会话、恢复与手动场景

主应用先写入连接意图，扩展确认连接后写入该次会话的回执。主应用回到前台时按会话和请求编号核对快照。只有已确认连接、仍有连接意图且进程查询确认扩展已退出时，才尝试重建一次。主动断开先移走连接意图，待系统确认扩展退出。查询超时保留待确认状态。

扩展持有系统 TUN。网络事件触发重新采样，Go 的 `ConnectionController` 决定等待、重试或重启引擎。恢复时检查地址、路由、DNS 与 MTU，切换场景时复用共享核心对完整 TUN 模板的比较。候选就绪前原引擎继续转发。成功后将配置版本与场景序号另行加密并原子写入，失败每 5 秒重试保存。更换配置后原选择不生效。

1. 安装 `recovery` 包，用上面的双出口配置连接。依次切换 Wi-Fi、蜂窝、离线和重新联网，检查同一系统 TUN、页面状态及新请求。验收包额外写入 `files/recovery07.log`，只记录时间、事件、连接阶段、网络类型和流量计数。
2. 回到前台并重开主应用，确认存活的扩展没有被重复启动。在专用测试机上模拟扩展异常退出，核对回前台重建。主动断开后再切网、重开应用，确认没有新隧道。
3. 在同一 Wi-Fi 下从 `split` 切换到 `plain`，用新的探测请求确认测试中继不再接收目标流量。切回 `split` 后核对 TCP、UDP 与 DNS 出口。保存完成后断开重连，核对选择与出口。
4. 对照 `check-host.sh` 中的故障测试，核对候选失败时原场景仍生效、保存重试不重复提交、断开后迟到的回调不再启动引擎。真实设备上的故障注入仅在独立验收副本中执行。

结果见[验证摘要](../docs/verification/harmony-checkpoint.md)。

## 企业包和加密配置验收

- 运行 `bash harmony/scripts/build-hap.sh enterprise`。环境变量 `XDIAL_PRIVATE_CONFIG_DIR` 指向经授权的私有目录，内含移动端 `Seed.json`。可通过 `XDIAL_HARMONY_SIGN_CONFIG` 指向含 `signingConfigs` 的本地 JSON 文件。不要将预置、签名文件或企业构建目录上传至公共仓库或 CI 产物。
- 脚本在 `build/harmony/enterprise/app` 独立组装并核对包内预置。首次启动初始化企业配置，之后保留本机修改。普通配置与企业配置分文件存储。账号按线路保存，密码不回显。离线规则从文件选择器导入，单份上限 1 MiB，由共享核心校验。
- 连接后检查企业目标与公网对照目标、切换场景、Wi-Fi 与蜂窝互切、主动断开及覆盖安装。展开基础诊断检查网络类型、连接代次、场景序号和流量计数，分享面板不得带出账号、场景名称或目标地址。
- 运行 `bash harmony/scripts/build-hap.sh profile` 构建独立验收包。安装后启动，确认页面出现 `PROFILE_OK`。测试使用缓存目录和合成配置，覆盖边界大小、非法替换、场景版本隔离与密文篡改。
