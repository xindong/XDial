#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../.."
source harmony/scripts/toolchain.sh
mode=${1:-app}
root=$PWD
staged_profile=
tmp=$(mktemp -d)
cleanup() {
    rm -rf "$tmp"
    if [[ "$mode" == enterprise ]]; then
        rm -rf "$root/build/harmony/enterprise/app/entry/src/main/resources/rawfile/PrivateConfig"
    fi
    if [[ -n "$staged_profile" ]]; then
        rm -f "$staged_profile"
    fi
}
trap cleanup EXIT
if [[ "$mode" == enterprise ]]; then
    umask 077
    : "${XDIAL_PRIVATE_CONFIG_DIR:?Set the authorized directory containing Seed.json}"
    XDIAL_PRIVATE_CONFIG_DIR="$(cd "$XDIAL_PRIVATE_CONFIG_DIR" && pwd)"
    export XDIAL_PRIVATE_CONFIG_DIR
fi
out=build/harmony
app=harmony/app
case "$mode" in
    app) ;;
    release)
        bash harmony/scripts/check-env.sh
        # Stage tracked sources only. Keep local signing files and stale HAPs out.
        dest="$out/unsigned"
        app="$dest/app"
        rm -rf "$dest"
        mkdir -p "$dest"
        (cd harmony && git ls-files -z -- app/ bridge/module.cpp) | \
            rsync -a --from0 --files-from=- harmony/ "$dest/"
        python3 - "$app/build-profile.json5" <<'PY'
import json, sys
with open(sys.argv[1]) as profile:
    if json.load(profile)['app']['signingConfigs']:
        sys.exit('Remove local signingConfigs before building a public HAP')
PY
        # CodeLinter ignores paths containing /build/. Lint a clean copy outside it.
        cp -R "$app" "$tmp/app"
        (
            cd "$tmp/app"
            node "${linter[@]}" --product production \
                --config "$root/harmony/scripts/api-compatibility.json" \
                --exit-on error entry/src/main/ets
        )
        ;;
    device|egress|recovery|profile|enterprise)
        dest="$out/$mode"
        if [[ "$mode" == egress ]]; then dest="$out/egress-test"; fi
        out="$dest"
        mkdir -p "$dest/app" "$dest/bridge"
        rsync -a --delete --exclude=build --exclude=.hvigor --exclude=.cxx --exclude=libs \
            --exclude=oh_modules --exclude=.idea --exclude=.sign "$app/" "$dest/app/"
        app="$dest/app"
        cp harmony/bridge/module.cpp "$dest/bridge/"
        if [[ -n "${XDIAL_HARMONY_SIGN_CONFIG:-}" ]]; then
            umask 077
            staged_profile="$root/$app/build-profile.json5"
            python3 - "$staged_profile" "$XDIAL_HARMONY_SIGN_CONFIG" <<'PY'
import json, pathlib, sys
path, signing = map(pathlib.Path, sys.argv[1:])
config = json.loads(path.read_text())
config['app']['signingConfigs'] = json.loads(signing.read_text())['signingConfigs']
path.unlink()
path.write_text(json.dumps(config))
PY
        fi
        if [[ "$mode" == profile ]]; then
            cp harmony/tests/profile/Index.ets "$app/entry/src/main/ets/pages/"
        fi
        if [[ "$mode" == recovery ]]; then
            cp harmony/tests/recovery/RecoveryLog.ets "$app/entry/src/main/ets/vpn/"
        fi
        if [[ "$mode" == device ]]; then
            cp harmony/tests/device/Index.ets "$app/entry/src/main/ets/pages/"
            cat harmony/tests/device/probe.d.ts >> "$app/entry/src/main/cpp/types/libxdialbridge/Index.d.ts"
            echo 'target_compile_definitions(xdialbridge PRIVATE XDIAL_DEVICE_TEST)' >> "$app/entry/src/main/cpp/CMakeLists.txt"
        fi
        if [[ -d harmony/app/.sign ]]; then ln -sfn "$PWD/harmony/app/.sign" "$app/.sign"; fi
        ;;
    *) echo 'expected app, release, enterprise, profile, egress, recovery or device' >&2; exit 2 ;;
esac
if [[ "$mode" == enterprise || "$mode" == profile || "$mode" == release ]]; then
    if [[ "$mode" == enterprise ]]; then python3 harmony/scripts/stage-enterprise.py; fi
    out=build/harmony
    bash harmony/scripts/build-core.sh app
else
    bash harmony/scripts/build-core.sh "$mode"
fi
mkdir -p "$app/entry/libs/arm64-v8a"
cp "$out/libxdialcore.so" "$out/libxdialcore.h" "$app/entry/libs/arm64-v8a/"
cd "$app"
if [[ "$mode" == enterprise || -n "${staged_profile:-}" ]]; then
    rm -f entry/build/default/outputs/default/entry-default-{un,}signed.hap
fi
ohpm install
product=default
build_mode=debug
if [[ $mode == release ]]; then
    product=production
    build_mode=release
fi
hvigorw --mode module -p module=entry@default -p product="$product" -p buildMode="$build_mode" assembleHap --no-daemon
hap="entry/build/$product/outputs/default/entry-default-unsigned.hap"
if [[ "$mode" == release ]]; then
    [[ -f "$hap" ]] || { echo 'Missing unsigned HAP' >&2; exit 1; }
elif [[ ! -f "$hap" || -n "${staged_profile:-}" ]]; then
    hap=entry/build/default/outputs/default/entry-default-signed.hap
fi
unzip -q "$hap" module.json 'libs/arm64-v8a/*.so' -d "$tmp"
python3 - "$tmp/module.json" "$hap" "$mode" <<'PYTHON'
import json, sys, zipfile, os
with open("build-profile.json5") as f:
    expected = 'com.xd.xdial' if sys.argv[3] == 'release' else next(p["bundleName"] for p in json.load(f)["app"]["products"] if p["name"] == "default")
with zipfile.ZipFile(sys.argv[2]) as package:
    if sys.argv[3] == 'release':
        for name in package.namelist():
            if name.endswith('.so'):
                header = package.open(name).read(20)
                if not name.startswith('libs/arm64-v8a/') or header[:6] != bytes.fromhex('7f454c460201') or header[18:20] != bytes.fromhex('b700'):
                    sys.exit('expected ARM64 ELF shared libraries')
        if any(n.lower().endswith(('.p12', '.p7b', '.cer', '.pem', '.key', 'seed.json'))
               or 'privateconfig' in n.lower().split('/') for n in package.namelist()):
            sys.exit('unexpected private material in public HAP')
    seeds = [n for n in package.namelist() if n.lower().endswith('/seed.json')]
    if sys.argv[3] == 'enterprise':
        with open(os.path.join(os.environ['XDIAL_PRIVATE_CONFIG_DIR'], 'Seed.json'), 'rb') as source:
            if seeds != ['resources/rawfile/PrivateConfig/Seed.json'] or package.read(seeds[0]) != source.read():
                sys.exit('unexpected enterprise seed')
        rules = os.path.join(os.environ['XDIAL_PRIVATE_CONFIG_DIR'], 'RuleSets')
        expected_rules = set()
        if os.path.isfile(os.path.join(rules, 'manifest.json')):
            with open(os.path.join(rules, 'manifest.json'), 'rb') as source:
                expected_rules = {'manifest.json', *json.load(source).values()}
        prefix = 'resources/rawfile/PrivateConfig/RuleSets/'
        if {n[len(prefix):] for n in package.namelist() if n.startswith(prefix) and n != prefix} != expected_rules:
            sys.exit('unexpected enterprise rules')
        for name in expected_rules:
            with open(os.path.join(rules, name), 'rb') as source:
                if package.read(prefix + name) != source.read():
                    sys.exit('unexpected enterprise rules')
    elif seeds:
        sys.exit('unexpected private seed')
    modules = package.read('ets/modules.abc')
    if (b'PROFILE_OK' in modules) != (sys.argv[3] == 'profile'):
        sys.exit('unexpected profile test configuration')
    observer = b'recovery07.log' in modules
    if observer != (sys.argv[3] == 'recovery'):
        sys.exit('unexpected recovery observer configuration')
with open(sys.argv[1]) as f:
    manifest = json.load(f)
    if manifest['app']['bundleName'] != expected:
        sys.exit('unexpected bundle name')
if sys.argv[3] == 'release':
    app = manifest['app']
    if app['debug'] or app['buildMode'] != 'release' or app['minAPIVersion'] != 60002022:
        sys.exit('expected public Release HAP for HarmonyOS 6.0.2 (API 22)')
    if not any(ext['name'] == 'XDialVpnAbility' and ext['type'] == 'vpn' and not ext['exported']
               for ext in manifest['module']['extensionAbilities']):
        sys.exit('missing private VPN extension')
PYTHON
libs="$tmp/libs/arm64-v8a"
"$OHOS_SDK/native/llvm/bin/llvm-readelf" -d "$libs/libxdialbridge.so" > "$tmp/deps"
grep -Fq '[libxdialcore.so]' "$tmp/deps"
symbols=$("$OHOS_SDK/native/llvm/bin/llvm-nm" -D --defined-only "$libs/libxdialcore.so")
for api in XDialCreate XDialRelease XDialNetwork XDialValidateProfile XDialDocument XDialPrepare XDialStart XDialTraffic XDialProbeEgress XDialProbeCountry XDialRecover XDialSelectScenario; do
    grep -q " T $api$" <<< "$symbols"
done
if [[ "$mode" == device ]]; then
    grep -q ' T XDialVerify$' <<< "$symbols"
elif grep -q ' T XDialVerify$' <<< "$symbols"; then
    echo 'unexpected verification entry in app' >&2
    exit 1
fi
trace=0
if LC_ALL=C grep -aq 'xdial-trace.log' "$libs/libxdialcore.so"; then trace=1; fi
if [[ "$mode" == egress ]]; then
    [[ "$trace" == 1 ]]
else
    [[ "$trace" == 0 ]]
fi

if [[ $mode == release ]]; then
    cp "$hap" "$root/build/harmony/unsigned/XDial.hap"
fi
