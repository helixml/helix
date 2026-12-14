#!/bin/bash
#
# start-zed-core.sh - Core Zed startup logic (shared between desktops)
#
# This script contains the common startup logic for all desktops.
# It should be sourced by desktop-specific start-zed-helix.sh scripts.
#
# Desktop-specific scripts must:
# 1. Set HELIX_DESKTOP_NAME (for logging, e.g., "Sway" or "Ubuntu GNOME")
# 2. Define launch_terminal() function
# 3. Optionally set ZED_EXTRA_FILES array (e.g., user guide)
# 4. Optionally define pre_zed_launch() hook
# 5. Source this script
# 6. Call start_zed_helix
#
# Required function to be defined by caller:
#   launch_terminal <title> <working_dir> <command...>
#       Launch a terminal window in background with given title, working dir, and command

# Define paths
WORK_DIR="$HOME/work"
COMPLETE_SIGNAL="$HOME/.helix-setup-complete"
FOLDERS_FILE="$HOME/.helix-zed-folders"
# Bash that runs in the agent CPU tier (see /etc/cont-init.d/16-cpu-tiers.sh).
AGENT_TIER_BASH=/usr/local/libexec/helix/agent-tier/bash

# Will be populated by read_zed_folders
ZED_FOLDERS=()

# =========================================
# Helper functions
# =========================================

launch_setup_terminal() {
    # The setup runs the project's .helix/startup.sh: agent work.
    launch_terminal "Helix Setup" "$WORK_DIR" "$AGENT_TIER_BASH" "$SHARED_SCRIPT_DIR/helix-workspace-setup.sh"
    TERMINAL_PID=$!
    echo "Setup terminal launched (PID $TERMINAL_PID)"
}

# Polls every 0.1s: setup usually takes 1-3s and this gate delays Zed's start.
# The terminal outlives the setup script (it stays open for debugging, and
# the script keeps it open on failure), so a dead terminal before the signal
# means the terminal exited early, e.g. when the Wayland compositor
# is not ready yet. It is relaunched once.
wait_for_setup_complete() {
    echo "Waiting for workspace setup to complete..."
    local POLLS=0
    local MAX_POLLS=3000  # 5 minutes max wait
    local RELAUNCHED=0

    while [ ! -f "$COMPLETE_SIGNAL" ]; do
        if ! kill -0 "$TERMINAL_PID" 2>/dev/null && [ ! -f "$COMPLETE_SIGNAL" ]; then
            if [ "$RELAUNCHED" -eq 1 ]; then
                echo "FATAL: Setup terminal failed to start after retry."
                exit 1
            fi
            echo "ERROR: Setup terminal (PID $TERMINAL_PID) exited before setup completed."
            echo "This usually means the Wayland compositor was not ready."
            echo "Retrying in 3 seconds..."
            sleep 3
            launch_setup_terminal
            RELAUNCHED=1
        fi
        sleep 0.1
        POLLS=$((POLLS + 1))
        if [ $((POLLS % 300)) -eq 0 ]; then
            echo "Still waiting for setup... ($((POLLS / 10)) seconds)"
        fi
        if [ $POLLS -ge $MAX_POLLS ]; then
            echo "FATAL: Workspace setup did not complete after $((MAX_POLLS / 10))s."
            echo "Check: cat /tmp/helix-workspace-setup.log"
            exit 1
        fi
    done

    echo "Setup complete"
    return 0
}

wait_for_zed_config() {
    echo "Waiting for Zed configuration..."
    local WAIT_COUNT=0
    local MAX_WAIT=30

    # We used to gate on the literal "default_model" string in settings.json
    # under the assumption that every Helix session routes inference through
    # a Helix-managed provider+model. That breaks two legitimate session
    # shapes:
    #
    #   1. Claude Code + subscription (helix-org workers and any zed_external
    #      app with runtime=claude_code, credentials=subscription). The Zed
    #      config writer deliberately leaves agent.default_model UNSET in this
    #      mode — the Claude CLI authenticates via OAuth and Helix doesn't
    #      route inference. See `useAgentModel = false` in zed_config.go.
    #
    #   2. Misconfigured / not-yet-configured agents. The Zed config writer
    #      also leaves default_model unset and emits a "misconfigured" flag
    #      so the chat UI can surface the actionable error. Blocking desktop
    #      bringup here just turns a recoverable agent-config issue into an
    #      opaque "Zed never connected" infra fault.
    #
    # The right gate is "settings.json has been written at least once" — that
    # signals the settings-sync-daemon has done one full pass. If a model
    # really is missing for inference, the error surfaces when the agent
    # tries to call out, which is where it belongs (visible to the end-user
    # in the chat) rather than hidden in desktop boot logs.
    while [ $WAIT_COUNT -lt $MAX_WAIT ]; do
        if [ -f "$HOME/.config/zed/settings.json" ] && [ -s "$HOME/.config/zed/settings.json" ]; then
            # File exists and is non-empty. The daemon writes atomically
            # (tempfile + rename in writeSettings()), so a non-empty file
            # means at least one full sync pass has happened.
            if grep -q '"default_model"' "$HOME/.config/zed/settings.json" 2>/dev/null; then
                echo "Zed configuration ready (default_model set — Helix-routed inference)"
            else
                echo "Zed configuration ready (no default_model — Claude subscription / non-routed inference)"
            fi
            return 0
        fi
        sleep 1
        WAIT_COUNT=$((WAIT_COUNT + 1))
        if [ $((WAIT_COUNT % 10)) -eq 0 ]; then
            echo "Still waiting for settings.json... ($WAIT_COUNT seconds)"
        fi
    done

    echo "FATAL: Zed settings not ready after ${MAX_WAIT}s. Settings-sync-daemon may have failed."
    echo "Check: ls -la $HOME/.config/zed/settings.json; journalctl -u settings-sync-daemon --no-pager -n 50"
    exit 1
}

# Prove the Helix MCP context servers are reachable before EVERY Zed launch.
#
# Zed hands the agent its MCP servers exactly once, on the ACP session/new
# request, and the agent (opencode, qwen, ...) connects to each one exactly
# once. There is no retry on either side: a server that fails to connect in
# that window stays "failed" for the whole session, its tools never enter the
# model's tool map, and every call the model makes returns "Model tried to call
# unavailable tool". Inference keeps working because it retries per turn, so
# the session looks healthy while the agent is silently tool-less.
#
# This runs per launch, not once at boot, because run_zed_restart_loop respawns
# Zed for the life of the container and the settings-sync-daemon's restartZed()
# deliberately uses that path to give the agent a fresh ACP session on an agent
# switch. Every one of those launches is another one-shot registration.
#
# The verdict is measured fresh by the daemon each time we ask. See
# design/2026-09-01-opencode-mcp-tools-unavailable.md and
# design/2026-10-01-desktops-under-load.md.
#
# This gate is the ONLY place that decides when MCP readiness has failed. When
# it gives up it reports through the daemon (/mcp-readiness/gave-up), which
# fails the user's turn with the gate's own verdict. It then keeps waiting at a
# slower cadence and launches Zed if the servers recover, so a slow desktop
# degrades to "late", never to "dead until someone restarts it".
#
# Two clocks, because "unreachable" and "not started yet" are different facts:
#   - 425 from the daemon: an in-container dependency (the desktop-bridge, which
#     serves helix-desktop) is still starting. Under CPU load the bridge binds
#     minutes after boot because it waits for the GNOME session. That time is
#     bounded by DEP_MAX_WAIT and does not consume the MCP budget.
#   - anything else: a context server is genuinely unreachable. Bounded by
#     MCP_MAX_WAIT, counted only while dependencies are up.
wait_for_mcp_endpoints() {
    local PORT="${SETTINGS_SYNC_PORT:-9877}"
    local URL="http://127.0.0.1:${PORT}/mcp-readiness"
    # Rides out a transient API/proxy blip once the desktop is up. Bounded,
    # because a session that cannot reach its own API is not going to fix
    # itself quickly and the user needs the error rather than a silent hang.
    local MCP_MAX_WAIT=180
    # How long the desktop-bridge may take to start listening. On a
    # CPU-saturated host GNOME alone has taken 2+ minutes to come up. Matches
    # the API's cold-start envelope (coldStartGracePeriod in
    # api/pkg/server/auto_wake_stuck_interactions.go, 5 min), after which the
    # API recreates a container whose agent never connected anyway.
    local DEP_MAX_WAIT=300
    # Wall-clock accounting, not attempt counts: each iteration can spend up to
    # the curl timeout plus the sleep.
    local MCP_WAITED=0
    local DEP_WAITED=0
    local REPORTED=0
    local LAST_REPORT=0
    local T0=0
    local DT=0
    local RESPONSE=""
    local STATUS=""
    local BODY=""
    local WAITING_FOR=""
    local WAITED=0

    echo "Checking Helix MCP context servers are reachable..."
    while true; do
        if [ "$REPORTED" -eq 1 ]; then
            sleep 10
        fi
        T0=$(date +%s)
        # Not curl -f: a non-200 carries the reason in its body and that is
        # exactly what we want to print. Status and body are captured together.
        RESPONSE=$(curl -sS --max-time 10 -w '\n%{http_code}' "$URL" 2>&1)
        STATUS=$(printf '%s' "$RESPONSE" | tail -n 1)
        BODY=$(printf '%s' "$RESPONSE" | sed '$d')
        if [ "$STATUS" = "200" ]; then
            echo "Helix MCP context servers reachable (waited ${DEP_WAITED}s for the desktop, ${MCP_WAITED}s for MCP)"
            return 0
        fi
        if [ "$REPORTED" -eq 1 ]; then
            if [ "$STATUS" = "425" ] || [ "$STATUS" = "000" ]; then
                WAITING_FOR="desktop-bridge"
                WAITED=$DEP_MAX_WAIT
            else
                WAITING_FOR="mcp"
                WAITED=$MCP_MAX_WAIT
            fi
            if ! printf '%s' "$BODY" | curl -sS --max-time 30 -X POST --data-binary @- \
                "http://127.0.0.1:${PORT}/mcp-readiness/gave-up?waiting_for=${WAITING_FOR}&waited=${WAITED}"; then
                echo "WARNING: could not re-report the MCP failure to the session"
            fi
            continue
        fi
        sleep 1
        DT=$(( $(date +%s) - T0 ))
        # 000: the daemon itself is not listening yet — also still starting.
        if [ "$STATUS" = "425" ] || [ "$STATUS" = "000" ]; then
            DEP_WAITED=$(( DEP_WAITED + DT ))
        else
            MCP_WAITED=$(( MCP_WAITED + DT ))
        fi
        if [ $(( DEP_WAITED + MCP_WAITED - LAST_REPORT )) -ge 10 ]; then
            LAST_REPORT=$(( DEP_WAITED + MCP_WAITED ))
            if [ "$STATUS" = "425" ] || [ "$STATUS" = "000" ]; then
                echo "Waiting for the desktop to start serving MCP... (${DEP_WAITED}s of ${DEP_MAX_WAIT}s): ${BODY}"
            else
                echo "Still waiting for MCP context servers... (${MCP_WAITED}s of ${MCP_MAX_WAIT}s): ${BODY}"
            fi
        fi

        if [ "$DEP_WAITED" -ge "$DEP_MAX_WAIT" ]; then
            WAITING_FOR="desktop-bridge"
            WAITED=$DEP_MAX_WAIT
        elif [ "$MCP_WAITED" -ge "$MCP_MAX_WAIT" ]; then
            WAITING_FOR="mcp"
            WAITED=$MCP_MAX_WAIT
        else
            continue
        fi

        echo "FATAL: Helix MCP context servers are not reachable from this container (waited ${WAITED}s for ${WAITING_FOR})."
        echo "Last verdict from ${URL}:"
        echo "  ${BODY}"
        echo "Starting the agent now would give it no Helix tools for the entire session;"
        echo "holding it back and reporting the failure. Zed will launch if they recover."
        echo "Check: HELIX_API_URL=${HELIX_API_URL:-UNSET}; the context_server urls in"
        echo "  $HOME/.config/zed/settings.json must resolve and connect from inside this container."
        if ! printf '%s' "$BODY" | curl -sS --max-time 30 -X POST --data-binary @- \
            "http://127.0.0.1:${PORT}/mcp-readiness/gave-up?waiting_for=${WAITING_FOR}&waited=${WAITED}"; then
            echo "WARNING: could not report the MCP failure to the session"
        fi
        REPORTED=1
    done
}

wait_for_claude_credentials() {
    # In Claude Code subscription mode, wait for the credentials file before
    # starting Zed. Claude Code's credential reader is memoized — if it starts
    # before the file exists, it caches null permanently and auth fails.
    # The settings-sync-daemon writes /tmp/helix-claude-subscription-mode when
    # subscription mode is active. API key mode doesn't need this wait.
    local MARKER_FILE="/tmp/helix-claude-subscription-mode"
    local CREDS_FILE="$HOME/.claude/.credentials.json"

    if [ ! -f "$MARKER_FILE" ]; then
        return 0
    fi

    # Setup token mode: CLAUDE_CODE_OAUTH_TOKEN is injected via env var in Zed settings,
    # no credentials file needed. The daemon writes a separate marker for this.
    local SETUP_TOKEN_MARKER="/tmp/helix-claude-setup-token-mode"
    if [ -f "$SETUP_TOKEN_MARKER" ]; then
        echo "Claude Code setup token mode (no credentials file needed)"
        return 0
    fi

    echo "Claude Code subscription mode, waiting for credentials file..."
    local WAIT_COUNT=0
    local MAX_WAIT=60

    while [ $WAIT_COUNT -lt $MAX_WAIT ]; do
        if [ -f "$CREDS_FILE" ] || [ -f "$SETUP_TOKEN_MARKER" ]; then
            echo "Claude credentials ready"
            return 0
        fi
        sleep 1
        WAIT_COUNT=$((WAIT_COUNT + 1))
        if [ $((WAIT_COUNT % 10)) -eq 0 ]; then
            echo "Still waiting for Claude credentials... ($WAIT_COUNT seconds)"
        fi
    done

    echo "FATAL: Claude credentials not ready after ${MAX_WAIT}s. Settings-sync-daemon may have failed."
    echo "Check: ls -la $CREDS_FILE; journalctl -u settings-sync-daemon --no-pager -n 50"
    exit 1
}

read_zed_folders() {
    ZED_FOLDERS=()
    if [ -f "$FOLDERS_FILE" ]; then
        while IFS= read -r folder; do
            if [ -n "$folder" ] && [ -d "$folder" ]; then
                ZED_FOLDERS+=("$folder")
            fi
        done < "$FOLDERS_FILE"
    fi

    # If no folders, setup failed - don't start Zed
    if [ ${#ZED_FOLDERS[@]} -eq 0 ]; then
        echo "ERROR: No folders to open - setup may have failed"
        echo "Check the setup terminal for errors"
        exit 1
    else
        echo "Opening Zed with ${#ZED_FOLDERS[@]} folder(s):"
        for folder in "${ZED_FOLDERS[@]}"; do
            echo "  - $(basename "$folder")"
        done
    fi
}

launch_acp_log_viewer() {
    if [ "$SHOW_ACP_DEBUG_LOGS" = "true" ] || [ -n "$HELIX_DEBUG" ]; then
        echo "Starting ACP log viewer..."
        launch_terminal "ACP Agent Logs" "$WORK_DIR" bash -c '
            echo "ACP Agent Log Viewer - Tailing Zed logs"
            echo ""
            while [ ! -d ~/.local/share/zed/logs ]; do sleep 1; done
            tail -F ~/.local/share/zed/logs/*.log 2>/dev/null
        '
    fi
}

# Persisted Zed workspaces remember every editor tab opened by ACP tool calls
# across restarts. Over long-lived sessions, dozens of scratch files outside
# the workspace roots accumulate and cause Zed to spawn a separate language
# server (e.g. basedpyright, ruff, eslint) per directory on every boot.
# Clearing only Editor items keeps workspaces, panes, and ACP threads intact.
clear_zed_editor_tabs() {
    command -v python3 >/dev/null 2>&1 || return 0

    local db_root="$HOME/.local/share/zed/db"
    [ -d "$db_root" ] || return 0

    python3 - "$db_root" << 'EOF' || true
import glob
import os
import sqlite3
import sys

db_root = sys.argv[1]
for db_path in sorted(glob.glob(os.path.join(db_root, "*", "db.sqlite"))):
    try:
        con = sqlite3.connect(db_path, timeout=5.0)
        try:
            con.execute("PRAGMA foreign_keys = ON")
            tables = {
                row[0]
                for row in con.execute(
                    "SELECT name FROM sqlite_master WHERE type = 'table'"
                )
            }
            removed_editors = 0
            removed_items = 0
            for tbl in ("editor_selections", "editor_folds", "editors"):
                if tbl in tables:
                    cur = con.execute(f"DELETE FROM {tbl}")
                    if tbl == "editors":
                        removed_editors = cur.rowcount
            if "items" in tables:
                cur = con.execute("DELETE FROM items WHERE kind = 'Editor'")
                removed_items = cur.rowcount
            con.commit()
            if removed_editors > 0 or removed_items > 0:
                print(
                    f"Cleared {max(removed_editors, removed_items)} persisted Zed editor tab(s) from {db_path}"
                )
        finally:
            con.close()
    except (sqlite3.Error, OSError) as exc:
        print(f"Warning: failed to clear Zed editor tabs in {db_path}: {exc}", file=sys.stderr)
EOF
}

run_zed_restart_loop() {
    echo "Starting Zed with auto-restart loop..."

    # Trap signals to prevent script exit when Zed is closed
    trap 'echo "Caught signal, continuing restart loop..."' 15 2 1

    while true; do
        # Every launch is a fresh ACP session and therefore a fresh one-shot
        # MCP registration by the agent. Re-verify before each one.
        wait_for_mcp_endpoints
        # Re-read: settings-sync-daemon appends repos hot-plugged mid-session.
        read_zed_folders
        clear_zed_editor_tabs
        echo "Launching Zed..."
        # Zed's UI stays in the display tier. Zed starts ACP agents, MCP
        # servers, terminals and tasks through $SHELL, which puts them and
        # everything they spawn in the agent tier.
        # ZED_EXTRA_FILES can be set by desktop-specific script (e.g., user guide)
        if [ "${HELIX_HEADLESS}" = "1" ]; then
            SHELL="$AGENT_TIER_BASH" /zed-build/zed --headless "${ZED_FOLDERS[@]}" "${ZED_EXTRA_FILES[@]}" || true
        else
            SHELL="$AGENT_TIER_BASH" /zed-build/zed "${ZED_FOLDERS[@]}" "${ZED_EXTRA_FILES[@]}" || true
        fi
        echo "Zed exited, restarting in 2 seconds..."
        sleep 2
    done
}

# =========================================
# Main startup sequence
# =========================================

start_zed_helix() {
    echo "========================================="
    echo "Helix Agent Startup (${HELIX_DESKTOP_NAME:-Unknown}) - $(date)"
    echo "========================================="
    echo ""

    # HELIX_SKIP_ZED=1 skips Zed and workspace setup entirely
    # Used for login-only sessions (e.g., Claude OAuth login)
    if [ "$HELIX_SKIP_ZED" = "1" ]; then
        echo "HELIX_SKIP_ZED=1 - skipping Zed and workspace setup"
        # Touch the complete signal so settings-sync-daemon doesn't wait
        touch "$COMPLETE_SIGNAL"
        exit 0
    fi

    # Prevent duplicate Zed instances after compositor crash/restart
    # The compositor's exec command runs again on restart, but we're already running
    ZED_LOCK_FILE="/tmp/helix-zed-startup.lock"
    if [ -f "$ZED_LOCK_FILE" ]; then
        OLD_PID=$(cat "$ZED_LOCK_FILE" 2>/dev/null)
        if [ -n "$OLD_PID" ] && kill -0 "$OLD_PID" 2>/dev/null; then
            echo "Zed startup already running (PID $OLD_PID) - exiting duplicate"
            exit 0
        fi
        echo "Stale lock file found, removing..."
        rm -f "$ZED_LOCK_FILE"
    fi
    echo $$ > "$ZED_LOCK_FILE"
    trap 'rm -f "$ZED_LOCK_FILE"' EXIT

    # Clean up old signal files
    rm -f "$COMPLETE_SIGNAL" "$FOLDERS_FILE"

    # Check if Zed binary exists
    if [ ! -f "/zed-build/zed" ]; then
        echo "Zed binary not found at /zed-build/zed - cannot start Zed agent"
        exit 1
    fi

    # Find shared scripts (check /usr/local/bin first, then dev path)
    SHARED_SCRIPT_DIR="/usr/local/bin"
    if [ ! -f "$SHARED_SCRIPT_DIR/helix-workspace-setup.sh" ]; then
        SHARED_SCRIPT_DIR="/helix-dev/shared"
    fi
    if [ ! -f "$SHARED_SCRIPT_DIR/helix-workspace-setup.sh" ]; then
        echo "ERROR: helix-workspace-setup.sh not found!"
        echo "Checked: /usr/local/bin and /helix-dev/shared"
        exit 1
    fi

    echo "Using shared scripts from: $SHARED_SCRIPT_DIR"
    echo ""

    # Ensure work directory exists
    mkdir -p "$WORK_DIR"

    # =========================================
    # Step 1: Run workspace setup in terminal (BLOCKS until complete)
    # =========================================
    # The setup terminal runs:
    # - Git configuration
    # - Repository cloning (shows errors if clone fails)
    # - Branch checkout
    # - Startup script (if exists)
    # - Stays open as bash shell for debugging
    echo "Launching setup terminal..."
    launch_setup_terminal

    wait_for_setup_complete

    # =========================================
    # Step 2: Wait for Zed configuration
    # =========================================
    wait_for_zed_config

    # =========================================
    # Step 2b: Wait for Claude credentials (if using Claude Code)
    # =========================================
    wait_for_claude_credentials

    # =========================================
    # Step 3: Launch Zed
    # =========================================
    read_zed_folders

    # Call optional pre-launch hook (desktop-specific setup like env vars, extra files)
    if type pre_zed_launch &>/dev/null; then
        pre_zed_launch
    fi

    launch_acp_log_viewer
    run_zed_restart_loop
}
