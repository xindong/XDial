import { ScenePlace } from './LocationScenes';
import bridge from 'libxdialbridge.so';
import { loadSessionProfile, storeProfile } from './Profile';

export interface Choice {
  id: string;
  name: string;
}

export interface Card {
  icon: string;
  target: string;
  count: number;
  bindingCount: number;
  account: string;
}

export class Account {
  id: string = '';
  name: string = '';
  user: string = '';
}

export class Catalog {
  places: ScenePlace[] = [];
  lineCount: number = 0;
  ruleCount: number = 0;
  cards: Card[] = [];
  accounts: Account[] = [];
  scenarios: Choice[] = [];
  selected: string = '';
  version: Uint8Array = new Uint8Array(0);
}

export async function catalog(dir: string): Promise<Catalog> {
  const stored = await loadSessionProfile(dir);
  const result = JSON.parse(bridge.document(stored.profile, 'view', '', stored.selection)) as Catalog;
  const local = JSON.parse(bridge.document(stored.profile, 'places', '', 0)) as Record<string, ScenePlace>;
  result.places = [];
  for (const scene of result.scenarios) {
    const place = local[scene.id];
    if (place && Number.isFinite(place.latitude) && Number.isFinite(place.longitude)) {
      place.scenarioID = scene.id;
      result.places.push(place);
    }
  }
  result.version = stored.version;
  return result;
}

interface AccountEdit {
  id: string;
  username: string;
  password: string;
}

export async function updateAccount(dir: string, version: Uint8Array, id: string, username: string, password: string): Promise<void> {
  const stored = await loadSessionProfile(dir);
  if (!stored.version.every((v, i) => v === version[i])) throw new Error('Profile changed');
  const edit: AccountEdit = { id: id, username: username.trim(), password: password };
  await storeProfile(dir, bridge.document(stored.profile, 'account', JSON.stringify(edit), stored.selection));
}
