#!/bin/bash
#
# helix-hotplug-repo.sh <repo_id> <repo_name>
#
# Clones a repository that was attached to the project after this desktop
# booted, the same way helix-workspace-setup.sh clones repos at boot, and
# records it in the Zed folders file so a Zed restart keeps it open.
# Run by settings-sync-daemon; prints nothing on stdout but the resolved path.
set -euo pipefail

REPO_ID="${1:?repo id required}"
REPO_NAME="${2:?repo name required}"
: "${HELIX_API_BASE_URL:?HELIX_API_BASE_URL not set}"

case "$REPO_NAME" in
    */* | . | .. | .*) echo "invalid repo name: $REPO_NAME" >&2; exit 1 ;;
esac

WORK_DIR="$HOME/work"
FOLDERS_FILE="$HOME/.helix-zed-folders"
CLONE_DIR="$WORK_DIR/$REPO_NAME"
# Present from start until success: settings-sync-daemon re-runs this script
# for a repo whose marker is left behind (failed or killed after the rename).
PENDING_MARKER="$WORK_DIR/.hotplug-pending-$REPO_NAME"
touch "$PENDING_MARKER"

if [ ! -d "$CLONE_DIR/.git" ]; then
    # Never move a clone into a directory someone else created.
    if [ -e "$CLONE_DIR" ]; then
        echo "$CLONE_DIR exists but is not a git repository; not cloning over it" >&2
        exit 1
    fi
    GIT_API_HOST=$(echo "$HELIX_API_BASE_URL" | sed 's|^https\?://||')
    GIT_API_PROTOCOL=$(echo "$HELIX_API_BASE_URL" | grep -o '^https\?' || echo "http")
    # Clone beside the target and rename, so an interrupted clone never leaves
    # a half-populated repo that looks cloned (.git present) to the next sync.
    TMP_DIR="$WORK_DIR/.hotplug-$REPO_NAME"
    rm -rf "$TMP_DIR"
    git clone -- "${GIT_API_PROTOCOL}://${GIT_API_HOST}/git/${REPO_ID}" "$TMP_DIR" >&2
    mv "$TMP_DIR" "$CLONE_DIR"
fi

# shellcheck source=helix-git-hooks.sh
source /usr/local/bin/helix-git-hooks.sh
install_code_repo_hook "$CLONE_DIR" "${HELIX_SPEC_DIR_NAME:-}" >&2

RESOLVED_DIR=$(readlink -f "$CLONE_DIR")
if ! grep -qxF "$RESOLVED_DIR" "$FOLDERS_FILE" 2>/dev/null; then
    echo "$RESOLVED_DIR" >> "$FOLDERS_FILE"
fi
rm -f "$PENDING_MARKER"
echo "$RESOLVED_DIR"
