import { ENTERPRISE } from './PackageMode';
import { huks } from '@kit.UniversalKeystoreKit';
import { cryptoFramework } from '@kit.CryptoArchitectureKit';
import { fileIo } from '@kit.CoreFileKit';
import { util } from '@kit.ArkTS';
import bridge from 'libxdialbridge.so';

const KEY = 'xdial.profile.v1';
const FILE = ENTERPRISE ? '/enterprise.profile.v1.gcm' : '/profile.v1.gcm';
const MAX = 65536;
const NONCE = 12;
const TAG = 16;
const ENCRYPT = huks.HuksKeyPurpose.HUKS_KEY_PURPOSE_ENCRYPT;
const DECRYPT = huks.HuksKeyPurpose.HUKS_KEY_PURPOSE_DECRYPT;

function parameters(purpose: number): huks.HuksParam[] {
  return [
    { tag: huks.HuksTag.HUKS_TAG_ALGORITHM, value: huks.HuksKeyAlg.HUKS_ALG_AES },
    { tag: huks.HuksTag.HUKS_TAG_KEY_SIZE, value: huks.HuksKeySize.HUKS_AES_KEY_SIZE_256 },
    { tag: huks.HuksTag.HUKS_TAG_PURPOSE, value: purpose },
    { tag: huks.HuksTag.HUKS_TAG_BLOCK_MODE, value: huks.HuksCipherMode.HUKS_MODE_GCM },
    { tag: huks.HuksTag.HUKS_TAG_PADDING, value: huks.HuksKeyPadding.HUKS_PADDING_NONE }
  ];
}

// v1 = nonce || ciphertext || GCM tag. Never expose update output before finish succeeds.
async function crypt(input: Uint8Array, nonce: Uint8Array, tag?: Uint8Array): Promise<Uint8Array> {
  const props = parameters(tag ? DECRYPT : ENCRYPT);
  props.push({ tag: huks.HuksTag.HUKS_TAG_NONCE, value: nonce });
  if (tag) props.push({ tag: huks.HuksTag.HUKS_TAG_AE_TAG, value: tag });
  const session = await huks.initSession(KEY, { properties: props });
  const output = new Uint8Array(input.length + (tag ? 0 : NONCE + TAG));
  let offset = 0;
  if (!tag) {
    output.set(nonce);
    offset = NONCE;
  }
  try {
    for (let i = 0; i < input.length; i += 4096) {
      const options: huks.HuksOptions = { properties: props, inData: input.slice(i, i + 4096) };
      const result = i + 4096 < input.length ? await huks.updateSession(session.handle, options) :
        await huks.finishSession(session.handle, options);
      if (result.outData) {
        output.set(result.outData, offset);
        offset += result.outData.length;
      }
    }
    if (offset !== output.length) throw new Error('Incomplete profile');
    return output;
  } catch {
    output.fill(0);
    try { await huks.abortSession(session.handle, { properties: [] }); } catch {}
    throw new Error('Profile authentication failed');
  }
}

export async function readBounded(path: string, limit: number): Promise<Uint8Array> {
  const file = await fileIo.open(path, fileIo.OpenMode.READ_ONLY);
  try {
    const buffer = new ArrayBuffer(limit + 1);
    let size = 0;
    while (size <= limit) {
      const chunk = new ArrayBuffer(limit + 1 - size);
      const count = await fileIo.read(file.fd, chunk);
      if (!count) break;
      new Uint8Array(buffer).set(new Uint8Array(chunk, 0, count), size);
      size += count;
    }
    if (!size || size > limit) throw new Error('Invalid profile size');
    return new Uint8Array(buffer, 0, size);
  } finally {
    await fileIo.close(file);
  }
}

function validate(bytes: Uint8Array): string {
  const raw = util.TextDecoder.create('utf-8', { fatal: true }).decodeToString(bytes);
  bridge.validateProfile(raw);
  return raw;
}

export function hasProfile(dir: string): boolean {
  return fileIo.accessSync(dir + FILE);
}

export async function importProfile(dir: string, uri: string): Promise<void> {
  const source = await readBounded(uri, MAX);
  try {
    const raw = util.TextDecoder.create('utf-8', { fatal: true }).decodeToString(source);
    await replaceProfile(dir, bridge.document(raw, 'import', '', 0));
  } finally {
    source.fill(0);
  }
}

export async function storeProfile(dir: string, profile: string, current: () => boolean = () => true): Promise<void> {
  await writeProfile(dir, profile, current, false);
}

const CHOICE = ENTERPRISE ? '/enterprise.scenario.v1.gcm' : '/scenario.v1.gcm';
const STAGED = FILE + '.replace';
const PREVIOUS = CHOICE + '.previous';

// Only the UI writes profiles. If it exited between the two renames, the
// staged profile still exists and the previous choice belongs to the live file.
function choicePath(dir: string): string {
  if (!fileIo.accessSync(dir + CHOICE) && fileIo.accessSync(dir + STAGED)) return dir + PREVIOUS;
  return dir + CHOICE;
}

function prepareReplacement(dir: string): void {
  if (!fileIo.accessSync(dir + PREVIOUS)) return;
  if (choicePath(dir) === dir + PREVIOUS) {
    fileIo.renameSync(dir + PREVIOUS, dir + CHOICE);
  } else {
    // Never let a previous committed replacement look like a pending one.
    fileIo.unlinkSync(dir + PREVIOUS);
  }
}

function commitReplacement(dir: string): void {
  const previous = dir + PREVIOUS;
  const choice = dir + CHOICE;
  const moved = fileIo.accessSync(choice);
  if (moved) fileIo.renameSync(choice, previous);
  try {
    fileIo.renameSync(dir + STAGED, dir + FILE);
  } catch {
    // Preserve the staged file if rollback itself fails. choicePath can
    // still recover the previous selection after a restart.
    if (moved) fileIo.renameSync(previous, choice);
    throw new Error('Profile replacement failed');
  }
  if (moved) {
    try { fileIo.unlinkSync(previous); } catch { /* Already committed. */ }
  }
}

async function writeProfile(dir: string, profile: string, current: () => boolean, replace: boolean): Promise<void> {
  const bytes = new util.TextEncoder().encodeInto(profile);
  try {
    if (bytes.length > MAX) throw new Error('Profile too large');
    validate(bytes);
    if (!await huks.hasKeyItem(KEY, { properties: [] })) {
      await huks.generateKeyItem(KEY, { properties: parameters(ENCRYPT | DECRYPT) });
    }
    const nonce = await cryptoFramework.createRandom().generateRandom(NONCE);
    const sealed = await crypt(bytes, nonce.data);
    const path = dir + FILE;
    if (replace || fileIo.accessSync(dir + STAGED)) prepareReplacement(dir);
    const tmp = replace ? dir + STAGED : path + '.tmp';
    const file = await fileIo.open(tmp, fileIo.OpenMode.CREATE | fileIo.OpenMode.WRITE_ONLY | fileIo.OpenMode.TRUNC);
    try {
      if (await fileIo.write(file.fd, sealed.buffer) !== sealed.length) throw new Error('Short profile write');
      await fileIo.fsync(file.fd);
    } finally {
      await fileIo.close(file);
    }
    if (!current()) {
      fileIo.unlinkSync(tmp);
      throw new Error('Profile changed');
    }
    if (replace) commitReplacement(dir);
    else fileIo.renameSync(tmp, path);
  } finally {
    bytes.fill(0);
  }
}

export async function loadProfile(dir: string): Promise<string> {
  return (await loadSessionProfile(dir)).profile;
}

// The authenticated Profile nonce changes on every import, even when an
// identical document is imported twice. Never rewrite the user's Profile.
const RECORD_SIZE = NONCE + 4;

export class SessionProfile {
  profile: string = '';
  version: Uint8Array = new Uint8Array(0);
  selection: number = 0;
}

export async function loadSessionProfile(dir: string): Promise<SessionProfile> {
  const session = new SessionProfile();
  const data = await readBounded(dir + FILE, MAX + NONCE + TAG);
  if (data.length <= NONCE + TAG) throw new Error('Invalid profile');
  session.version = data.slice(0, NONCE);
  const bytes = await crypt(data.slice(NONCE, -TAG), session.version, data.slice(-TAG));
  try {
    session.profile = validate(bytes);
  } finally {
    bytes.fill(0);
  }
  const path = choicePath(dir);
  if (fileIo.accessSync(path)) {
    const record = await readBounded(path, NONCE + RECORD_SIZE + TAG);
    if (record.length !== NONCE + RECORD_SIZE + TAG) throw new Error('Invalid selection');
    const choice = await crypt(record.slice(NONCE, -TAG), record.slice(0, NONCE), record.slice(-TAG));
    if (session.version.every((value, index) => value === choice[index])) {
      session.selection = new DataView(choice.buffer).getUint32(NONCE);
    }
  }
  return session;
}

export async function saveSelection(dir: string, version: Uint8Array, selection: number,
  current: () => boolean): Promise<void> {
  const data = new Uint8Array(RECORD_SIZE);
  data.set(version);
  new DataView(data.buffer).setUint32(NONCE, selection);
  const nonce = await cryptoFramework.createRandom().generateRandom(NONCE);
  const sealed = await crypt(data, nonce.data);
  const tmp = dir + CHOICE + '.' + util.generateRandomUUID();
  try {
    const file = await fileIo.open(tmp, fileIo.OpenMode.CREATE | fileIo.OpenMode.WRITE_ONLY);
    try {
      if (await fileIo.write(file.fd, sealed.buffer) !== sealed.length) throw new Error('Short selection write');
      await fileIo.fsync(file.fd);
    } finally {
      await fileIo.close(file);
    }
    if (current()) fileIo.renameSync(tmp, dir + CHOICE);
  } finally {
    if (fileIo.accessSync(tmp)) fileIo.unlinkSync(tmp);
  }
}

// Explicit imports and preset resets replace the whole document. Remove
// the previous choice only after the new profile has been committed. Never
// silently fall back to a different route on a normal read/authentication error.
export async function replaceProfile(dir: string, profile: string): Promise<void> {
  await writeProfile(dir, profile, () => true, true);
}

export function clearProfile(dir: string): void {
  if (fileIo.accessSync(dir + FILE)) fileIo.unlinkSync(dir + FILE);
  for (const name of [CHOICE, PREVIOUS, STAGED]) {
    if (fileIo.accessSync(dir + name)) fileIo.unlinkSync(dir + name);
  }
}

export async function exportProfile(dir: string, uri: string): Promise<void> {
  const stored = await loadSessionProfile(dir);
  const text = bridge.document(stored.profile, 'export', '', stored.selection);
  const bytes = new util.TextEncoder().encodeInto(text);
  const file = await fileIo.open(uri, fileIo.OpenMode.WRITE_ONLY | fileIo.OpenMode.TRUNC);
  try {
    if (await fileIo.write(file.fd, bytes.buffer) !== bytes.length) throw new Error('Short export');
    await fileIo.fsync(file.fd);
  } finally {
    await fileIo.close(file);
  }
}
