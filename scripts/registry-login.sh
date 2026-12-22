#!/bin/sh
# Log in to registry.helixml.tech with retries on transient network/timeout
# errors (e.g. when parallel CI stages connect simultaneously).
set -e

LOG_TAG=registry-login
. "$(dirname "$0")/lib/image-publish.sh"

registry_login
