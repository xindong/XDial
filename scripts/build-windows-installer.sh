#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
repo_root="$(cd "${script_dir}/.." && pwd -P)"

arch="${1:-amd64}"
template_profile="${2:-}"
version="${XDIAL_WIN_VERSION:-0.9.13-win1}"

if ! command -v go >/dev/null 2>&1; then
  if [[ -x "${repo_root}/../.toolchain/go/bin/go.exe" ]]; then
    export PATH="${repo_root}/../.toolchain/go/bin:${PATH}"
  fi
fi

cd "${repo_root}"

# 1. Build fresh XDial.exe
bash scripts/build-windows-tray.sh "${arch}"

tray_exe="${repo_root}/build/windows-tray/${arch}/XDial.exe"
payload_dir="${repo_root}/cmd/xdial-win-setup/payload"
payload_gz="${payload_dir}/XDial.exe.gz"
payload_tpl="${payload_dir}/default-profile.json"

cleanup() {
  rm -f "${payload_gz}" "${payload_tpl}"
}
trap cleanup EXIT

# 2. Compress XDial.exe for compact single-file installer
echo "Compressing XDial.exe..."
gzip -9 -c "${tray_exe}" > "${payload_gz}"

if [[ -n "${template_profile}" ]]; then
  if [[ ! -f "${template_profile}" ]]; then
    echo "error: template profile not found: ${template_profile}" >&2
    exit 1
  fi
  echo "Bundling default company profile template: ${template_profile}"
  cp "${template_profile}" "${payload_tpl}"
fi

# 3. Build single-file Windows Setup EXE
export GOWORK="${repo_root}/build/patched-go/xdial.work"
export CGO_ENABLED=0
export GOOS=windows
export GOARCH="${arch}"

out_dir="${repo_root}/build/windows-installer/${arch}"
mkdir -p "${out_dir}"
out_exe="${out_dir}/XDial-Setup-${arch}.exe"

echo "Building ${out_exe}..."
go build \
  -ldflags "-H=windowsgui -s -w -X main.appVersion=${version}" \
  -o "${out_exe}" \
  ./cmd/xdial-win-setup

ls -lh "${tray_exe}" "${payload_gz}" "${out_exe}"
echo "Installer ready: ${out_exe}"
