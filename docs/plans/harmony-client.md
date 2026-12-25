# HarmonyOS 原生接入方案

[RFC #154](https://github.com/xindong/XDial/issues/154) 的首版目标是在 arm64 手机上导入本地 Profile，手动切换场景，让其他应用按规则使用 Direct 或 Shadowsocks。

下图描述[鸿蒙分支的客户端设计](https://github.com/Jchen-oss/XDial/tree/2a8a3047e168b62d65c51ab7e8f2dd07a100eedf/harmony)。主仓库通过[共享核心检查](#共享核心检查)验证其中的部分依赖。客户端构建和真机验收范围见[验证摘要](../verification/harmony-checkpoint.md)。

## 连接架构

虚线表示控制与状态交互，实线表示流量路径。

```mermaid
flowchart TB
    UI["ArkUI 主应用"] -.->|用户操作| VPN["VPN 扩展"]
    VPN -.->|会话快照| UI
    VPN -.->|Node-API / C ABI| Go["Go 适配层与共享核心"]
    Go -.->|编译配置、管理引擎| Box["sing-box"]
    VPN -.->|创建与销毁| TUN["系统 TUN"]
    Apps["其他应用"] <--> TUN <--> Box
    Box <--> Line["Direct / Shadowsocks"]
```

主应用负责导入配置、用 HUKS 保护凭据和展示状态。扩展负责系统 VPN、出站套接字绑定和网络事件。
Go 核心根据活动 Scenario 编译配置并协调恢复。sing-box 决定 DNS、路由和转发，已知目标先选 Line，再经该线路解析和连接。

| 事件 | 处理方式 |
|---|---|
| 切换网络 | 扩展保留系统 TUN，引擎使用描述符副本。根据新网络事实重启引擎，旧 TCP 流可能中断。 |
| 切换场景 | 旧引擎继续转发，候选就绪后再切换。准备失败保留原场景，提交后保存失败则独立重试。 |
| 主应用重开 | 查询扩展快照。扩展已退出时按用户意图恢复，主动断开后取消待执行的重试。 |

## 构建隔离

鸿蒙客户端使用 OHOS Clang 和 Go 的 `android/arm64` 目标构建动态库，通过 `harmony` 标签、独立 Go 工作区和输出目录隔离依赖。主仓库的检查脚本将 [sing-tun 和 gVisor 补丁](../../patches/harmony/)应用到临时副本，不修改根模块依赖或其他平台的构建参数。
[OHOS 构建脚本](../../harmony/README.md)复用同一补丁流程生成动态库，并对照构建前后的 Android 产物。
Node-API 桥接、VPN 扩展和 Debug HAP 也在 `harmony/` 下，按同一流程构建。

系统 TUN 有两处独立的权限限制。

- **读取接口名**　鸿蒙宿主复制系统 VPN 提供的描述符，用副本打开 TUN。读取接口名返回 `EACCES` 时允许继续，不猜测接口名。
- **探测描述符类型**　宿主在系统 TUN 副本上设置 `KnownPacketDevice`，sing-tun 将标记传给 gVisor。仅当标记为真且 `Fstat` 返回 `EACCES` 时，gVisor 才将该描述符视为非套接字。探测成功时保留原判断，其他错误仍返回给调用方。

## 共享核心检查

CI 的 Go 任务运行 `make test-harmony-core`，无需鸿蒙 SDK 或设备。[检查脚本](../../scripts/check-harmony-core.sh)覆盖以下内容。

- 在宿主机上编译[接口契约](../../core/libbox/harmony_contract_test.go)，检查网络事实、套接字保护、TUN 打开回调、配置准备、会话启停、流量统计和恢复接口，以及 Profile 解析、校验、连接计划和手动场景提案。
- 向 gVisor 补丁中的探测函数注入模拟的 `Fstat` 结果，验证标记、错误处理和套接字识别。
- 使用鸿蒙构建标签和补丁运行 config、mobile、recovery、libbox 及 harmony/tests/device 的完整测试。覆盖配置编译、自动选择到候选撤销、网络恢复、共享数据入口和 TUN 描述符所有权。随后以 `CGO_ENABLED=0` 交叉编译 `android/arm64` 的 `core/libbox`。

场景切换契约覆盖候选就绪、提交、中止和旧连接退役。鸿蒙复用共享的 PrepareAndroidSwitch，候选准备、真机权限和完整流量路径由客户端验收。鸿蒙宿主的系统隧道 MTU 跟随编译结果，与候选一致。检查不编译鸿蒙桥接层、OHOS 动态库或 HAP。

## 共享入口的行为

[#171](https://github.com/xindong/XDial/pull/171) 已合入 main。共享核心检查复用其回归测试。

- **场景切换**　候选的 TUN 设置必须与已建立的入口一致。MTU 不一致时拒绝候选，原连接继续运行。
- **停止与退役**　sing-tun 关闭连接时唤醒未完成的 TCP 握手，避免等待对端的最终 ACK。测试覆盖直接停止、切换后停止和退役旧连接。
