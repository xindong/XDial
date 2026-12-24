import { fileIo } from '@kit.CoreFileKit';
import { i18n } from '@kit.LocalizationKit';

const LANGUAGE: string = 'pref-language';

// 'zh' or 'en'. Until the user picks one, follow the system language as iOS does.
export function readLanguage(dir: string): string {
  try {
    const stored = fileIo.readTextSync(dir + '/' + LANGUAGE).trim();
    if (stored === 'zh' || stored === 'en') return stored;
  } catch (e) {
    // Not chosen yet.
  }
  return systemLanguage();
}

function systemLanguage(): string {
  try {
    return i18n.System.getSystemLanguage().startsWith('zh') ? 'zh' : 'en';
  } catch (e) {
    return 'zh';
  }
}

const ENGLISH: Record<string, string> = {
  '连接超时，请检查 VPN 授权': 'Connection timed out. Check VPN permission.',
  'VPN 连接中断，正在等待恢复': 'VPN disconnected. Waiting to reconnect.',
  '未连接': 'Not connected',
  '已连接': 'Connected',
  '正在连接': 'Connecting',
  '正在核对会话': 'Checking session',
  '正在切换场景': 'Switching scenario',
  '正在保存场景': 'Saving scenario',
  '正在断开': 'Disconnecting',
  '正在重试': 'Retrying',
  '正在恢复连接': 'Reconnecting',
  '连接失败': 'Connection failed',
  '连接已中断，请手动重连': 'Connection lost. Tap to reconnect.',
  '连接已中断': 'Connection lost',
  '等待网络': 'Waiting for network',
  '会话状态待确认': 'Session unconfirmed',
  '断开请求失败': 'Disconnect failed',
  '无法核对会话': 'Could not verify the session',
  '未获得 VPN 授权或启动失败': 'VPN permission denied or connection failed',
  '暂无默认网络': 'No default network',
  '请先设置 VPN 账号': 'Set up your VPN account first',
  '轻点拨盘连接': 'Tap the dial to connect',
  '轻点拨盘取消': 'Tap the dial to cancel',
  '无法读取网络状态': 'Could not check network',
  '场景保存失败，请重试': 'Could not save scenario. Try again.',
  '无法读取偏好，请在设置中重新选择': 'Preferences unavailable. Check Settings.',
  '无法读取配置，请重新导入': 'Configuration unavailable. Import it again.',
  '切换失败，已保留原场景': 'Switch failed. Previous scenario retained.',
  '场景已切换，保存失败，将自动重试': 'Switched. Saving failed and will retry.',
  '诊断信息': 'Diagnostics',
  '数据使用说明': 'How XDial Uses Data',
  '设置': 'Settings',
  '账号': 'Account',
  'VPN 账号': 'VPN Account',
  '线路': 'Lines',
  '规则': 'Rules',
  '场景': 'Scenes',
  '直连': 'Direct',
  '系统网络': 'System network',
  '扩展所见网络': 'VPN network',
  '会话状态': 'Session',
  '连接代次': 'Generation',
  '连接时长': 'Duration',
  '蜂窝网络': 'Cellular',
  '以太网': 'Ethernet',
  '其他网络': 'Other',
  '无法读取通知偏好': 'Notification preferences unavailable',
  '保存失败，已保留原设置': 'Save failed. Previous setting retained.',
  '通知设置未保存，请检查系统通知权限': 'Check notification permission',
  '保存失败，请重试': 'Could not save. Try again.',
  '无法打开隐私政策': 'Unable to open the privacy policy',
  '无法打开分享面板': 'Unable to open the share sheet',
  '保存失败，请检查配置后重试': 'Check configuration and retry',
  'VPN 已重新连接': 'VPN reconnected',
  'VPN 意外断开': 'VPN disconnected unexpectedly',
  'VPN 意外断开，正在重连': 'VPN dropped. Reconnecting…',
  '场景已切换': 'Scenario changed',
};

export function localize(value: string, lang: string): string {
  if (lang !== 'en') return value;
  if (/^第 [0-9]+ 个$/.test(value)) return value.split(' ')[1];
  return value.split(' · ').map((part: string) => ENGLISH[part] || part).join(' · ');
}
