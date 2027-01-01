// Run the production bundled-rule reader against the real native bridge.
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const assert = require('node:assert/strict');
const ts = require(process.argv[2]);
const native = require(process.argv[3]);
const source = fs.readFileSync('harmony/app/entry/src/main/ets/BundledRules.ets', 'utf8');
const js = ts.transpileModule(source, { compilerOptions: {
  module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020
}}).outputText;

// SRS v1 with one domain rule for example.org.
const srs = Buffer.from('U1JTAXjaYmRgYmBkAAMOKCNr1Sru9KJ8vdScgtzEitT/DIAAAAD//0JmBzg=', 'base64');
const url = name => 'https://rules.example.invalid/' + name;
const rule = id => ({ id, type: 'url', url: url(id), format: 'srs', enabled: true });
const profile = JSON.stringify({
  lines: [{ id: 'direct', type: 'direct', enabled: true }], rule_sets: [rule('one'), rule('two')],
  scenarios: [{ id: 'd', default_line_id: 'direct' }], active_scenario_id: 'd'
});

async function check(enterprise, files) {
  const base = fs.mkdtempSync(path.join(os.tmpdir(), 'xdial-rules-'));
  const reads = [];
  const kit = {
    ENTERPRISE: enterprise, default: native,
    util: {
      TextDecoder: { create: () => ({ decodeToString: bytes => Buffer.from(bytes).toString() }) },
      Base64Helper: class { encodeToStringSync(bytes) { return Buffer.from(bytes).toString('base64'); } }
    }
  };
  const api = {};
  new Function('exports', 'require', js)(api, () => kit);
  const ctx = { resourceManager: { getRawFileContent: async name => {
    reads.push(path.basename(name));
    assert.ok(name.startsWith('PrivateConfig/RuleSets/'));
    const data = files[path.basename(name)];
    if (!data) throw Error('missing resource');
    return new Uint8Array(data);
  } } };
  const states = () => JSON.parse(native.document(profile, 'offline_rules', base, 0)).map(item => item.state);
  try {
    await api.seedRules(ctx, profile, base);
    const first = [...reads];
    reads.length = 0;
    await api.seedRules(ctx, profile, base);
    return { first, second: reads, states: states() };
  } finally {
    fs.rmSync(base, { recursive: true });
  }
}

(async () => {
  const manifest = Buffer.from(JSON.stringify({ [url('one')]: 'one.srs', [url('two')]: 'two.srs' }));
  // Stale means usable now and refreshed after connecting.
  assert.deepEqual(await check(true, { 'manifest.json': manifest, 'one.srs': srs, 'two.srs': srs }),
    { first: ['manifest.json', 'one.srs', 'two.srs'], second: ['manifest.json'], states: ['stale', 'stale'] });
  // One unusable file must not block the others or the connection.
  assert.deepEqual((await check(true, { 'manifest.json': manifest, 'two.srs': srs })).states, ['missing', 'stale']);
  assert.deepEqual((await check(true, {})).states, ['missing', 'missing']);
  assert.deepEqual(await check(false, { 'manifest.json': manifest }), { first: [], second: [], states: ['missing', 'missing'] });
  console.log('Harmony bundled rule seeding passed');
})().catch(error => {
  console.error(error);
  process.exit(1);
});
