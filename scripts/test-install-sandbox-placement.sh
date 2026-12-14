#!/bin/bash
set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
WORK=$(mktemp -d)
trap 'rm -f "$WORK/sandbox.sh" "$WORK/.env" "$WORK/injected"; rmdir "$WORK"' EXIT
INSTALL_DIR=$WORK

write_launcher() {
    local configured=$1
    local writer
    local assignment
    writer=$(grep "^    printf 'SANDBOX_PLACEMENT_DISABLED_DEFAULT=" "$ROOT/install.sh")
    assignment=$(grep '^SANDBOX_PLACEMENT_DISABLED=.*SANDBOX_PLACEMENT_DISABLED_DEFAULT' "$ROOT/install.sh")

    SANDBOX_PLACEMENT_DISABLED=$configured eval "$writer"
    {
        printf '%s\n' '#!/bin/bash'
        printf '%s\n' 'SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)'
        printf '%s\n' 'if [ -f "$SCRIPT_DIR/.env" ]; then set -a; source "$SCRIPT_DIR/.env"; set +a; fi'
        printf '%s\n' "$assignment"
        printf '%s\n' 'printf "%s" "$SANDBOX_PLACEMENT_DISABLED"'
    } >> "$WORK/sandbox.sh"
}

write_launcher true
actual=$(env -i PATH="$PATH" bash "$WORK/sandbox.sh")
[ "$actual" = true ] || { echo "persisted default: got $actual, want true" >&2; exit 1; }

printf '%s\n' 'SANDBOX_PLACEMENT_DISABLED=false' > "$WORK/.env"
actual=$(env -i PATH="$PATH" bash "$WORK/sandbox.sh")
[ "$actual" = false ] || { echo ".env override: got $actual, want false" >&2; exit 1; }

rm -f "$WORK/.env"
actual=$(env -i PATH="$PATH" SANDBOX_PLACEMENT_DISABLED=false bash "$WORK/sandbox.sh")
[ "$actual" = false ] || { echo "runtime override: got $actual, want false" >&2; exit 1; }

rm -f "$WORK/sandbox.sh"
write_launcher '$(touch injected)'
actual=$(env -i PATH="$PATH" bash "$WORK/sandbox.sh")
[ "$actual" = '$(touch injected)' ] || { echo "quoted default changed: $actual" >&2; exit 1; }
[ ! -e "$WORK/injected" ] || { echo "configured value executed as shell code" >&2; exit 1; }
