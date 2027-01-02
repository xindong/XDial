set -euo pipefail
cd "$(dirname "$0")/../.."
source harmony/scripts/go-env.sh
source harmony/scripts/toolchain.sh
case "$host/$(uname -m)" in
    Darwin/arm64) ;;
    Linux/x86_64) : "${HARMONY_CLI_HOME:?Set HARMONY_CLI_HOME to command-line-tools}" ;;
    *) echo 'Expected macOS arm64 or Linux x86_64' >&2; exit 1 ;;
esac
for tool in python3 go clang clang++ rsync unzip patch; do
    command -v "$tool" >/dev/null || { echo "Missing tool: $tool" >&2; exit 1; }
done
for tool in "$JAVA_HOME/bin/java" "$node/bin/node" "$tools/hvigor/bin/hvigorw" "$tools/ohpm/bin/ohpm" \
    "$OHOS_SDK"/native/llvm/bin/{aarch64-unknown-linux-ohos-clang,llvm-ar,llvm-nm,llvm-readelf}; do
    [[ -x "$tool" ]] || { echo "Missing executable: $tool" >&2; exit 1; }
done
[[ -f "${linter[0]}" ]] || { echo 'Missing CodeLinter' >&2; exit 1; }
[[ -f "$jni" ]] || { echo "Missing NDK header: $jni" >&2; exit 1; }
python3 - "$studio" "$OHOS_SDK" "$ndk" "$DEVECO_SDK_HOME" <<'PY'
import json, os, re, sys
from pathlib import Path

studio, sdk, ndk, root = map(Path, sys.argv[1:])
version = '26.0.1.450'
cli = os.environ.get('HARMONY_CLI_HOME')
if cli:
    info = Path(cli) / 'version.txt'
    if not info.is_file() or not re.search(r'(?m)^#\s*Version:\s*' + re.escape(version) + r'\s*$', info.read_text()):
        sys.exit(f'Expected Command Line Tools {version} in {info}')
elif json.loads((studio / 'Resources/product-info.json').read_text())['version'] != version:
    sys.exit(f'Expected DevEco Studio {version}')
for path, keys, expected in [
    (sdk / 'native/oh-uni-package.json', ['platformVersion'], '26.0.1'),
    (root / 'default/sdk-pkg.json', ['data', 'platformVersion'], '26.0.1'),
]:
    if not path.is_file():
        sys.exit(f'Missing manifest: {path}')
    value = json.loads(path.read_text())
    for key in keys:
        value = value[key]
    if value != expected:
        sys.exit(f'{path}: expected {expected}, found {value}')
props = ndk / 'source.properties'
if not props.is_file() or not re.search(r'^Pkg\.Revision\s*=\s*27\.1\.12297006\s*$', props.read_text(), re.M):
    sys.exit(f'Set ANDROID_NDK_HOME to NDK 27.1.12297006 (checked {ndk})')
PY
go version
echo 'HarmonyOS toolchain OK'
