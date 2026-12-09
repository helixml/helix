#!/bin/bash
# Runs `agy acp --login` in a temporary Helix login desktop. The API reads the
# Google sign-in URL from $STDOUT, writes the code the user pastes into $CODE_FIFO,
# and collects the captured token files from $BUNDLE.
set -euo pipefail

STDOUT=/tmp/agy-auth-stdout.txt
ERROR=/tmp/agy-auth-error.txt
CODE_FIFO=/tmp/agy-auth-code
BUNDLE=/tmp/agy-auth-bundle.json

rm -f "$STDOUT" "$ERROR" "$CODE_FIFO" "$BUNDLE" "$BUNDLE.tmp"
mkfifo -m 0600 "$CODE_FIFO"
# Read-write so opening the FIFO does not block until the API writes the code.
exec 3<>"$CODE_FIFO"

fail() {
    echo "$1" > "$ERROR"
    exit 1
}

if ! script -qefc "agy acp --login --disable-telemetry" "$STDOUT" <&3 >/dev/null 2>&1; then
    reason="$(tr -d '\r' < "$STDOUT" | grep -v '^Script ' | grep -v '^[[:space:]]*$' | tail -n 1)"
    fail "Google sign-in failed: ${reason:-agy exited with an error}"
fi

# agy uses its file token store inside containers ("<prefix>-oauth-token").
# These globs must stay in step with types.IsAntigravityCredentialPath.
entries=()
shopt -s nullglob
for file in "$HOME"/.gemini/*oauth-token* "$HOME"/.gemini/antigravity-cli/*oauth-token* "$HOME"/.config/antigravity/*oauth-token*; do
    [ -f "$file" ] || continue
    entries+=("\"${file#"$HOME"/}\":\"$(base64 -w0 "$file")\"")
done
if [ "${#entries[@]}" -eq 0 ]; then
    fail "Google sign-in finished but Antigravity stored no token file."
fi

(
    IFS=,
    printf '{"files":{%s},"captured_at":"%s"}' "${entries[*]}" "$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)"
) > "$BUNDLE.tmp"
mv "$BUNDLE.tmp" "$BUNDLE"
