// Holds a continuous task for the life of a VPN session so the host process is
// not suspended in the background: the recovery watcher, the extension binding
// and the live view all run there. The task's live view is also the
// ongoing connection notice the platform VPN guidelines ask for.
//
// HarmonyOS has no VPN task mode. DATA_TRANSFER is the mode that keeps a
// long-running network session alive; it requires a live view whose progress
// is refreshed at least every 10 minutes, and the system may suspend or cancel
// it when the session moves little data.
import { hilog } from '@kit.PerformanceAnalysisKit';
import { common, wantAgent } from '@kit.AbilityKit';
import { backgroundTaskManager } from '@kit.BackgroundTasksKit';
import { notificationManager } from '@kit.NotificationKit';

// Well under the 10-minute progress deadline.
const REFRESH_MS: number = 30000;
const RETRY_MS: number = 30000;
const USER_CANCEL: number = 1;
const USER_REMOVED_NOTIFICATION: number = 3;

export class SessionStatus {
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
  // Bumped whenever the wanted session changes, so a late acquisition is dropped.
  private static generation: number = 0;
  // The user stopped the task from the notification; respect that for this session.
  private static declinedToken: string = '';
  private static nextAttemptAtMs: number = 0;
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
    // Use the stable cancellation reason available on all supported systems.
    const byUser = reason === USER_CANCEL || reason === USER_REMOVED_NOTIFICATION;
    if (byUser) {
      SessionKeepAlive.declinedToken = SessionKeepAlive.token;
    } else {
      SessionKeepAlive.nextAttemptAtMs = Date.now() + RETRY_MS;
    }
  };

  // With a suspend listener the system suspends the task before cancelling it,
  // and reactivates it when the app returns to the foreground.
  private static readonly onSuspend = (info: backgroundTaskManager.ContinuousTaskSuspendInfo): void => {
    const task = SessionKeepAlive.task;
    if (!task || info.continuousTaskId !== task.continuousTaskId) return;
    if (!info.suspendState) {
      SessionKeepAlive.resumed();
      return;
    }
    SessionKeepAlive.suspended = true;
    hilog.info(0, 'XDialSession', 'background task suspended');
  };

  private static readonly onActive = (info: backgroundTaskManager.ContinuousTaskActiveInfo): void => {
    const task = SessionKeepAlive.task;
    if (task && info.id === task.continuousTaskId) SessionKeepAlive.resumed();
  };

  // The live view lapsed while suspended; publish it on the next poll.
  private static resumed(): void {
    if (!SessionKeepAlive.suspended) return;
    SessionKeepAlive.suspended = false;
    SessionKeepAlive.publishedAtMs = 0;
    SessionKeepAlive.publishedTitle = '';
  }

  static attach(ctx: common.UIAbilityContext): void {
    SessionKeepAlive.ctx = ctx;
  }

  // Only verified replies from the current session can acquire or refresh a task.
  static sync(token: string, status: SessionStatus): void {
    if (token !== SessionKeepAlive.token) {
      SessionKeepAlive.release();
      SessionKeepAlive.token = token;
    }
    if (!token) return;
    if (SessionKeepAlive.task) {
      SessionKeepAlive.refresh(status);
      return;
    }
    if (SessionKeepAlive.acquiring || SessionKeepAlive.declinedToken === token ||
      Date.now() < SessionKeepAlive.nextAttemptAtMs) {
      return;
    }
    SessionKeepAlive.acquire(status);
  }

  static release(): void {
    SessionKeepAlive.generation++;
    SessionKeepAlive.token = '';
    SessionKeepAlive.nextAttemptAtMs = 0;
    SessionKeepAlive.suspended = false;
    const task = SessionKeepAlive.task;
    SessionKeepAlive.task = undefined;
    const ctx = SessionKeepAlive.ctx;
    if (!task || !ctx) return;
    SessionKeepAlive.stopTask(ctx, task);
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

  private static stopTask(ctx: common.UIAbilityContext, task: backgroundTaskManager.ContinuousTaskNotification): void {
    if (task.continuousTaskId === undefined) return;
    // Stop only the task owned by this session.
    try {
      backgroundTaskManager.stopBackgroundRunning(ctx, task.continuousTaskId).catch((): void => {});
    } catch { /* The task may already be gone. */ }
  }

  private static async acquire(status: SessionStatus): Promise<void> {
    const ctx = SessionKeepAlive.ctx;
    if (!ctx) return;
    const generation = SessionKeepAlive.generation;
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
        SessionKeepAlive.stopTask(ctx, task);
        return;
      }
      SessionKeepAlive.task = task;
      hilog.info(0, 'XDialSession', 'background task held');
      SessionKeepAlive.suspended = false;
      SessionKeepAlive.publishedAtMs = 0;
      SessionKeepAlive.publishedTitle = '';
      SessionKeepAlive.refresh(status);
    } catch (e) {
      if (generation === SessionKeepAlive.generation) SessionKeepAlive.nextAttemptAtMs = Date.now() + RETRY_MS;
    } finally {
      SessionKeepAlive.acquiring = false;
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
