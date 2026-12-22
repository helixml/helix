#!/bin/sh
# Publish a multi-arch manifest on registry.helixml.tech, then mirror it onto
# ghcr.io/helixml.
# Usage: scripts/publish-manifest.sh <repo> <version>
# Example: scripts/publish-manifest.sh registry.helixml.tech/helix/controlplane 2.12.82
set -e

if [ "$#" -ne 2 ] || [ -z "$1" ] || [ -z "$2" ]; then
  echo "usage: publish-manifest.sh <repo> <version>" >&2
  exit 1
fi

REPO="$1"
VERSION="$2"

LOG_TAG=publish-manifest
. "$(dirname "$0")/lib/image-publish.sh"

registry_manifest_create() {
  docker manifest create --amend "$REPO:$VERSION" \
    "$REPO:$VERSION-linux-amd64" \
    "$REPO:$VERSION-linux-arm64"
}

registry_manifest_push() {
  docker manifest push "$REPO:$VERSION"
}

registry_login

if ! retry 6 20 registry_manifest_create; then
  echo "[publish-manifest] ERROR: docker manifest create failed after 6 attempts for $REPO:$VERSION" >&2
  exit 1
fi

if ! retry 6 20 registry_manifest_push; then
  echo "[publish-manifest] ERROR: docker manifest push failed after 6 attempts for $REPO:$VERSION" >&2
  exit 1
fi

echo "Multi-arch manifest pushed: $REPO:$VERSION"
"$(dirname "$0")/ghcr-manifest.sh" "$REPO" "$VERSION"
