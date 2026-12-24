"""Package Employee locally using an authorized, credential-free Mac seed."""
import argparse
import base64
import re
import shlex
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile
import zipfile

root = Path(__file__).resolve().parents[3]
os.chdir(root)
cmd = Path('cmd/xdial-wintun')
parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument('--seed', type=Path, default=os.getenv('XDIAL_SEED_PROFILE_FILE'))
parser.add_argument('--rules', type=Path, help='Mac SeedProfile/RuleSets directory')
parser.add_argument('--out', type=Path, default=Path('build/editions'))
parser.add_argument('--check', action='store_true')
parser.add_argument('--include-public', action='store_true',
                    help='Also package Public. Both editions are always tested.')
parser.add_argument('--build', '--version-code', type=int, default=os.getenv('XDIAL_WINDOWS_BUILD'),
                    help='Employee builds use the version code supplied by the release server')
parser.add_argument('--version-name')
parser.add_argument('--display-build', type=int)
parser.add_argument('--display-revision', type=int)
parser.add_argument('--update-base', default=os.getenv('XDIAL_WINDOWS_UPDATE_BASE', ''),
                    help='HTTPS folder of the Employee latest.json; Public never checks')
parser.add_argument('--sign', default=os.getenv('XDIAL_WINDOWS_SIGN', ''),
                    help='Command that Authenticode-signs the files given as arguments in place')
args = parser.parse_args()
if args.update_base and not re.fullmatch(r'https://[a-z0-9.-]+/[A-Za-z0-9._/-]*/', args.update_base):
    parser.error('--update-base must be an HTTPS folder ending in /')
if not args.seed and os.getenv('XDIAL_PRIVATE_CONFIG_DIR'):
    args.seed = Path(os.environ['XDIAL_PRIVATE_CONFIG_DIR']) / 'Seed.json'
if not args.seed:
    candidates = list(Path('/Applications/XDial.app/Contents/Resources/SeedProfile').glob('*.json'))
    if len(candidates) != 1:
        parser.error('Supply one authorized employee seed with --seed')
    args.seed = candidates[0]
preset = json.loads(args.seed.read_bytes())
profile = preset['profile']
regions = preset.get('region_scenarios', {})
scene_ids = {s['id'] for s in profile['scenarios']}
if not isinstance(regions, dict) or any((code != '*' and not (len(code)==2 and code.isascii() and code.isalpha() and code.isupper())) or target not in scene_ids for code,target in regions.items()):
    parser.error('Invalid employee region mapping')
# Only the preset profile is compiled. Never import an installed user library.
if profile.get('subscriptions') or any(line['type'] not in ('direct','vpn') or
        set(line)-{'id','name','type','enabled','vpn_server','verified'} for line in profile['lines']):
    parser.error('Expected a direct/VPN preset with no subscriptions or account fields')

def validate(value):
    if isinstance(value, dict):
        for k, v in value.items():
            if any(x in k.lower() for x in ('password','secret','username','token','private_key','credential')):
                parser.error('Account fields are forbidden in presets')
            validate(v)
    elif isinstance(value, list):
        for v in value:
            validate(v)
validate(profile)
rules_dir = args.rules or args.seed.parent / 'RuleSets'
if not args.rules and not rules_dir.exists() and args.seed.parent == Path('/Applications/XDial.app/Contents/Resources/SeedProfile'):
    rules_dir = args.seed.parents[2] / 'PlugIns/XDialStoreProxy.appex/Contents/Resources/SeedProfile/RuleSets'
resources = {}
for rule in profile['rule_sets']:
    if rule['type'] != 'url' or not rule.get('enabled', True):
        continue
    manifest = json.loads((rules_dir / 'manifest.json').read_bytes())
    url = rule['url']
    filename = manifest.get(url, '')
    path = rules_dir / filename
    if (not filename.endswith('.srs') or path.name != filename or path.is_symlink()
            or not path.is_file() or not 0 < path.stat().st_size <= 16 << 20):
        parser.error('Missing or invalid bundled SRS resource')
    resources[url] = base64.b64encode(path.read_bytes()).decode('ascii')
seed = json.dumps(profile,ensure_ascii=False,separators=(',',':'))
tags = ['-tags','with_gvisor,with_utls']
rev = subprocess.check_output(['git','rev-parse','HEAD'],text=True).strip()
short = rev[:7]
# The human version follows Android's versionName; the build number alone
# orders updates. Windows limits each part of a file version to 65535.
version = args.version_name if args.version_name is not None else (cmd/'installer/VERSION').read_text().strip()
if args.update_base and args.build is None and not args.check:
    parser.error('An update-enabled package requires --version-code from the build server')
number = args.build if args.build is not None else 1
if not re.fullmatch(r'(0|[1-9][0-9]{0,4})\.(0|[1-9][0-9]{0,4})\.(0|[1-9][0-9]{0,4})', version) or \
        any(int(p) > 65535 for p in version.split('.')) or not 0 < number <= 2100000000:
    parser.error('Invalid version or build number')
display = ''
if args.display_build is not None or args.display_revision is not None or (args.update_base and not args.check):
    if not all(n is not None and 1 <= n <= 2147483647 for n in (args.display_build, args.display_revision)):
        parser.error('Supply --display-build and --display-revision from the release server')
    display = f'{args.display_build}.{args.display_revision}'
dotted, label_text = version+'.'+str(number), version+' ('+(display or str(number))+')'
major, minor = version.split('.')[:2]
# PE fixed version components are unsigned WORDs. Preserve all bits in the
# low pair while the human-readable strings retain the complete build code.
pe_version = dotted if number <= 65535 else f'{major}.{minor}.{number >> 16}.{number & 65535}'
sign = shlex.split(args.sign)
def signed(path):
    """Sign in place and prove only an Authenticode signature was added."""
    before = path.read_bytes()
    subprocess.run([*sign,str(path)],check=True)
    if pe_body(path.read_bytes()) != pe_body(before) or not pe_signed(path.read_bytes()):
        raise RuntimeError('Signing changed more than the signature: '+path.name)
def pe_dirs(data):
    pe = int.from_bytes(data[0x3c:0x40],'little')
    if data[:2] != b'MZ' or data[pe:pe+4] != b'PE\0\0':
        raise RuntimeError('Not a PE file')
    opt = pe+24
    magic = int.from_bytes(data[opt:opt+2],'little')
    return opt, opt+(96 if magic == 0x10b else 112)
def pe_signed(data):
    _, dirs = pe_dirs(data)
    return int.from_bytes(data[dirs+36:dirs+40],'little') > 0
def pe_body(data):
    # Drop the checksum, the certificate table entry and the table itself.
    opt, dirs = pe_dirs(data)
    off = int.from_bytes(data[dirs+32:dirs+36],'little')
    b = bytearray(data[:off] if off else data)
    b[opt+64:opt+68] = bytes(4)
    b[dirs+32:dirs+40] = bytes(8)
    return bytes(b).rstrip(b'\0')
sha = lambda b: hashlib.sha256(b).hexdigest()
os.umask(0o077)
with tempfile.TemporaryDirectory(dir='build') as directory:
    work = Path(directory).resolve()
    source = work/'private.go'
    source.write_text('package main\nconst employeeProfile = '+json.dumps(seed,ensure_ascii=False)+'\n')
    with source.open('a') as f:
        print('var employeeRegions = map[string]string'+json.dumps(regions,ensure_ascii=False),file=f)
        print('var employeeRules = map[string]string'+json.dumps(resources,ensure_ascii=False),file=f)
    overlay = work/'overlay.json'
    overlay.write_text(json.dumps({'Replace':{str(root/cmd/'edition.go'):str(source)}}))
    modes = [('Public','公版',[]),('Employee','员工版',['-overlay='+str(overlay)])]
    for mode, label, flags in modes:
        subprocess.run(['go','test','-count=1','-run','^TestHomeEdition$','-v',*tags,*flags,'./'+str(cmd)],check=True)
    if args.check:
        raise SystemExit(0)
    if subprocess.check_output(['git','status','--porcelain']):
        parser.error('Build only from a clean checkout')
    out = args.out.resolve()
    out.mkdir(parents=True,exist_ok=True)
    env = dict(os.environ,GOOS='windows',GOARCH='amd64',CGO_ENABLED='0')
    def build(path,flags,extra):
        stamp = '-X main.buildRevision='+rev+' -X main.buildVersion='+version+' -X main.buildNumber='+str(number)
        if display:
            stamp += ' -X main.buildDisplay='+display
        subprocess.run(['go','build','-buildvcs=false','-trimpath','-ldflags=-buildid= '+extra+stamp,*tags,*flags,'-o',str(path),'./'+str(cmd)],env=env,check=True)
        if sign:
            signed(path)
        data = path.read_bytes()
        if (rev.encode() not in data or (seed.encode() in data) != bool(flags)
                or any((value.encode() in data) != bool(flags) for value in resources.values())):
            raise RuntimeError('Edition isolation or revision check failed')
        return data
    cli = build(work/'cli.exe',[],'')
    print('CLI',sha(cli),flush=True)
    for mode,label,flags in modes:
        if mode == 'Public' and not args.include_public:
            continue
        name = 'XDial-Wintun-'+mode+'-'+short
        gui = work/'xdial-wintun-tray.exe'
        feed = '-X main.updateBase='+args.update_base+' ' if mode == 'Employee' and args.update_base else ''
        data = build(gui,flags,'-H windowsgui -X main.trayBuild=1 '+feed)
        if sha(data)==sha(cli):
            raise RuntimeError('CLI used as GUI')
        setup = work/(name+'-Setup.exe')
        nsis = ['-DFULLREV='+rev,'-DREV='+mode+'-'+short,'-DEDITION='+label,'-DMODE='+mode,'-DPAYLOAD='+str(gui),'-DSETUP='+str(setup),
                '-DVERSION='+dotted,'-DREGISTERED_VERSION='+(label_text if display else dotted),'-DPE_VERSION='+pe_version,'-DLEGACY_VERSION='+version+'.'+str(min(number,65535)),'-DLABEL='+label_text,'-DMAJOR='+major,'-DMINOR='+minor]
        if sign:
            # makensis signs the uninstaller it embeds; the installer is signed after.
            nsis.append('-DSIGN='+args.sign)
        subprocess.run(['makensis','-V2',*nsis,str(cmd/'installer/service.nsi')],check=True)
        if sign:
            signed(setup)
        subprocess.run(['7zz','t',str(setup)],stdout=subprocess.DEVNULL,check=True)
        if subprocess.check_output(['7zz','x','-so',str(setup),gui.name])!=data:
            raise RuntimeError('Mismatched installer payload')
        portable = work/(name+'.zip')
        items = {gui.name:data,'COMMIT.txt':(rev+'\n').encode(),'README.md':(cmd/'README.md').read_bytes(),
                 '使用说明.txt':('XDial '+label+' '+short+'\r\n解压后打开托盘。账号 → 确认保存 → 点按拨盘连接。再次点击断开。账号按 Windows 用户加密保存，退出账号可删除。请核对连接提示中的实际范围。\r\n').encode('utf-8-sig')}
        items['SHA256SUMS']=''.join(sha(v)+'  '+k+'\n' for k,v in items.items()).encode()
        with zipfile.ZipFile(portable,'x',compression=zipfile.ZIP_DEFLATED) as z:
            for k,v in items.items():
                z.writestr(k,v)
        with zipfile.ZipFile(portable) as z:
            if z.testzip() or any(z.read(k)!=v for k,v in items.items()):
                raise RuntimeError('Portable verification failed')
        print(mode,'GUI',sha(data),'version',dotted,'signed' if sign else 'unsigned',flush=True)
        if mode == 'Employee':
            # What the release server needs to publish latest.json.
            meta = dict(product='xdial-windows-employee',engine='wintun',version=version,build=number,revision=rev,size=setup.stat().st_size,sha256=sha(setup.read_bytes()),file=setup.name,signed=bool(sign),update_base=args.update_base)
            if display:
                meta.update(display_build=args.display_build, display_revision=args.display_revision)
            (work/(name+'-release.json')).write_text(json.dumps(meta,sort_keys=True)+'\n')
        for f in (setup,portable):
            print(f.name,f.stat().st_size,sha(f.read_bytes()),flush=True)
    for f in work.glob('XDial-Wintun-*'):
        with (out/f.name).open('xb') as dest:
            dest.write(f.read_bytes())
