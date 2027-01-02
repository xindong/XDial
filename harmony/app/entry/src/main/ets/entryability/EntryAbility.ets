import { DropDiagnostics } from '../DropDiagnostics';
import { SessionKeepAlive } from '../SessionKeepAlive';
import { UIAbility } from '@kit.AbilityKit';
import { window } from '@kit.ArkUI';
import { hilog } from '@kit.PerformanceAnalysisKit';

const LOG_DOMAIN = 0x0000;
const LOG_TAG = 'XDial';

export default class EntryAbility extends UIAbility {
  onWindowStageCreate(stage: window.WindowStage): void {
    DropDiagnostics.attach(this.context.filesDir);
    SessionKeepAlive.attach(this.context);
    stage.loadContent('pages/Index', err => {
      if (err.code) hilog.error(LOG_DOMAIN, LOG_TAG, 'page load failed %{public}d', err.code);
    });
  }

  onBackground(): void {
    SessionKeepAlive.enterBackground(this.context.filesDir);
  }

  onForeground(): void {
    SessionKeepAlive.enterForeground();
  }

  onDestroy(): void {
    SessionKeepAlive.detach();
  }
}
