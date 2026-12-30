// The Harmony data-use notice. It follows the iOS structure but only states what
// this build does.
export class NoticeSection {
  title: string = '';
  points: string[] = [];
}

export function dataUseIntro(en: boolean): string {
  return en ?
    'XDial sets up a VPN on this device and sends each connection either directly or through a line you configure, according to your scenarios. Here is what it contacts and what stays on the device.' :
    'XDial 在这台设备上建立 VPN，按你的场景把每个连接送到直连，或者你配置的线路。下面说明它会访问哪些服务、哪些数据只留在设备上。';
}

export function dataUseSections(en: boolean): NoticeSection[] {
  const t = (zh: string, english: string): string => en ? english : zh;
  return [
    {
      title: t('自动场景', 'Automatic scenarios'),
      points: [
        t('开启自动后，Wi-Fi 名称只在本机匹配。地点和 Wi-Fi 均未匹配时，如有地区条件，才会向 Cloudflare 查询出口地区，必要时请求 Apple。服务会看到你的 IP 地址。',
          'Wi-Fi names are matched locally. With region rules and no matching place or Wi-Fi, XDial checks your region with Cloudflare and, if needed, Apple. These services see your IP address.'),
        t('地点随配置加密保存在本机，不随配置导出。地点场景默认关闭。开启后，VPN 连接且自动选择开启时会按附近地点优先切换。后台定位需单独授权。',
          'Places are encrypted locally and excluded from exports. Location scenarios are off by default. When enabled, nearby places take priority while connected with Auto on. Background location requires separate permission.')
      ]
    },
    {
      title: t('XDial 客户端不收集你的数据', 'The XDial client does not collect your data'),
      points: [
        t('鸿蒙版 XDial 里没有广告、分析、崩溃收集或追踪 SDK，也不会把你的使用情况、浏览内容或访问记录发给 XDial 的开发者。',
          'The HarmonyOS version of XDial contains no advertising, analytics, crash-reporting or tracking SDK, and does not send your usage, browsing or visit history to XDial\'s developers.')
      ]
    },
    {
      title: t('连接通知', 'Connection alerts'),
      points: [
        t('通知默认关闭，在本机产生。', 'Notifications are off by default and created on the device.'),
        t('断线、重连和场景切换通知仅显示状态，不包含账号、场景名或出口地址。',
          'Connection and scenario alerts show only status, without account names, scenario names or exit addresses.')
      ]
    },
    {
      title: t('流量去向', 'Where your traffic goes'),
      points: [
        t('网络流量按你的配置直接发往目标网站，或发往所选线路的服务器。',
          'Traffic goes straight to its destination or to the server of the line you use, according to your configuration.'),
        t('企业 VPN 账号可以加密保存在本机。连接时，企业网关会验证账号并按公司政策处理经该线路转发的流量。',
          'Enterprise VPN accounts can be stored encrypted on this device. The company gateway authenticates your account and handles traffic under company policy.'),
        t('其他线路的服务器由你或你的服务提供方运营，如何处理数据以他们的政策为准。',
          'Servers of other lines are run by you or your provider, whose own policies govern how they handle data.')
      ]
    },
    {
      title: t('自动访问的服务', 'Services XDial contacts'),
      points: [
        t('域名解析：连接期间，域名查询按配置发往当前网络的 DNS、公共 DNS 或企业 VPN 提供的 DNS。',
          'Name resolution: while connected, DNS queries go to the current network\'s DNS, a public DNS or the DNS your company VPN provides, according to your configuration.'),
        t('规则文件：企业版自带一份规则文件，供首次连接使用。配置引用的规则文件在缺少缓存时下载，连接后发现缓存超过一天会更新；也可以在设置中导入离线规则文件。规则地址由你或你的服务提供方给出，地址里带的令牌会随请求发给该地址的服务方。',
          'Rule files: the enterprise edition includes a copy for the first connection. Rule files your configuration refers to are downloaded when no cached copy exists and updated after connecting when the copy is more than a day old; you can also import offline rule files in Settings. These addresses come from you or your provider; any token in an address is sent to the service at that address.'),
        t('这些服务会看到你的 IP 地址。DNS 查询只含要访问的域名，不含你的账号、密码或配置内容。',
          'These services see your IP address. DNS queries carry only the names being looked up, not your account, password or configuration.')
      ]
    },
    {
      title: t('后台连接', 'Background connection'),
      points: [
        t('连接期间，XDial 会申请后台运行，并在系统实况窗显示连接状态和累计上传、下载流量。系统可能因长时间空闲暂停任务。',
          'While connected, XDial requests a background task and displays connection status and total traffic in a live view. The system may suspend the task after prolonged inactivity.')
      ]
    },
    {
      title: t('数据存储', 'Storage'),
      points: [
        t('配置保存在本机，并用系统密钥库加密；XDial 不会把配置、VPN 账号或密码同步到云端。',
          'Your configuration is stored on this device, encrypted with the system keystore. XDial does not sync your configuration, VPN accounts or passwords to the cloud.'),
        t('导出的配置文件保留服务器地址和规则内容。请只与信任的人共享。文件不含账号、密码、Wi-Fi 名称或远程规则地址。',
          'Exports retain server addresses and rules. Share only with people you trust. Accounts, passwords, Wi-Fi names and remote rule URLs are omitted.'),
        t('连接日志和诊断信息保存在本机，只有你主动分享时才会离开设备。',
          'Connection logs and diagnostics stay on the device and leave it only when you share them.')
      ]
    }
  ];
}
