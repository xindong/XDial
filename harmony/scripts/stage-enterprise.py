"""Stage only the authorized mobile seed in a private copy of the app."""
import json
import os
from pathlib import Path

app = Path('build/harmony/enterprise/app')
seed = Path(os.environ['XDIAL_PRIVATE_CONFIG_DIR']) / 'Seed.json'
if not seed.is_file() or not 0 < seed.stat().st_size <= 1024 * 1024:
    raise SystemExit('Missing or oversized Seed.json')
raw = seed.read_bytes()
doc = json.loads(raw)
if (doc.get('format') != 'xdial-mobile-seed' or doc.get('schema_version') != 1
        or not isinstance(doc.get('profile'), dict) or not doc['profile'].get('scenarios')):
    raise SystemExit('Invalid mobile seed')
profile = dict(doc['profile'])
if 'region_scenarios' in doc:
    profile['region_scenarios'] = doc['region_scenarios']
if len(json.dumps(profile, ensure_ascii=False, separators=(',', ':')).encode()) > 65536:
    raise SystemExit('Seed profile exceeds Harmony storage limit')
main = app / 'entry/src/main'
dest = main / 'resources/rawfile/PrivateConfig/Seed.json'
dest.parent.mkdir(parents=True, exist_ok=True)
dest.write_bytes(raw)
(main / 'ets/PackageMode.ets').write_text('export const ENTERPRISE: boolean = true;\n')
