import { common } from '@kit.AbilityKit';
import { util } from '@kit.ArkTS';
import { ENTERPRISE } from './PackageMode';
import { clearProfile, hasProfile, replaceProfile } from './Profile';

interface Seed {
  format: string;
  schema_version: number;
  profile: Record<string, Object>;
  region_scenarios?: Record<string, string>;
}

// Both the UI and VPN extension use Profile's package-specific encrypted files.
// Installing a newer HAP must never reset edits, selections or credentials.
export async function initializeSeed(ctx: common.UIAbilityContext, reset: boolean = false): Promise<void> {
  if (!ENTERPRISE) {
    if (reset) clearProfile(ctx.filesDir);
    return;
  }
  if (!reset && hasProfile(ctx.filesDir)) return;
  const bytes = ctx.resourceManager.getRawFileContentSync('PrivateConfig/Seed.json');
  try {
    const seed = JSON.parse(util.TextDecoder.create('utf-8', { fatal: true }).decodeToString(bytes)) as Seed;
    if (seed.format !== 'xdial-mobile-seed' || seed.schema_version !== 1 || !seed.profile) {
      throw new Error('Invalid seed');
    }
    if (seed.region_scenarios) seed.profile['region_scenarios'] = seed.region_scenarios;
    const profile = JSON.stringify(seed.profile);
    if (reset || !hasProfile(ctx.filesDir)) await replaceProfile(ctx.filesDir, profile);
  } finally {
    bytes.fill(0);
  }
}
