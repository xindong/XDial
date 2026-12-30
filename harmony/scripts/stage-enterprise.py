"""Stage only the authorized mobile seed and its rules in a private copy of the app."""
import json
import os
import shutil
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
private = main / 'resources/rawfile/PrivateConfig'
shutil.rmtree(private, ignore_errors=True)
private.mkdir(parents=True)
(private / 'Seed.json').write_bytes(raw)
# The same optional manifest (rule URL to file name) and *.srs as iOS and Android.
rules = seed.parent / 'RuleSets'
if (rules / 'manifest.json').is_file():
    (private / 'RuleSets').mkdir()
    for name in {'manifest.json', *json.loads((rules / 'manifest.json').read_bytes()).values()}:
        if name != 'manifest.json' and (Path(name).name != name or not name.endswith('.srs')):
            raise SystemExit('Invalid rule manifest')
        if not 0 < (rules / name).stat().st_size <= 1024 * 1024:
            raise SystemExit('Missing or oversized bundled rule')
        shutil.copyfile(rules / name, private / 'RuleSets' / name)
(main / 'ets/PackageMode.ets').write_text('export const ENTERPRISE: boolean = true;\n')
