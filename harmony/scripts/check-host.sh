#!/usr/bin/env bash
# Apple Silicon host check. No phone, network access or signing identity needed.
set -euo pipefail
cd "$(dirname "$0")/../.."
studio=${DEVECO:-/Applications/DevEco-Studio.app/Contents}
node="$studio/tools/node"
export GOFLAGS= GOTOOLCHAIN="go$(awk '$1 == "go" { print $2; exit }' go.mod)" GOWORK=off
bash scripts/prepare-patched-go-mod.sh --check || bash scripts/prepare-patched-go-mod.sh
mkdir -p build/harmony
out=$(mktemp -d "$PWD/build/harmony/compat.XXXXXX")
trap 'rm -rf "$out"' EXIT
bash scripts/prepare-patched-go-mod.sh --harmony "$out"
export GOWORK="$out/go.work"
tags=harmony,with_gvisor,with_utls,mobile_no_tailscale,http2legacy,netgo,osusergo
go test -count=1 -tags "$tags" ./harmony/tests/device
go test -count=1 -tags "$tags" -run '^Test(HarmonyDirectCountry|ProbeOutboundCountry|AndroidServer|EnterpriseDNS|MobileDNS.*Enterprise|HarmonySwitch|AndroidSwitch|AndroidReadiness|AndroidRecovery|PacketIngress|PacketSwitch)' ./core/libbox
CGO_CFLAGS=-DSOCK_CLOEXEC=0 go test -count=1 -tags "$tags" harmony/native/*_android.go harmony/native/vpn_test.go
clang -std=c11 -Wall -Werror -Iharmony/native/include harmony/native/log.c harmony/tests/native-log.c -o "$out/log-test"
"$out/log-test" > "$out/native.log" 2>&1
[[ ! -s "$out/native.log" ]] || { echo 'unexpected native log output' >&2; exit 1; }
mkdir "$out/napi"
echo '#include <node_api.h>' > "$out/napi/native_api.h"
# Darwin has no SOCK_CLOEXEC. Use the same source with this flag omitted.
CGO_CFLAGS=-DSOCK_CLOEXEC=0 go build -tags "$tags" -buildmode=c-shared \
    -o "$out/libxdialcore.dylib" harmony/native/*_android.go
clang++ -std=c++17 -DSOCK_CLOEXEC=0 -bundle -undefined dynamic_lookup -I"$out" -I"$node/include/node" \
    harmony/bridge/module.cpp "$out/libxdialcore.dylib" -o "$out/bridge.node"
DYLD_LIBRARY_PATH="$out" "$node/bin/node" harmony/tests/device/bridge.cjs "$out/bridge.node"
"$node/bin/node" harmony/tests/device/session.cjs "$studio/tools/hvigor/hvigor-ohos-plugin/node_modules/typescript"
"$node/bin/node" harmony/tests/device/background.cjs "$studio/tools/hvigor/hvigor-ohos-plugin/node_modules/typescript"
"$node/bin/node" harmony/tests/device/automatic.cjs "$studio/tools/hvigor/hvigor-ohos-plugin/node_modules/typescript"
"$node/bin/node" harmony/tests/device/profile.cjs "$studio/tools/hvigor/hvigor-ohos-plugin/node_modules/typescript"
DYLD_LIBRARY_PATH="$out" "$node/bin/node" harmony/tests/device/rules.cjs "$studio/tools/hvigor/hvigor-ohos-plugin/node_modules/typescript" "$out/bridge.node"
