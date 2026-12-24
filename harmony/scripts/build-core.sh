#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../.."
root=$PWD
sdk="${OHOS_SDK:-/Applications/DevEco-Studio.app/Contents/sdk/default/openharmony}"
llvm="$sdk/native/llvm/bin"
ndk="${ANDROID_NDK_HOME:-$HOME/Library/Android/sdk/ndk/27.1.12297006}"
jni="$ndk/toolchains/llvm/prebuilt/darwin-x86_64/sysroot/usr/include/jni.h"
source harmony/scripts/go-env.sh
# Report a missing toolchain directly, not as a dependency preparation error.
go version >/dev/null
python3 - "$sdk/native/oh-uni-package.json" <<'PY'
import json, sys
with open(sys.argv[1]) as manifest:
    if json.load(manifest)['platformVersion'] != '26.0.1':
        sys.exit('HarmonyOS requires SDK 26.0.1')
PY
[[ -f "$jni" ]] || { echo 'Set ANDROID_NDK_HOME to an NDK with jni.h' >&2; exit 1; }
prepare_harmony_workspace
out="$root/build/harmony"
work=$harmony_work
cp "$jni" "$work/"
cc="$llvm/aarch64-unknown-linux-ohos-clang"
# Go splits CC and CGO_* flags on spaces; quote each path so checkouts with spaces build.
export CC="'$cc'" CGO_CFLAGS="'-I$root/harmony/native/include' '-I$work'" CGO_LDFLAGS="'-L$work'"
"$cc" -fPIC -Iharmony/native/include -c harmony/native/log.c -o "$work/log.o"
"$llvm/llvm-ar" rcs "$work/liblog.a" "$work/log.o"
export GOOS=android GOARCH=arm64 CGO_ENABLED=1
flags=(-trimpath -buildvcs=false -tags "$harmony_tags")
case ${1:-check} in
    check) name=libcheck; package=./harmony/tests/core ;;
    app) name=libxdialcore; package=./harmony/native ;;
    recovery) out="$out/$1"; mkdir -p "$out"; name=libxdialcore; package=./harmony/native ;;
    egress)
        out="$out/egress-test"
        mkdir -p "$out"
        name=libxdialcore
        package=./harmony/native
        python3 harmony/tests/egress/trace.py "$work"
        flags+=("-overlay=$work/trace.json")
        ;;
    device)
        out="$out/device"
        name=libxdialcore
        mkdir -p "$out"
        mkdir -p "$work/device"
        cp harmony/native/*_android.go harmony/tests/device/{probe,export_android}.go "$work/device/"
        package="$work/device"
        ;;
    *) echo "expected check, app, recovery, egress or device" >&2; exit 2 ;;
esac
go build "${flags[@]}" -buildmode=c-shared -o "$out/$name.so" "$package"
