#!/usr/bin/env bash
# Test the shared core with the same tags and patches as the HarmonyOS app.
set -euo pipefail
cd "$(dirname "$0")/.."
source harmony/scripts/go-env.sh
prepare_harmony_workspace
export PATH="$PWD/build/tools:$PATH"
# Run the actual patched probe on macOS too, without the Linux-only endpoint.
fd="$harmony_work/gvisor/pkg/tcpip/link/fdbased"
go test -count=1 "$fd/harmony_fd.go" "$fd/harmony_fd_test.go"
# Run whole packages so newly added tests do not need a matching name prefix.
go test -count=1 -tags "$harmony_tags" ./core/config ./core/mobile ./core/recovery ./core/libbox ./harmony/tests/device
# HarmonyOS uses the Android arm64 sources. The patched packet endpoint is
# excluded from macOS builds, so compile it for the target on every host.
CGO_ENABLED=0 GOOS=android GOARCH=arm64 go build -tags "$harmony_tags" ./core/libbox
