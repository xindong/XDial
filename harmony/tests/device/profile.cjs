// Exercise production profile replacement against real files. Only the OS
// codec/keystore and the specific failed filesystem operations are simulated.
const fs = require('node:fs');
const assert = require('node:assert/strict');
const ts = require(process.argv[2]);
const source = fs.readFileSync('harmony/app/entry/src/main/ets/Profile.ets', 'utf8');
const js = ts.transpileModule(source, { compilerOptions: {
  module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020
}}).outputText;

async function check(enterprise) {
  const dir = fs.mkdtempSync(require('node:path').join(require('node:os').tmpdir(), 'xdial-replace-'));
  const prefix = dir + (enterprise ? '/enterprise.' : '/');
  const profile = prefix + 'profile.v1.gcm';
  const choice = prefix + 'scenario.v1.gcm';
  const previous = choice + '.previous';
  let fault = '', version = 0;
  const io = {
    OpenMode: { CREATE: fs.constants.O_CREAT, WRITE_ONLY: fs.constants.O_WRONLY, TRUNC: fs.constants.O_TRUNC },
    open: async (path, flags) => ({ fd: fs.openSync(path, flags ?? 'r') }),
    read: async (fd, data) => fs.readSync(fd, new Uint8Array(data)),
    write: async (fd, data) => fs.writeSync(fd, new Uint8Array(data)),
    close: async f => fs.closeSync(f.fd), fsync: async fd => fs.fsyncSync(fd),
    accessSync: fs.existsSync,
    renameSync(a, b) {
      if ((fault === 'stage' && a === choice) || (fault === 'commit' && b === profile) ||
          (fault === 'rollback' && (b === profile || a === previous))) throw Error('rename failed');
      fs.renameSync(a, b);
    },
    unlinkSync(path) {
      if (fault === 'cleanup') throw Error('unlink failed');
      fs.unlinkSync(path);
    }
  };
  const kit = {
    ENTERPRISE: enterprise, fileIo: io, default: { validateProfile() {}, document: x => x },
    util: { TextEncoder: class { encodeInto(s) { return new Uint8Array(Buffer.from(s)); } },
      TextDecoder: { create: () => ({ decodeToString: bytes => Buffer.from(bytes).toString() }) },
      generateRandomUUID: require('node:crypto').randomUUID },
    cryptoFramework: { createRandom: () => ({ generateRandom: async n => ({ data: new Uint8Array(n).fill(++version) }) }) },
    huks: {
      HuksKeyPurpose: {}, HuksTag: { HUKS_TAG_AE_TAG: 'tag' }, HuksKeyAlg: {}, HuksKeySize: {}, HuksCipherMode: {}, HuksKeyPadding: {},
      hasKeyItem: async () => true, initSession: async () => ({}),
      finishSession: async (_, opts) => {
        const data = opts.inData;
        const outData = new Uint8Array(data.length + (opts.properties.some(p => p.tag === 'tag') ? 0 : 16));
        outData.set(data);
        return { outData };
      }
    }
  };
  function load() {
    const api = {};
    new Function('exports', 'require', js)(api, () => kit);
    return api;
  }
  try {
    const api = load();
    fs.writeFileSync(dir + '/input', 'new');
    const replace = () => enterprise ? api.replaceProfile(dir, 'new') : api.importProfile(dir, dir + '/input');
    await api.storeProfile(dir, 'old');
    const old = await api.loadSessionProfile(dir);
    await api.saveSelection(dir, old.version, 2, () => true);
    for (fault of ['stage', 'commit', 'rollback']) {
      await assert.rejects(replace());
      const restored = await load().loadSessionProfile(dir);
      assert.equal(restored.profile, 'old', fault);
      assert.equal(restored.selection, 2, fault);
    }
    fault = 'cleanup';
    await replace();
    assert.ok(fs.existsSync(previous));
    fs.writeFileSync(previous, 'truncated');
    const saved = await load().loadSessionProfile(dir);
    assert.equal(saved.profile, 'new');
    assert.equal(saved.selection, 0);
    fault = '';
    await replace();
    assert.equal(fs.existsSync(previous), false);
    assert.equal((await load().loadSessionProfile(dir)).profile, 'new');
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
}

(async () => {
  await check(false);
  await check(true);
  console.log('Harmony profile import and enterprise replacement fault checks passed');
})().catch(error => { console.error(error); process.exitCode = 1; });
