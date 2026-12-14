#!/bin/bash
# Remove the NVIDIA container toolkit's FILE bind mount of the
# nvidia-persistenced socket from this sandbox.
#
# The toolkit (legacy hook, CDI or JIT-CDI) bind-mounts
# /run/nvidia-persistenced/socket as a file. A file bind mount pins the
# inode, so when the host restarts nvidia-persistenced the path here becomes
# a deleted socket, and our own dockerd's toolkit then fails every new GPU
# desktop with "error mounting /run/nvidia-persistenced/socket ... no such
# file or directory".
#
# Leaving the standard path empty also stops this sandbox's toolkit from
# injecting the socket into desktops. Launchers bind the host's persistenced
# DIRECTORY at /run/helix-host/nvidia-persistenced instead, and Hydra binds
# that directory into NVIDIA desktops.
#
# persistenced is optional for CUDA, so nothing here may fail startup.
# entrypoint.sh SOURCES this file: never `exit`, keep state in locals.

helix_drop_persistenced_socket_mount() {
    local socket="${HELIX_PERSISTENCED_SOCKET:-/run/nvidia-persistenced/socket}"
    local mountinfo="${HELIX_MOUNTINFO:-/proc/self/mountinfo}"
    local umount_cmd="${HELIX_UMOUNT:-umount}"
    local removed=0

    while awk -v p="$socket" '$5 == p { found = 1 } END { exit !found }' "$mountinfo" \
        && [ "$removed" -lt 10 ]; do
        if ! "$umount_cmd" "$socket" 2>/dev/null && ! "$umount_cmd" -l "$socket"; then
            echo "[nvidia-persistenced] WARNING: could not unmount $socket; GPU desktops may fail after a host persistenced restart"
            return 0
        fi
        removed=$((removed + 1))
    done

    if [ "$removed" -gt 0 ]; then
        # The empty placeholder file runc created as the mountpoint.
        if [ ! -S "$socket" ]; then
            rm -f "$socket"
        fi
        echo "[nvidia-persistenced] removed $removed toolkit file mount(s) of $socket"
    fi
    if [ -d /run/helix-host/nvidia-persistenced ]; then
        echo "[nvidia-persistenced] host directory bound at /run/helix-host/nvidia-persistenced"
    fi
    return 0
}

helix_drop_persistenced_socket_mount
unset -f helix_drop_persistenced_socket_mount
