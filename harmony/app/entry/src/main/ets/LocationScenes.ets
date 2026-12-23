import { abilityAccessCtrl, common, Permissions, wantAgent } from '@kit.AbilityKit';
import { geoLocationManager } from '@kit.LocationKit';
import { backgroundTaskManager } from '@kit.BackgroundTasksKit';

const PRECISE: Permissions = 'ohos.permission.LOCATION';
const APPROXIMATE: Permissions = 'ohos.permission.APPROXIMATELY_LOCATION';
const BACKGROUND: Permissions = 'ohos.permission.LOCATION_IN_BACKGROUND';
const RADIUS = 300;
const MAX_FIX_AGE = 60000;

export class ScenePlace {
  scenarioID: string = '';
  latitude: number = 0;
  longitude: number = 0;
}

export function canUseLocation(ctx: common.UIAbilityContext, background: boolean = false): boolean {
  try {
    const manager = abilityAccessCtrl.createAtManager();
    const token = ctx.applicationInfo.accessTokenId;
    return manager.checkAccessTokenSync(token, PRECISE) === abilityAccessCtrl.GrantStatus.PERMISSION_GRANTED &&
      (!background || manager.checkAccessTokenSync(token, BACKGROUND) === abilityAccessCtrl.GrantStatus.PERMISSION_GRANTED);
  } catch (e) {
    return false;
  }
}

export async function requestLocation(ctx: common.UIAbilityContext, background: boolean = false): Promise<boolean> {
  if (canUseLocation(ctx, background)) return true;
  const permissions: Permissions[] = background ? [BACKGROUND] : [APPROXIMATE, PRECISE];
  await abilityAccessCtrl.createAtManager().requestPermissionsFromUser(ctx, permissions);
  return canUseLocation(ctx, background);
}

export function validFix(fix: geoLocationManager.Location, now: number): boolean {
  const age = now - fix.timeStamp;
  return age >= 0 && age <= MAX_FIX_AGE && fix.accuracy > 0 && fix.accuracy <= 100 &&
    Math.abs(fix.latitude) <= 90 && Math.abs(fix.longitude) <= 180;
}

export async function locate(timeoutMs: number = 30000,
  priority: geoLocationManager.LocationRequestPriority = geoLocationManager.LocationRequestPriority.ACCURACY): Promise<geoLocationManager.Location> {
  const fix = await geoLocationManager.getCurrentLocation({
    priority: priority,
    maxAccuracy: 100,
    timeoutMs: timeoutMs
  });
  if (!validFix(fix, Date.now())) throw new Error('No accurate location fix');
  return fix;
}

function distance(place: ScenePlace, fix: geoLocationManager.Location): number {
  const radians = Math.PI / 180;
  const latitude = Math.sin((fix.latitude - place.latitude) * radians / 2);
  const longitude = Math.sin((fix.longitude - place.longitude) * radians / 2);
  const arc = latitude * latitude + longitude * longitude *
    Math.cos(fix.latitude * radians) * Math.cos(place.latitude * radians);
  return 12742000 * Math.asin(Math.sqrt(Math.min(1, arc)));
}

export function matchPlace(places: ScenePlace[], fix: geoLocationManager.Location, previous: string): string {
  const existing = places.find((place: ScenePlace) => place.scenarioID === previous);
  if (existing && distance(existing, fix) - fix.accuracy <= RADIUS) return previous;
  let match = '';
  let nearest = Infinity;
  for (const place of places) {
    const meters = distance(place, fix);
    if (meters + fix.accuracy <= RADIUS && meters < nearest) {
      nearest = meters;
      match = place.scenarioID;
    }
  }
  return match;
}

export class LocationMonitor {
  initial: Promise<void> = Promise.resolve();
  private listener?: (fix: geoLocationManager.Location) => void;
  private renewalTimer: number = -1;
  private starting: boolean = false;
  private backgroundStarted: boolean = false;
  // Id of this monitor's own task; the VPN session holds a separate one.
  private taskId: number = -1;
  private revision: number = 0;
  private stopping: Promise<void> = Promise.resolve();
  private onCancel?: (info: backgroundTaskManager.ContinuousTaskCancelInfo) => void;

  activeInBackground(): boolean {
    return this.backgroundStarted;
  }

  start(allowed: () => boolean, callback: (fix: geoLocationManager.Location) => void): void {
    if (this.listener) return;
    geoLocationManager.on('locationChange', {
      priority: geoLocationManager.LocationRequestPriority.ACCURACY,
      distanceInterval: 50,
      timeInterval: 60,
      maxAccuracy: 100
    }, callback);
    this.listener = callback;
    const sample = async (): Promise<void> => {
      if (this.listener !== callback || !allowed()) return;
      try {
        const fix = await locate(2000, geoLocationManager.LocationRequestPriority.FIRST_FIX);
        if (this.listener === callback && allowed()) callback(fix);
      } catch {
        if (this.listener !== callback || !allowed()) return;
        try {
          const fix = await locate(5000);
          if (this.listener === callback && allowed()) callback(fix);
        } catch { /* The last valid match expires independently. */ }
      }
    };
    this.initial = sample();
    this.renewalTimer = setInterval(sample, 120000);
  }

  async enableBackground(ctx: common.UIAbilityContext, onCancel: () => void): Promise<void> {
    if (!this.listener || this.backgroundStarted || this.starting) return;
    this.starting = true;
    const revision = this.revision;
    try {
      await this.stopping;
      if (revision !== this.revision) return;
      const agent = await wantAgent.getWantAgent({
        wants: [{ bundleName: ctx.applicationInfo.name, abilityName: 'EntryAbility' }],
        operationType: wantAgent.OperationType.START_ABILITY,
        requestCode: 0,
        wantAgentFlags: [wantAgent.WantAgentFlags.UPDATE_PRESENT_FLAG]
      });
      if (revision !== this.revision) return;
      const request = new backgroundTaskManager.ContinuousTaskRequest();
      request.backgroundTaskModes = [backgroundTaskManager.BackgroundTaskMode.MODE_LOCATION];
      request.backgroundTaskSubmodes = [backgroundTaskManager.BackgroundTaskSubmode.SUBMODE_NORMAL_NOTIFICATION];
      request.wantAgent = agent;
      const task = await backgroundTaskManager.startBackgroundRunning(ctx, request);
      const taskId = task.continuousTaskId ?? -1;
      if (revision !== this.revision) {
        if (taskId >= 0) await backgroundTaskManager.stopBackgroundRunning(ctx, taskId);
        return;
      }
      this.backgroundStarted = true;
      this.taskId = taskId;
      try {
        const listener = (info: backgroundTaskManager.ContinuousTaskCancelInfo): void => {
          if (info.id !== this.taskId) return;
          this.unlistenCancel();
          this.backgroundStarted = false;
          this.taskId = -1;
          onCancel();
        };
        backgroundTaskManager.on('continuousTaskCancel', listener);
        this.onCancel = listener;
      } catch (e) { /* Older platforms do not report cancellation. */ }
    } finally {
      this.starting = false;
    }
  }

  private unlistenCancel(): void {
    if (!this.onCancel) return;
    try { backgroundTaskManager.off('continuousTaskCancel', this.onCancel); } catch (e) { /* Already ended. */ }
    this.onCancel = undefined;
  }

  stop(ctx: common.UIAbilityContext): void {
    this.revision++;
    clearInterval(this.renewalTimer);
    if (this.listener) {
      try { geoLocationManager.off('locationChange', this.listener); } catch (e) { /* Subscription ended. */ }
      this.listener = undefined;
    }
    if (this.backgroundStarted) {
      this.backgroundStarted = false;
      this.unlistenCancel();
      const taskId = this.taskId;
      this.taskId = -1;
      // Stop by id: the id-less form would also end the VPN session's task.
      if (taskId >= 0) this.stopping = backgroundTaskManager.stopBackgroundRunning(ctx, taskId).catch(() => {});
    }
  }
}
