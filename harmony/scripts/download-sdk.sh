# Run with bash in the isolated GitHub Actions download step.
set +x
set -euo pipefail
umask 077
fail() { echo "::error::$1" >&2; exit 1; }
if [[ ! ${HARMONY_CLI_URL:-} =~ ^https://[^[:space:]]+$ ||
      ! ${HARMONY_CLI_SHA256:-} =~ ^[[:xdigit:]]{64}$ ]]; then
    fail 'Check repository secret HARMONY_CLI_URL and variable HARMONY_CLI_SHA256.'
fi
# GitHub masks the secret. Keep curl diagnostics and redirects out of the log too.
work=$(mktemp -d "${RUNNER_TEMP:?}/harmony.XXXXXX")
cd "$work"
trap 'rm -f cli.zip' EXIT
http_code=$(curl -q -fsL --proto '=https' --proto-redir '=https' --retry 3     --connect-timeout 30 --max-time 600 -w '%{http_code}' -o cli.zip "$HARMONY_CLI_URL" 2>/dev/null) || {
    rc=$?
    [[ $http_code =~ ^[0-9]{3}$ ]] || http_code=000
    fail "HarmonyOS CLI download failed (curl $rc, HTTP $http_code)."
}
unset HARMONY_CLI_URL
printf '%s  cli.zip\n' "$HARMONY_CLI_SHA256" | shasum -a 256 -c - >/dev/null 2>&1 ||
    fail 'HarmonyOS CLI checksum mismatch.'
unzip -tq cli.zip >/dev/null 2>&1 || fail 'Invalid HarmonyOS CLI archive.'
unzip -p cli.zip command-line-tools/version.txt 2>/dev/null |
    grep -E '^# *Version: *26\.0\.1\.450[[:space:]]*$' >/dev/null ||
    fail 'Expected HarmonyOS CLI 26.0.1.450.'
unzip -q cli.zip
echo "HARMONY_CLI_HOME=$work/command-line-tools" >> "${GITHUB_ENV:?}"
