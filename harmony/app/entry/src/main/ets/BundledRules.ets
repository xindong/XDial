import { common } from '@kit.AbilityKit';
import { util } from '@kit.ArkTS';
import { ENTERPRISE } from './PackageMode';
import bridge from 'libxdialbridge.so';

const DIR = 'PrivateConfig/RuleSets/';

// Fill missing rule caches from the enterprise package, so the first connection
// does not depend on reaching the rule source. The core decides which files are
// needed and keeps every existing copy. A failure leaves the online download.
export async function seedRules(ctx: common.Context, profile: string, base: string): Promise<void> {
  if (!ENTERPRISE) return;
  try {
    const manifest = util.TextDecoder.create('utf-8', { fatal: true })
      .decodeToString(await ctx.resourceManager.getRawFileContent(DIR + 'manifest.json'));
    const missing = JSON.parse(bridge.document(profile, 'seed_rules',
      JSON.stringify({ base: base, manifest: manifest }), 0)) as string[];
    for (const name of missing) {
      try {
        const data = new util.Base64Helper().encodeToStringSync(await ctx.resourceManager.getRawFileContent(DIR + name));
        bridge.document(profile, 'seed_rules',
          JSON.stringify({ base: base, manifest: manifest, name: name, data: data }), 0);
      } catch { /* Try the remaining files. */ }
    }
  } catch { /* This package carries no usable rules. */ }
}
