#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
repo_root="$(cd "${script_dir}/.." && pwd -P)"

if ! command -v go >/dev/null 2>&1; then
  if [[ -x "${repo_root}/../.toolchain/go/bin/go.exe" ]]; then
    export PATH="${repo_root}/../.toolchain/go/bin:${PATH}"
  fi
fi

cd "${repo_root}"
bash scripts/prepare-patched-go-mod.sh --check >/dev/null 2>&1 || bash scripts/prepare-patched-go-mod.sh

export GOWORK="${repo_root}/build/patched-go/xdial.work"
export CGO_ENABLED=0
export GOOS=windows
export GOARCH="${1:-amd64}"

out_dir="${repo_root}/build/windows-tray/${GOARCH}"
mkdir -p "${out_dir}"

ios_icon="${repo_root}/ios/XDialIOS/Assets.xcassets/AppIcon.appiconset/AppIcon-1024.png"
if [[ -f "${ios_icon}" ]] && command -v python >/dev/null 2>&1; then
  python "${repo_root}/scripts/gen-win-icon-syso.py" \
    --src "${ios_icon}" \
    --ico "${repo_root}/build/windows-tray/XDial.ico" \
    --arch "${GOARCH}" \
    --syso "${repo_root}/cmd/xdial-win/rsrc_windows_${GOARCH}.syso" \
    --syso "${repo_root}/cmd/xdial-win-setup/rsrc_windows_${GOARCH}.syso"
fi

echo "Building XDial.exe (GUI tray, ${GOARCH})..."
go build -tags "with_gvisor,with_utls" -ldflags "-H=windowsgui -s -w" -o "${out_dir}/XDial.exe" ./cmd/xdial-win

echo "Building XDial-console.exe (CLI/debug, ${GOARCH})..."
go build -tags "with_gvisor,with_utls" -ldflags "-s -w" -o "${out_dir}/XDial-console.exe" ./cmd/xdial-win

ls -lh "${out_dir}/XDial.exe" "${out_dir}/XDial-console.exe"
