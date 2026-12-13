#!/bin/bash

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TEST_TMP=$(mktemp -d)
trap 'rm -rf "$TEST_TMP"' EXIT

export HOME="$TEST_TMP/home"
mkdir -p "$HOME/.local/share"

source "$SCRIPT_DIR/start-zed-core.sh"

# 1. Missing db directory is a clean no-op
clear_zed_editor_tabs

# 2. Symlinked ~/.local/share/zed (matches production .zed-state layout)
ZED_STATE="$TEST_TMP/work/.zed-state/local-share"
mkdir -p "$ZED_STATE/db/0-dev" "$ZED_STATE/db/0-minimal"
ln -s "$ZED_STATE" "$HOME/.local/share/zed"

python3 - "$ZED_STATE/db/0-dev/db.sqlite" "$ZED_STATE/db/0-minimal/db.sqlite" << 'EOF'
import sqlite3
import sys

full_db, minimal_db = sys.argv[1], sys.argv[2]

con = sqlite3.connect(full_db)
con.executescript("""
PRAGMA foreign_keys = ON;
CREATE TABLE workspaces (workspace_id INTEGER PRIMARY KEY, paths TEXT);
CREATE TABLE panes (pane_id INTEGER PRIMARY KEY, workspace_id INTEGER);
CREATE TABLE items (
    item_id INTEGER NOT NULL,
    workspace_id INTEGER NOT NULL,
    pane_id INTEGER NOT NULL,
    kind TEXT NOT NULL,
    position INTEGER NOT NULL,
    active INTEGER NOT NULL,
    PRIMARY KEY (item_id, workspace_id)
);
CREATE TABLE editors (
    item_id INTEGER NOT NULL,
    workspace_id INTEGER NOT NULL,
    buffer_path TEXT,
    PRIMARY KEY (item_id, workspace_id)
);
CREATE TABLE editor_selections (
    item_id INTEGER PRIMARY KEY,
    editor_id INTEGER NOT NULL,
    workspace_id INTEGER NOT NULL,
    FOREIGN KEY (editor_id, workspace_id) REFERENCES editors (item_id, workspace_id) ON DELETE CASCADE
);
CREATE TABLE editor_folds (
    item_id INTEGER PRIMARY KEY,
    editor_id INTEGER NOT NULL,
    workspace_id INTEGER NOT NULL,
    FOREIGN KEY (editor_id, workspace_id) REFERENCES editors (item_id, workspace_id) ON DELETE CASCADE
);
CREATE TABLE sidebar_threads (id TEXT PRIMARY KEY);

INSERT INTO workspaces VALUES (1, '/home/retro/work/repo');
INSERT INTO panes VALUES (1, 1);
INSERT INTO items VALUES (10, 1, 1, 'Editor', 0, 1);
INSERT INTO items VALUES (11, 1, 1, 'Editor', 1, 0);
INSERT INTO items VALUES (20, 1, 1, 'Terminal', 2, 0);
INSERT INTO editors VALUES (10, 1, '/tmp/scratch/a.py');
INSERT INTO editors VALUES (11, 1, '/home/retro/work/b.py');
INSERT INTO editor_selections VALUES (100, 10, 1);
INSERT INTO editor_folds VALUES (200, 11, 1);
INSERT INTO sidebar_threads VALUES ('thread-1');
""")
con.commit()
con.close()

# Minimal DB with only items table (missing editors/editor_folds/editor_selections)
con = sqlite3.connect(minimal_db)
con.executescript("""
CREATE TABLE items (item_id INTEGER PRIMARY KEY, kind TEXT NOT NULL);
INSERT INTO items VALUES (1, 'Editor');
INSERT INTO items VALUES (2, 'AgentPanel');
""")
con.commit()
con.close()
EOF

output=$(clear_zed_editor_tabs)
echo "$output" | grep -q "Cleared 2 persisted Zed editor tab(s)" || {
    echo "FAIL: expected log message for 0-dev, got: $output"
    exit 1
}

python3 - "$ZED_STATE/db/0-dev/db.sqlite" "$ZED_STATE/db/0-minimal/db.sqlite" << 'EOF'
import sqlite3
import sys

full_db, minimal_db = sys.argv[1], sys.argv[2]

con = sqlite3.connect(full_db)
assert con.execute("SELECT count(*) FROM editors").fetchone()[0] == 0
assert con.execute("SELECT count(*) FROM editor_selections").fetchone()[0] == 0
assert con.execute("SELECT count(*) FROM editor_folds").fetchone()[0] == 0
assert con.execute("SELECT count(*) FROM items WHERE kind = 'Editor'").fetchone()[0] == 0
assert con.execute("SELECT count(*) FROM items WHERE kind = 'Terminal'").fetchone()[0] == 1
assert con.execute("SELECT count(*) FROM workspaces").fetchone()[0] == 1
assert con.execute("SELECT count(*) FROM panes").fetchone()[0] == 1
assert con.execute("SELECT count(*) FROM sidebar_threads").fetchone()[0] == 1
con.close()

con = sqlite3.connect(minimal_db)
assert con.execute("SELECT count(*) FROM items WHERE kind = 'Editor'").fetchone()[0] == 0
assert con.execute("SELECT count(*) FROM items WHERE kind = 'AgentPanel'").fetchone()[0] == 1
con.close()
EOF

# 3. Second run is idempotent and silent
output2=$(clear_zed_editor_tabs)
[ -z "$output2" ] || { echo "FAIL: expected silent second run, got: $output2"; exit 1; }

echo "ok: persisted Zed editor tabs are cleared while preserving workspace and non-editor state"
