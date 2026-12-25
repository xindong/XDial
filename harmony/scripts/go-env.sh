# Sourced from the repository root by the core tests, host tests and HAP build.
export GOFLAGS= GOWORK=off GOTOOLCHAIN="go$(awk '$1 == "go" {print $2; exit}' go.mod)"
harmony_tags=harmony,with_gvisor,with_utls,mobile_no_tailscale,http2legacy,netgo,osusergo

prepare_harmony_workspace() {
    bash scripts/prepare-patched-go-mod.sh --check || bash scripts/prepare-patched-go-mod.sh
    mkdir -p build/harmony
    harmony_work=$(mktemp -d "$PWD/build/harmony/compat.XXXXXX")
    trap 'rm -rf "$harmony_work"' EXIT
    bash scripts/prepare-patched-go-mod.sh --harmony "$harmony_work"
    export GOWORK="$harmony_work/go.work"
}
