import { DropDiagnostics } from './DropDiagnostics';
// Holds a continuous task only while the UIAbility is in the background for a
// live VPN intent. The task's live view is also the ongoing connection notice
// the platform VPN guidelines ask for.
//
// HarmonyOS has no VPN task mode. DATA_TRANSFER is the mode that keeps a
// long-running network session alive; it requires a live view whose progress
// is refreshed at least every 10 minutes, and the system may suspend or cancel
// it when the session moves little data.
import { hilog } from '@kit.PerformanceAnalysisKit';
import { common, wantAgent } from '@kit.AbilityKit';
import { backgroundTaskManager } from '@kit.BackgroundTasksKit';
import { notificationManager } from '@kit.NotificationKit';
import { Intent } from './Session';

// Well under the 10-minute progress deadline.
const REFRESH_MS: number = 30000;
const USER_CANCEL: number = 1;
const USER_REMOVED_NOTIFICATION: number = 3;

export class SessionStatus {
  phase: string = 'connecting';
  connected: boolean = false;
  up: number = 0;
  down: number = 0;
}

function bytes(value: number): string {
  const units: string[] = ['B', 'KB', 'MB', 'GB', 'TB'];
  let scaled = value;
  let unit = 0;
  while (scaled >= 1000 && unit < units.length - 1) { scaled /= 1000; unit++; }
  return (unit === 0 ? scaled.toFixed(0) : scaled.toFixed(1)) + ' ' + units[unit];
}

export class SessionKeepAlive {
  private static ctx?: common.UIAbilityContext;
  // Session the task is held for; empty when none is wanted.
  private static token: string = '';
  private static task?: backgroundTaskManager.ContinuousTaskNotification;
  private static acquiring: boolean = false;
  private static backgrounded: boolean = false;
  // Bumped whenever the wanted session changes, so a late acquisition is dropped.
  private static generation: number = 0;
  // A user/system cancellation or failed request blocks silent re-application
  // until a new VPN generation is created.
  private static blockedToken: string = '';
  private static observedToken: string = '';
  private static observedStatus: SessionStatus = new SessionStatus();
  private static publishedAtMs: number = 0;
  private static publishedTitle: string = '';
  private static listening: boolean = false;
  // The system may suspend the task; its live view cannot be updated until it resumes.
  private static suspended: boolean = false;

  private static readonly onCancel = (info: backgroundTaskManager.ContinuousTaskCancelInfo): void => {
    const task = SessionKeepAlive.task;
    if (!task || info.id !== task.continuousTaskId) return;
    SessionKeepAlive.task = undefined;
    const reason = Number(info.reason);
    DropDiagnostics.task('cancel', reason);
    // Use the stable cancellation reason available on all supported systems.
    const byUser = reason === USER_CANCEL || reason === USER_REMOVED_NOTIFICATION;
    if (byUser) hilog.info(0, 'XDialSession', 'background task cancelled by user');
    SessionKeepAlive.blockedToken = SessionKeepAlive.token;
    SessionKeepAlive.suspended = false;
  };

  // With a suspend listener the system suspends the task before cancelling it,
  // and reactivates it when the app returns to the foreground.
  private static readonly onSuspend = (info: backgroundTaskManager.ContinuousTaskSuspendInfo): void => {
    const task = SessionKeepAlive.task;
    if (!task || info.continuousTaskId !== task.continuousTaskId) return;
    if (!info.suspendState) {
      SessionKeepAlive.resumed('resume', Number(info.suspendReason));
      return;
    }
    if (SessionKeepAlive.suspended) return;
    DropDiagnostics.task('suspend', Number(info.suspendReason));
    SessionKeepAlive.suspended = true;
    hilog.info(0, 'XDialSession', 'background task suspended');
  };

  private static readonly onActive = (info: backgroundTaskManager.ContinuousTaskActiveInfo): void => {
    const task = SessionKeepAlive.task;
    if (task && info.id === task.continuousTaskId) SessionKeepAlive.resumed('active');
  };

  // The live view lapsed while suspended; publish it on the next poll.
  private static resumed(source: string, reason: number = 0): void {
    if (!SessionKeepAlive.suspended) return;
    DropDiagnostics.task(source, reason);
    SessionKeepAlive.suspended = false;
    SessionKeepAlive.publishedAtMs = 0;
    SessionKeepAlive.publishedTitle = '';
  }

  static attach(ctx: common.UIAbilityContext): void {
    SessionKeepAlive.ctx = ctx;
  }

  // UIAbility lifecycle is the authority for when a background task is useful.
  // The persisted intent includes a session that is still connecting, while a
  // stopping transaction must never acquire a task.
  static enterBackground(dir: string): void {
    SessionKeepAlive.backgrounded = true;
    let token = '';
    try {
      const intent = new Intent(dir);
      if (!intent.stopping()) token = intent.current();
    } catch {
      token = '';
    }
    if (!token || (SessionKeepAlive.observedToken === token &&
      (SessionKeepAlive.observedStatus.phase === 'failed' ||
       SessionKeepAlive.observedStatus.phase === 'closing' ||
       SessionKeepAlive.observedStatus.phase === 'disconnected'))) {
      SessionKeepAlive.release();
      return;
    }
    const status = SessionKeepAlive.observedToken === token ? SessionKeepAlive.observedStatus : new SessionStatus();
    SessionKeepAlive.sync(token, status);
  }

  static canRecover(token: string): boolean {
    return !!token && SessionKeepAlive.token === token && SessionKeepAlive.backgrounded &&
      !!SessionKeepAlive.task && !SessionKeepAlive.suspended && SessionKeepAlive.blockedToken !== token;
  }

  static enterForeground(): void {
    SessionKeepAlive.backgrounded = false;
    SessionKeepAlive.release();
  }

  // Only verified replies from the current session can acquire or refresh a task.
  static sync(token: string, status: SessionStatus): void {
    SessionKeepAlive.observedToken = token;
    SessionKeepAlive.observedStatus = status;
    if (status.phase === 'failed' || status.phase === 'closing' || status.phase === 'disconnected') {
      if (token) SessionKeepAlive.blockedToken = token;
      SessionKeepAlive.release();
      return;
    }
    if (token !== SessionKeepAlive.token) {
      SessionKeepAlive.release();
      SessionKeepAlive.token = token;
    }
    if (!token || !SessionKeepAlive.backgrounded) return;
    if (SessionKeepAlive.task) {
      SessionKeepAlive.refresh(status);
      return;
    }
    if (SessionKeepAlive.acquiring || SessionKeepAlive.blockedToken === token) {
      return;
    }
    SessionKeepAlive.acquire(status);
  }

  static release(): void {
    SessionKeepAlive.generation++;
    SessionKeepAlive.token = '';
    SessionKeepAlive.suspended = false;
    const task = SessionKeepAlive.task;
    SessionKeepAlive.task = undefined;
    const ctx = SessionKeepAlive.ctx;
    if (!task || !ctx) return;
    void SessionKeepAlive.stopTask(ctx, task);
    hilog.info(0, 'XDialSession', 'background task released');
  }

  // The host ability is going away; its tasks end with it.
  static detach(): void {
    SessionKeepAlive.release();
    SessionKeepAlive.ctx = undefined;
    if (!SessionKeepAlive.listening) return;
    SessionKeepAlive.listening = false;
    try {
      backgroundTaskManager.off('continuousTaskCancel', SessionKeepAlive.onCancel);
      backgroundTaskManager.off('continuousTaskSuspend', SessionKeepAlive.onSuspend);
      backgroundTaskManager.off('continuousTaskActive', SessionKeepAlive.onActive);
    } catch (e) { /* Already unregistered. */ }
  }

  private static stopTask(ctx: common.UIAbilityContext, task: backgroundTaskManager.ContinuousTaskNotification): Promise<void> {
    if (task.continuousTaskId === undefined) return Promise.resolve();
    // Stop only the task owned by this session.
    try {
      return backgroundTaskManager.stopBackgroundRunning(ctx, task.continuousTaskId).catch((): void => {});
    } catch { /* The task may already be gone. */ return Promise.resolve(); }
  }

  private static async acquire(status: SessionStatus): Promise<void> {
    const ctx = SessionKeepAlive.ctx;
    if (!ctx) return;
    const generation = SessionKeepAlive.generation;
    const token = SessionKeepAlive.token;
    SessionKeepAlive.acquiring = true;
    try {
      SessionKeepAlive.listen();
      const agent = await wantAgent.getWantAgent({
        wants: [{ bundleName: ctx.applicationInfo.name, abilityName: 'EntryAbility' }],
        operationType: wantAgent.OperationType.START_ABILITY,
        requestCode: 1,
        wantAgentFlags: [wantAgent.WantAgentFlags.UPDATE_PRESENT_FLAG]
      });
      if (generation !== SessionKeepAlive.generation) return;
      const request = new backgroundTaskManager.ContinuousTaskRequest();
      request.backgroundTaskModes = [backgroundTaskManager.BackgroundTaskMode.MODE_DATA_TRANSFER];
      request.backgroundTaskSubmodes = [backgroundTaskManager.BackgroundTaskSubmode.SUBMODE_LIVE_VIEW_NOTIFICATION];
      request.wantAgent = agent;
      const task = await backgroundTaskManager.startBackgroundRunning(ctx, request);
      if (generation !== SessionKeepAlive.generation) {
        // The session ended while the request was in flight.
        await SessionKeepAlive.stopTask(ctx, task);
        return;
      }
      SessionKeepAlive.task = task;
      hilog.info(0, 'XDialSession', 'background task held');
      SessionKeepAlive.suspended = false;
      SessionKeepAlive.publishedAtMs = 0;
      SessionKeepAlive.publishedTitle = '';
      SessionKeepAlive.refresh(SessionKeepAlive.observedToken === token ? SessionKeepAlive.observedStatus : status);
    } catch (e) {
      if (generation === SessionKeepAlive.generation) {
        SessionKeepAlive.blockedToken = token;
        hilog.warn(0, 'XDialSession', 'background task request failed');
      }
    } finally {
      SessionKeepAlive.acquiring = false;
      // A newer session may have requested a task while the old request was in flight.
      const current = SessionKeepAlive.token;
      if (generation !== SessionKeepAlive.generation && SessionKeepAlive.backgrounded && current) {
        SessionKeepAlive.sync(current, SessionKeepAlive.observedStatus);
      }
    }
  }

  private static listen(): void {
    if (SessionKeepAlive.listening) return;
    try {
      backgroundTaskManager.on('continuousTaskCancel', SessionKeepAlive.onCancel);
      SessionKeepAlive.listening = true;
    } catch (e) {
      return;
    }
    try {
      backgroundTaskManager.on('continuousTaskSuspend', SessionKeepAlive.onSuspend);
      backgroundTaskManager.on('continuousTaskActive', SessionKeepAlive.onActive);
    } catch { /* Older systems may only support cancellation. */ }
  }

  // Republishes on a state change, and on a timer to keep the progress current.
  private static refresh(status: SessionStatus): void {
    const task = SessionKeepAlive.task;
    const ctx = SessionKeepAlive.ctx;
    if (!task || !ctx || SessionKeepAlive.suspended) return;
    const title = status.connected ? 'XDial 已连接' : 'XDial 正在连接';
    const now = Date.now();
    if (title === SessionKeepAlive.publishedTitle && now - SessionKeepAlive.publishedAtMs < REFRESH_MS) return;
    SessionKeepAlive.publishedTitle = title;
    SessionKeepAlive.publishedAtMs = now;
    const text = '↑ ' + bytes(status.up) + '  ↓ ' + bytes(status.down);
    const data: Record<string, Object> = {};
    data['title'] = title;
    data['fileName'] = text;
    const request: notificationManager.NotificationRequest = {
      id: task.notificationId,
      notificationSlotType: notificationManager.SlotType.LIVE_VIEW,
      isAlertOnce: true,
      content: {
        notificationContentType: notificationManager.ContentType.NOTIFICATION_CONTENT_SYSTEM_LIVE_VIEW,
        systemLiveView: { typeCode: 8, title: title, text: text }
      },
      // A tunnel has no completion percentage; the template carries the totals.
      template: { name: 'downloadTemplate', data: data }
    };
    notificationManager.publish(request).catch((): void => {
      if (SessionKeepAlive.task === task) SessionKeepAlive.publishedAtMs = now - REFRESH_MS + 10000;
    });
  }
}
