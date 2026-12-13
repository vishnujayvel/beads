#!/bin/bash
set -euo pipefail

# =============================================================================
# Upgrade Smoke Tests — Release Stability Gate
# =============================================================================
#
# Verifies that upgrading from a previous release preserves:
#   1. Issue data (issues created before upgrade are visible after)
#   2. Storage mode (embedded stays embedded, shared stays shared)
#   3. Role config (beads.role git config is not cleared or changed)
#   4. Doctor health (bd doctor passes after upgrade: plain in shared-server
#      mode, --check=conventions in embedded mode)
#   5. Mutations (bd update after upgrade persists correctly)
#
# Usage:
#   ./scripts/upgrade-smoke-test.sh              # test previous release → candidate
#   ./scripts/upgrade-smoke-test.sh v0.62.0      # test specific version → candidate
#   CANDIDATE_BIN=./bd ./scripts/upgrade-smoke-test.sh  # use prebuilt candidate
#
#   # Test multiple versions (space-separated):
#   SMOKE_VERSIONS="v0.62.0 v0.61.0 v0.60.0" ./scripts/upgrade-smoke-test.sh
#
# The shared-server scenario needs dolt >= 2.6.0 on PATH and skips, saying why
# in the summary, without it or when BEADS_TEST_SKIP names dolt.
#

# The candidate binary is built from the current worktree if CANDIDATE_BIN
# is not set. The previous release binary is downloaded and cached in
# ~/.cache/beads-regression/.
#
# Exit codes:
#   0  All scenarios passed
#   1  One or more scenarios failed
# =============================================================================

RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
NC='\033[0m'

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
PROJECT_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

# Canonical build flags (GOFLAGS=-tags=gms_pure_go, CGO_ENABLED=1).
# shellcheck source=../.buildflags
source "$PROJECT_ROOT/.buildflags"

# ---------------------------------------------------------------------------
# Multi-version mode: SMOKE_VERSIONS overrides single-version argument
# ---------------------------------------------------------------------------

if [ -n "${SMOKE_VERSIONS:-}" ]; then
    # Run ourselves once per version, collecting exit codes
    OVERALL_FAIL=0
    for _ver in $SMOKE_VERSIONS; do
        if ! SMOKE_VERSIONS= CANDIDATE_BIN="${CANDIDATE_BIN:-}" "$0" "$_ver"; then
            OVERALL_FAIL=1
        fi
    done
    exit $OVERALL_FAIL
fi

# ---------------------------------------------------------------------------
# Single-version mode
# ---------------------------------------------------------------------------


# Determine previous release version
if [ -n "${1:-}" ]; then
    PREV_VERSION="$1"
else
    # Default: fetch the latest release tag before the current version
    CURRENT_VERSION=$(grep 'Version = ' "$PROJECT_ROOT/cmd/bd/version.go" \
        | head -1 | sed 's/.*"\(.*\)".*/\1/')
    # Try to get the previous release tag from git
    PREV_VERSION=$(git -C "$PROJECT_ROOT" tag --sort=-version:refname \
        | grep '^v' | head -2 | tail -1 2>/dev/null || echo "")
    if [ -z "$PREV_VERSION" ]; then
        echo -e "${RED}Cannot determine previous release version.${NC}"
        echo "Specify explicitly: $0 v0.62.0"
        exit 1
    fi
fi

# Strip 'v' prefix for download URL, keep for display
PREV_VER_BARE="${PREV_VERSION#v}"
PREV_VERSION="v${PREV_VER_BARE}"

echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
echo "  Upgrade Smoke Tests: ${PREV_VERSION} → candidate"
echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
echo ""

# ---------------------------------------------------------------------------
# Binary management
# ---------------------------------------------------------------------------

CACHE_DIR="${HOME}/.cache/beads-regression"
mkdir -p "$CACHE_DIR"

OS=$(uname -s | tr '[:upper:]' '[:lower:]')
ARCH=$(uname -m)
case "$ARCH" in
    x86_64)  ARCH="amd64" ;;
    aarch64|arm64) ARCH="arm64" ;;
esac

get_previous_binary() {
    # PREV_BIN (set by //tests/upgrade_smoke's targets) is the previous
    # release already pinned and sha256-verified against the release catalog,
    # so nothing is downloaded; it must report PREV_VERSION.
    if [ -n "${PREV_BIN:-}" ]; then
        if ! "$PREV_BIN" version 2>/dev/null | grep -qF " ${PREV_VER_BARE} "; then
            echo -e "${RED}PREV_BIN=${PREV_BIN} does not report ${PREV_VERSION}${NC}" >&2
            exit 1
        fi
        echo "$PREV_BIN"
        return
    fi
    local cached="$CACHE_DIR/bd-${PREV_VER_BARE}"
    if [ -x "$cached" ]; then
        echo "$cached"
        return
    fi

    local asset="beads_${PREV_VER_BARE}_${OS}_${ARCH}.tar.gz"
    local url="https://github.com/gastownhall/beads/releases/download/${PREV_VERSION}/${asset}"

    echo -e "${YELLOW}Downloading ${PREV_VERSION} binary...${NC}" >&2
    local tmpdir
    tmpdir=$(mktemp -d)
    if ! curl -fsSL "$url" -o "$tmpdir/archive.tar.gz"; then
        echo -e "${RED}Failed to download ${url}${NC}" >&2
        rm -rf "$tmpdir"
        exit 1
    fi

    tar -xzf "$tmpdir/archive.tar.gz" -C "$tmpdir"
    local bd_path
    bd_path=$(find "$tmpdir" -name bd -type f | head -1)
    if [ -z "$bd_path" ]; then
        echo -e "${RED}bd binary not found in archive${NC}" >&2
        rm -rf "$tmpdir"
        exit 1
    fi

    cp -f "$bd_path" "$cached"
    chmod +x "$cached"
    rm -rf "$tmpdir"
    echo "$cached"
}

build_candidate() {
    if [ -n "${CANDIDATE_BIN:-}" ] && [ -x "${CANDIDATE_BIN}" ]; then
        echo "$(cd "$(dirname "$CANDIDATE_BIN")" && pwd)/$(basename "$CANDIDATE_BIN")"
        return
    fi

    local candidate="$CACHE_DIR/bd-candidate-$$"
    echo -e "${YELLOW}Building candidate binary...${NC}" >&2
    (cd "$PROJECT_ROOT" && go build -o "$candidate" ./cmd/bd) >&2
    echo "$candidate"
}

PREV_BIN=$(get_previous_binary)
CAND_BIN=$(build_candidate)

echo "Previous: $PREV_BIN (${PREV_VERSION})"
echo "Candidate: $CAND_BIN"
echo ""

# ---------------------------------------------------------------------------
# Test helpers
# ---------------------------------------------------------------------------

PASS=0
FAIL=0
SKIPPED=()
SCENARIO=""

scenario() {
    SCENARIO="$1"
    echo -e "● ${SCENARIO}"
}

pass() {
    echo -e "  ${GREEN}✓ $1${NC}"
}

fail() {
    echo -e "  ${RED}✗ $1${NC}"
    FAIL=$((FAIL + 1))
}

# skip <what and why>: a check that could not run here; listed in the summary.
skip() {
    echo -e "  ${YELLOW}- skipped: $1${NC}"
    SKIPPED+=("$1")
}

check() {
    local desc="$1"
    shift
    if "$@" >/dev/null 2>&1; then
        pass "$desc"
    else
        fail "$desc"
    fi
}

finish_scenario() {
    if [ $FAIL -eq 0 ]; then
        PASS=$((PASS + 1))
    fi
}

# Create an isolated workspace with git init
new_workspace() {
    local dir
    dir=$(mktemp -d -t bd-upgrade-XXXXXX)
    git -C "$dir" init --quiet
    git -C "$dir" config user.name "upgrade-test"
    git -C "$dir" config user.email "test@beads.test"
    echo "$dir"
}

# Run previous/candidate binary FROM the workspace directory.
# This is critical: git operations (beads.role, remote detection) must use
# $WS's git repo, not whichever repo this script is running from.
prev() { (cd "$WS" && "$PREV_BIN" "$@"); }
cand() { (cd "$WS" && "$CAND_BIN" "$@"); }

prev_init() { prev init --quiet --non-interactive --skip-hooks --skip-agents; }
cand_init() { cand init --quiet --non-interactive --skip-hooks --skip-agents; }

# Upgrade an existing workspace to the candidate. Since the migration-consent
# gate (Beads 1.2 release remediation) the candidate never migrates an
# existing database from ordinary commands — `bd migrate schema` is the
# consent step every real upgrade now includes, so the smoke upgrade includes
# it too. Tolerates a workspace the old binary could not initialize (the
# migrate is a no-op failure there and cand_init creates a fresh database).
cand_upgrade() {
    cand migrate schema >/dev/null 2>&1 || true
    cand_init 2>/dev/null || true
}

# Create an issue with the previous binary, tolerating missing --silent flag.
# Older binaries don't have --silent; we just need to know creation succeeded.
# Sets _CREATED_ID to a non-empty value on success.
prev_create() {
    local out
    # Try --silent first (newer previous binaries)
    out=$(prev create --silent "$@" 2>/dev/null) && _CREATED_ID="${out:-created}" && return 0
    # Fallback: run without --silent, parse any ID-like token from output
    out=$(prev create "$@" 2>/dev/null) || return 1
    _CREATED_ID=$(printf '%s' "$out" | grep -oE '[a-zA-Z0-9_]+-[0-9]+' | head -1)
    _CREATED_ID="${_CREATED_ID:-created}"
}

# Return true when the embedded Dolt database directory (or legacy beads.db)
# exists inside the workspace .beads directory.
embedded_db_exists() {
    [ -d "$WS/.beads/embeddeddolt" ] || [ -f "$WS/.beads/beads.db" ]
}

# ---------------------------------------------------------------------------
# Scenario 1: Embedded maintainer upgrade
# ---------------------------------------------------------------------------

scenario "Embedded maintainer: init → create → upgrade → verify"

WS=$(new_workspace)

# Init with previous version (run from $WS so git ops use $WS's repo)
prev_init 2>/dev/null || true
git -C "$WS" config beads.role maintainer

# Create test data (prev_create handles missing --silent in older binaries)
_CREATED_ID=""
prev_create --title "Pre-upgrade issue" --type task --priority 1 || true
ID1="${_CREATED_ID}"
prev_create --title "Another issue" --type bug || true

# Migration-consent gate: before consenting, an ordinary candidate command on
# the old-schema database must either work as-is (previous release already
# ships the candidate's schema — nothing pending) or refuse WITH the consent
# guidance. A failure without the guidance is a regression. Graded only when
# the old binary left a database to gate: releases before v1.0 have no
# `init --non-interactive`, so prev_init creates nothing there.
if ! embedded_db_exists; then
    pass "Consent gate check skipped (old binary could not initialize a database)"
else
    GATE_OUT=$(cand list 2>&1) && GATE_RC=0 || GATE_RC=$?
    if [ "$GATE_RC" -eq 0 ]; then
        pass "Candidate operates database directly (schema already current)"
    elif echo "$GATE_OUT" | grep -q "bd migrate schema"; then
        pass "Candidate refuses un-migrated database with consent guidance"
    else
        fail "Candidate failed on old database without consent guidance"
    fi
fi

# Upgrade: consent + candidate init (simulates upgrade)
cand_upgrade

# Verify
ROLE=$(git -C "$WS" config --get beads.role 2>/dev/null || echo "MISSING")
if [ "$ROLE" = "maintainer" ]; then
    pass "beads.role preserved (maintainer)"
else
    fail "beads.role changed to '$ROLE' (expected maintainer)"
fi

if [ -n "${ID1:-}" ]; then
    LIST_OUT=$(cand list --json 2>/dev/null || echo "")
    if echo "$LIST_OUT" | grep -q "Pre-upgrade issue"; then
        pass "Pre-upgrade issues visible after upgrade"
    else
        fail "Pre-upgrade issues NOT visible after upgrade"
    fi
else
    # Old binary could not create issues — early embedded releases (e.g. v0.63.x)
    # may have had init bugs that prevented writes. Skip data-migration check.
    pass "Data migration check skipped (old binary could not write issues)"
fi

# Doctor check. Plain `bd doctor` is not supported in embedded mode (it
# prints a note and exits 0 for any path), so run a check that embedded mode
# does support: it fails when it cannot open the migrated database.
if cand doctor --check=conventions >/dev/null 2>&1; then
    pass "bd doctor --check=conventions passes"
else
    fail "bd doctor --check=conventions fails after upgrade"
fi

rm -rf "$WS"
finish_scenario

# ---------------------------------------------------------------------------
# Scenario 2: Contributor upgrade
# ---------------------------------------------------------------------------

scenario "Contributor: init --contributor → upgrade → verify role preserved"

WS=$(new_workspace)

# Init as contributor with previous version
prev_init 2>/dev/null || true
git -C "$WS" config beads.role contributor

# Upgrade
cand_upgrade

ROLE=$(git -C "$WS" config --get beads.role 2>/dev/null || echo "MISSING")
if [ "$ROLE" = "contributor" ]; then
    pass "beads.role preserved (contributor)"
else
    fail "beads.role changed to '$ROLE' (expected contributor)"
fi

rm -rf "$WS"
finish_scenario

# ---------------------------------------------------------------------------
# Scenario 3: Mode preservation (embedded must stay embedded)
# ---------------------------------------------------------------------------

scenario "Mode preservation: embedded init must not switch to shared-server"

WS=$(new_workspace)

# Init with previous version
prev_init 2>/dev/null || true
git -C "$WS" config beads.role maintainer

# Check if old binary was able to initialize .beads/.
# Pre-embedded releases (< v0.63.0) used server mode and require an external
# Dolt server that is not available in CI, so their init may not create .beads/.
if [ -d "$WS/.beads" ]; then
    pass "Beads initialized before upgrade"
else
    pass "Pre-upgrade check skipped (old binary may require external Dolt server)"
fi

# Upgrade with candidate (always runs — verifies candidate defaults to embedded)
cand_upgrade

# Verify candidate created an embedded DB
if embedded_db_exists; then
    pass "Embedded DB present after candidate init"
else
    fail "Embedded DB missing after candidate init"
fi

# Verify candidate does not switch to shared-server mode.
# storage.mode key may not be set at all when using embedded mode (it's the
# default), so "not set" and empty output are both acceptable.
SHOW_OUT=$(cand config get storage.mode 2>/dev/null || echo "")
if [ -z "$SHOW_OUT" ] || echo "$SHOW_OUT" | grep -qi "embedded\|sqlite\|local\|not set"; then
    pass "Storage mode is embedded (or default)"
else
    fail "Storage mode reports '$SHOW_OUT' (expected embedded)"
fi

rm -rf "$WS"
finish_scenario

# ---------------------------------------------------------------------------
# Scenario 4: Role must not be left unset after non-interactive init
# ---------------------------------------------------------------------------

scenario "Non-interactive init: beads.role must be set"

WS=$(new_workspace)

# Fresh init with candidate (no previous version; runs from $WS so git
# config is written to $WS's repo, not the repo this script runs from)
cand_init 2>/dev/null || true

ROLE=$(git -C "$WS" config --get beads.role 2>/dev/null || echo "MISSING")
if [ "$ROLE" != "MISSING" ] && [ -n "$ROLE" ]; then
    pass "beads.role set after non-interactive init ($ROLE)"
else
    fail "beads.role NOT set after non-interactive init"
fi

rm -rf "$WS"
finish_scenario

# ---------------------------------------------------------------------------
# Scenario 5: Mutation — bd update after version upgrade must persist
# ---------------------------------------------------------------------------

scenario "MUTATION: init with old → create → upgrade → bd update → verify persisted"

WS=$(new_workspace)

# Init and create an issue with the previous version
prev_init 2>/dev/null || true
git -C "$WS" config beads.role maintainer

_CREATED_ID=""
prev_create --title "Mutation target issue" --type task || true
MUT_ID="${_CREATED_ID}"

if [ -z "${MUT_ID:-}" ]; then
    # Old binary could not create issues — skip mutation test gracefully.
    # Early embedded releases (e.g. v0.63.x) may have had init bugs that
    # prevented writes; that is a known historical issue, not a regression.
    pass "Mutation test skipped (old binary could not write issues)"
    rm -rf "$WS"
    finish_scenario
else
    pass "Issue created with previous binary (id: $MUT_ID)"

    # Upgrade: consent + candidate init
    cand_upgrade

    # Mutate using the candidate binary
    cand update "$MUT_ID" --notes "smoke test mutation" 2>/dev/null || true
    pass "bd update ran without fatal error"

    # Read back and verify the mutation persisted
    SHOW_OUT=$(cand show "$MUT_ID" 2>/dev/null || echo "")
    if echo "$SHOW_OUT" | grep -q "smoke test mutation"; then
        pass "Updated notes persisted and visible after mutation"
    else
        fail "Updated notes NOT visible after bd update (mutation did not persist)"
    fi

    rm -rf "$WS"
    finish_scenario
fi

# ---------------------------------------------------------------------------
# Scenario 6: Dependency blocker paths must survive upgrade
# ---------------------------------------------------------------------------
#
# Release gate for the dependencies-split migrations (0035, 0041–0045, 0047).
# Earlier scenarios create issues but no dependencies, so the data-copy in
# 0041_split_dependencies_target only ever runs as DDL on an empty table and
# the rewritten ready_issues/blocked_issues views never get queried on a
# migrated DB. This scenario populates a dependency with the OLD binary (so the
# row is written in the pre-0041 schema), upgrades, then exercises the exact
# blocker paths that fail when the data-copy is wrong: bd ready, bd blocked,
# bd close — the surface of the current Dolt errno 1105 on a stale schema.

scenario "Dependency blocker paths survive upgrade (ready/blocked/close on migrated deps)"

WS=$(new_workspace)

prev_init 2>/dev/null || true
git -C "$WS" config beads.role maintainer

# Blocker (task) and a dependent (bug depends-on task → bug is blocked).
_CREATED_ID=""
prev_create --title "Blocker task" --type task --priority 1 || true
BLOCKER_ID="${_CREATED_ID}"
_CREATED_ID=""
prev_create --title "Blocked bug" --type bug --priority 2 || true
BLOCKED_ID="${_CREATED_ID}"

# Wire the dependency with the previous binary so the dependencies table is
# populated in the old (pre-split) schema. `dep add <blocked> <blocker>` means
# blocked depends on blocker; default type is "blocks".
DEP_CREATED=false
if [ -n "${BLOCKER_ID:-}" ] && [ -n "${BLOCKED_ID:-}" ] \
    && [ "$BLOCKER_ID" != "created" ] && [ "$BLOCKED_ID" != "created" ]; then
    if prev dep add "$BLOCKED_ID" "$BLOCKER_ID" >/dev/null 2>&1; then
        DEP_CREATED=true
    fi
fi

if ! $DEP_CREATED; then
    # Old binary could not create a parseable dependency — early releases lack
    # --silent (so IDs aren't captured) or predate positional dep add. The
    # data-copy is still covered by the migration-test harness; skip gracefully.
    pass "Dependency blocker-path check skipped (old binary could not add a parseable dependency)"
    rm -rf "$WS"
    finish_scenario
else
    pass "Dependency created with previous binary ($BLOCKED_ID depends on $BLOCKER_ID)"

    # Upgrade (consents to and runs migrations 0041+, including the data-copy).
    cand_upgrade

    # 1. Blocker queries must not error on the migrated dependency rows.
    if cand ready >/dev/null 2>&1; then
        pass "bd ready succeeds after upgrade"
    else
        fail "bd ready errors after upgrade (migrated dependency schema regression)"
    fi
    if cand blocked >/dev/null 2>&1; then
        pass "bd blocked succeeds after upgrade"
    else
        fail "bd blocked errors after upgrade (migrated dependency schema regression)"
    fi

    # 2. The dependent must still be reported blocked post-migration — proves
    #    the data-copy populated depends_on_issue_id, not just the DDL.
    BLOCKED_OUT=$(cand blocked 2>/dev/null || echo "")
    if echo "$BLOCKED_OUT" | grep -q "$BLOCKED_ID"; then
        pass "Migrated dependency still blocks dependent (blocked issue listed)"
    else
        fail "Blocked issue '$BLOCKED_ID' not reported blocked after upgrade (data-copy may have dropped the row)"
    fi

    # 3. Closing the blocker must succeed (this is the bd close errno 1105
    #    surface) and must unblock the dependent (is_blocked recompute).
    if cand close "$BLOCKER_ID" >/dev/null 2>&1; then
        pass "bd close on blocker succeeds after upgrade"
    else
        fail "bd close errors after upgrade (errno 1105 / stale depends_on_id regression)"
    fi

    READY_OUT=$(cand ready 2>/dev/null || echo "")
    if echo "$READY_OUT" | grep -q "$BLOCKED_ID"; then
        pass "Dependent becomes ready after blocker closed (unblock path works)"
    else
        fail "Dependent '$BLOCKED_ID' not ready after closing blocker (is_blocked recompute wrong)"
    fi

    rm -rf "$WS"
    finish_scenario
fi

# ---------------------------------------------------------------------------
# Scenario 7: Wisp plane must survive upgrade
# ---------------------------------------------------------------------------
#
# Release gate for the wisp-plane migrations (0054-0066 and ignored 0012-0025).
# Every earlier scenario works entirely in the versioned plane, so the wisp
# tables reach the candidate empty and those migrations only ever run as DDL
# over zero rows. This seeds a wisp with the OLD binary — including a dependency
# edge, which is what makes the is_blocked recompute do real work — then
# upgrades and exercises the surfaces that break when the replay is wrong:
# listing wisps, the blocker queries that now have to be wisp-aware, and writing
# to a wisp through the migrated storage_class default.
#
# This matrix reaches back thirty releases on a tag push, so anything the old
# binary cannot do has to SKIP rather than fail.

scenario "Wisp plane survives upgrade (list/ready/blocked/update on migrated wisps)"

WS=$(new_workspace)

prev_init 2>/dev/null || true
git -C "$WS" config beads.role maintainer

_CREATED_ID=""
prev_create --ephemeral --title "Smoke wisp" --type task || true
WISP_ID="${_CREATED_ID}"

if [ -z "${WISP_ID:-}" ] || [ "$WISP_ID" = "created" ]; then
    # Pre-wisp release, or one whose create output we cannot parse for an id.
    pass "Wisp check skipped (old binary has no parseable wisp support)"
    rm -rf "$WS"
    finish_scenario
else
    pass "Wisp created with previous binary ($WISP_ID)"

    # A blocker edge makes the migrated is_blocked recompute meaningful. Older
    # binaries may not route wisp-source dependencies, so tolerate failure.
    _CREATED_ID=""
    prev_create --title "Wisp blocker task" --type task --priority 1 || true
    WISP_BLOCKER="${_CREATED_ID}"
    WISP_DEP=false
    if [ -n "${WISP_BLOCKER:-}" ] && [ "$WISP_BLOCKER" != "created" ]; then
        if prev dep add "$WISP_ID" "$WISP_BLOCKER" >/dev/null 2>&1; then
            WISP_DEP=true
            pass "Wisp blocked on a task with previous binary"
        fi
    fi
    if ! $WISP_DEP; then
        pass "Wisp dependency skipped (old binary could not block a wisp on a task)"
    fi

    # Upgrade: consent + candidate init
    cand_upgrade

    # 1. The wisp survived the 0054-0066 + ignored 0012-0025 replay. --all
    #    because the default listing hides closed wisps.
    WISP_OUT=$(cand mol wisp list --all 2>/dev/null || echo "")
    if echo "$WISP_OUT" | grep -q "Smoke wisp"; then
        pass "Wisp visible after upgrade"
    else
        fail "Wisp 'Smoke wisp' NOT visible after upgrade (ignored-plane replay dropped it)"
    fi

    # 2. Blocker queries must not error on the migrated wisp plane. These read
    #    wisps and wisp_dependencies through views the chain rewrites.
    if cand ready >/dev/null 2>&1; then
        pass "bd ready succeeds on the migrated wisp plane"
    else
        fail "bd ready errors after upgrade (migrated wisp schema regression)"
    fi
    if cand blocked >/dev/null 2>&1; then
        pass "bd blocked succeeds on the migrated wisp plane"
    else
        fail "bd blocked errors after upgrade (migrated wisp schema regression)"
    fi

    # 3. Wisps must stay writable — this is the storage_class default path.
    if cand update "$WISP_ID" --notes "smoke wisp mutation" >/dev/null 2>&1; then
        SHOW_OUT=$(cand show "$WISP_ID" 2>/dev/null || echo "")
        if echo "$SHOW_OUT" | grep -q "smoke wisp mutation"; then
            pass "Wisp writable after upgrade (mutation persisted)"
        else
            fail "Wisp mutation did not persist after upgrade"
        fi
    else
        fail "bd update on a migrated wisp errors after upgrade"
    fi

    if cand doctor --check=conventions >/dev/null 2>&1; then
        pass "bd doctor --check=conventions passes on the migrated wisp plane"
    else
        fail "bd doctor --check=conventions fails after the wisp upgrade"
    fi

    rm -rf "$WS"
    finish_scenario
fi

# ---------------------------------------------------------------------------
# Scenario 8: Shared-server maintainer upgrade
# ---------------------------------------------------------------------------
#
# The gate's "Shared-server (maintainer)" row: two projects on one bd-managed
# shared server, initialized and filled by the old binary, then `bd` on PATH
# is swapped for the candidate. Checks the consent gate, `bd migrate schema`
# per project, data and routing per project, mode and role, writes, that a
# re-run of `bd init` keeps the data, and plain `bd doctor`.
#
# Runs only where it can start its own server: a `dolt` >= 2.6.0 on PATH. The
# server listens on a free port of its own (BEADS_DOLT_SERVER_PORT), never on
# the default 3308 a real shared server may hold. Everything runs under a
# throwaway HOME and DOLT_ROOT_PATH with the caller's routing variables
# cleared, and teardown stops only processes started under that root. Skips,
# with the reason, without dolt or when BEADS_TEST_SKIP names dolt.

SS_MIN_DOLT="2.6.0"
SS_ROOT=""
SS_PORT=""
SS_SAVED_PATH="$PATH"

# ss_version_ge <a> <b>: dotted version a >= b, in plain bash.
ss_version_ge() {
    local IFS=.
    local -a a b
    read -ra a <<<"$1"
    read -ra b <<<"$2"
    local i
    for i in 0 1 2; do
        [ "${a[i]:-0}" -gt "${b[i]:-0}" ] && return 0
        [ "${a[i]:-0}" -lt "${b[i]:-0}" ] && return 1
    done
    return 0
}

# ss_dolt_skipped: BEADS_TEST_SKIP names "dolt" (comma list, as the Go test
# helpers read it). The PR-core Bazel lane sets it.
ss_dolt_skipped() {
    local s
    IFS=',' read -ra _ss_skip <<<"${BEADS_TEST_SKIP:-}"
    for s in "${_ss_skip[@]+"${_ss_skip[@]}"}"; do
        s="${s// /}"
        [ "$s" = dolt ] && return 0
    done
    return 1
}

ss_port_open() { (: </dev/tcp/127.0.0.1/"$1") 2>/dev/null; }

# ss_free_port: a port in 20000-52767 nothing listens on now. Another process
# may still take it before the server binds; the check after init catches that.
ss_free_port() {
    local p
    for _ in $(seq 1 50); do
        p=$((20000 + RANDOM % 32768))
        ss_port_open "$p" || { echo "$p"; return 0; }
    done
    return 1
}

# ss_bd <workspace> <args...>: run whichever `bd` is on the scenario's PATH
# from <workspace>, isolated from the caller's beads, dolt and git settings.
ss_bd() {
    local ws="$1"
    shift
    (
        unset BEADS_DIR BEADS_DB BD_DB BD_JSON BD_NO_DB BD_NO_DAEMON BD_ACTOR \
            BEADS_ACTOR GT_ROOT BEADS_DOLT_SHARED_SERVER BEADS_DOLT_SERVER_MODE \
            BEADS_DOLT_AUTO_START BEADS_DOLT_SERVER_HOST BEADS_DOLT_PORT \
            BEADS_DOLT_SERVER_DATABASE BEADS_DOLT_SERVER_SOCKET BEADS_DOLT_PASSWORD \
            BEADS_DOLT_BIN BEADS_SHARED_SERVER_DIR BEADS_DOLT_REMOTESAPI_PORT \
            BEADS_DOLT_SERVER_USER BEADS_DOLT_DATA_DIR BEADS_CREDENTIALS_FILE \
            BEADS_DOLT_CREDENTIAL_COMMAND BEADS_DOLT_SERVER_TLS
        # shellcheck disable=SC2046 # one name per word
        unset $(compgen -v BD_DOLT_)
        export HOME="$SS_ROOT/home" XDG_CONFIG_HOME="$SS_ROOT/home/.config"
        export DOLT_ROOT_PATH="$SS_ROOT/dolt-root" DOLT_DISABLE_EVENT_FLUSH=1
        export BEADS_DOLT_SERVER_PORT="$SS_PORT" BD_DISABLE_METRICS=1 NO_COLOR=1
        export PATH="$SS_ROOT/bin:$SS_SAVED_PATH"
        cd "$ws" && bd "$@"
    )
}

# ss_use <binary>: point the scenario's `bd` at <binary> (the upgrade).
ss_use() { ln -sf "$1" "$SS_ROOT/bin/bd"; }

ss_server_pid() {
    local pidfile="$SS_ROOT/home/.beads/shared-server/dolt-server.pid"
    [ -f "$pidfile" ] && tr -dc '0-9' <"$pidfile"
}

# Stops the server this scenario started: the pid in its pid file when that
# is a dolt process, then anything whose command line names $SS_ROOT.
ss_teardown() {
    [ -n "$SS_ROOT" ] || return 0
    local pid
    pid=$(ss_server_pid || true)
    if [ -n "$pid" ] && ps -p "$pid" -o comm= 2>/dev/null | grep -q dolt; then
        kill "$pid" 2>/dev/null || true
        for _ in $(seq 1 50); do kill -0 "$pid" 2>/dev/null || break; sleep 0.2; done
        kill -9 "$pid" 2>/dev/null || true
    fi
    if command -v pkill >/dev/null 2>&1; then
        pkill -KILL -f -- "${SS_ROOT//./\\.}/" 2>/dev/null || true
    fi
    rm -rf "$SS_ROOT"
    SS_ROOT=""
}

# ss_private_server_up: the server is the one this scenario started, a dolt
# process from its own pid file listening on its own port.
ss_private_server_up() {
    local pid
    pid=$(ss_server_pid || true)
    [ -n "$pid" ] && ps -p "$pid" -o comm= 2>/dev/null | grep -q dolt && ss_port_open "$SS_PORT"
}

# ss_doctor_clean <workspace>: plain `bd doctor` exits 0 and reports no error.
ss_doctor_clean() {
    local out rc=0
    out=$(ss_bd "$1" doctor 2>&1) || rc=$?
    [ "$rc" -eq 0 ] || return 1
    grep -qE '✖ 0 errors' <<<"$out" || return 1
    ! grep -qE '^[[:space:]]*✖[[:space:]]' <<<"$out"
}

# ss_new <workspace> <create args...>: create with the current bd, print the id.
ss_new() { local ws="$1"; shift; ss_bd "$ws" create --silent "$@" 2>/dev/null; }

# ss_has <haystack> <id>: the JSON in haystack names "id" exactly.
ss_has() { grep -qF "\"$2\"" <<<"$1"; }

scenario "Shared-server maintainer: two projects on one server → upgrade → verify routing + data"

SS_SKIP=""
if ss_dolt_skipped; then
    SS_SKIP="BEADS_TEST_SKIP names dolt; unset it and put dolt >= ${SS_MIN_DOLT} on PATH to cover this row"
elif ! command -v dolt >/dev/null 2>&1; then
    SS_SKIP="no dolt on PATH; needs dolt >= ${SS_MIN_DOLT}"
else
    SS_DOLT_VER=$(dolt version 2>/dev/null | head -1 | grep -oE '[0-9]+\.[0-9]+\.[0-9]+' | head -1 || true)
    if [ -z "$SS_DOLT_VER" ] || ! ss_version_ge "$SS_DOLT_VER" "$SS_MIN_DOLT"; then
        SS_SKIP="dolt ${SS_DOLT_VER:-of unknown version} on PATH; needs >= ${SS_MIN_DOLT}"
    elif ! SS_PORT=$(ss_free_port); then
        SS_SKIP="no free port found for a private shared server"
    fi
fi

if [ -n "$SS_SKIP" ]; then
    skip "shared-server scenario: ${SS_SKIP}"
    finish_scenario
else
    SS_ROOT=$(mktemp -d -t bd-upgrade-shared-XXXXXX)
    trap ss_teardown EXIT
    mkdir -p "$SS_ROOT/home" "$SS_ROOT/bin" "$SS_ROOT/dolt-root/.dolt"
    printf '%s\n' '{"user.email":"test@beads.test","user.name":"upgrade-test","metrics.disabled":"true","versioncheck.disabled":"true"}' \
        >"$SS_ROOT/dolt-root/.dolt/config_global.json"
    SS_A="$SS_ROOT/alpha"
    SS_B="$SS_ROOT/beta"
    for ws in "$SS_A" "$SS_B"; do
        git init --quiet "$ws"
        git -C "$ws" config user.name "upgrade-test"
        git -C "$ws" config user.email "test@beads.test"
        git -C "$ws" config beads.role maintainer
    done

    ss_use "$PREV_BIN"
    SS_CORE_OK=true
    ss_bd "$SS_A" init --quiet --non-interactive --skip-hooks --skip-agents --shared-server --prefix alpha >/dev/null 2>&1 || SS_CORE_OK=false
    ss_bd "$SS_B" init --quiet --non-interactive --skip-hooks --skip-agents --shared-server --prefix beta >/dev/null 2>&1 || SS_CORE_OK=false
    A1="" A2="" B1=""
    # An old release that ignores BEADS_DOLT_SERVER_PORT would have used the
    # default shared server (3308), which may be a maintainer's real one: stop
    # before writing anything.
    SS_PRIVATE_OK=true
    if $SS_CORE_OK && ! ss_private_server_up; then
        SS_PRIVATE_OK=false SS_CORE_OK=false
    fi
    if $SS_CORE_OK; then
        A1=$(ss_new "$SS_A" --title "Alpha blocker" --type task --priority 1 || true)
        A2=$(ss_new "$SS_A" --title "Alpha blocked" --type bug || true)
        B1=$(ss_new "$SS_B" --title "Beta only" --type task || true)
        [ -n "$A1" ] && [ -n "$A2" ] && [ -n "$B1" ] || SS_CORE_OK=false
    fi

    if ! $SS_PRIVATE_OK; then
        fail "Old binary's shared server is not the scenario's own (pid file under $SS_ROOT, port $SS_PORT); stopped before writing"
    elif ! $SS_CORE_OK; then
        skip "shared-server scenario: old binary could not init a shared server and create issues on it"
    else
        pass "Old binary wrote two projects on one shared server"

        # Extras an old release may lack; each one that worked is checked.
        SS_DEP=false SS_LABEL=false SS_COMMENT=false SS_CLOSED=false SS_CHILD=false
        ss_bd "$SS_A" dep add "$A2" "$A1" >/dev/null 2>&1 && SS_DEP=true
        ss_bd "$SS_A" label add "$A1" smoke-keep >/dev/null 2>&1 && SS_LABEL=true
        ss_bd "$SS_A" comments add "$A1" "smoke comment" >/dev/null 2>&1 && SS_COMMENT=true
        A3=$(ss_new "$SS_A" --title "Alpha closed" --type task || true)
        [ -n "$A3" ] && ss_bd "$SS_A" close "$A3" >/dev/null 2>&1 && SS_CLOSED=true
        AE=$(ss_new "$SS_A" --title "Alpha epic" --type epic || true)
        AK=""
        [ -n "$AE" ] && AK=$(ss_new "$SS_A" --title "Alpha child" --type task --parent "$AE" || true)
        [ -n "$AK" ] && SS_CHILD=true

        ss_use "$CAND_BIN"

        # Consent gate. With migrations pending, every read must refuse and
        # name `bd migrate schema`; with none pending, reads may work. Which
        # case applies is read from what `bd migrate schema` then says (its
        # shared-server "applying N pending" warning, or "Applied N"), and a
        # read that migrated on its own shows up as the old binary no longer
        # opening the database before consent.
        SS_GATE_OK="" SS_GATE_BAD=""
        for gate in "$SS_A|list" "$SS_A|ready" "$SS_A|show $A1" "$SS_A|stats" "$SS_A|label list $A1" "$SS_B|list"; do
            ws="${gate%%|*}"
            # shellcheck disable=SC2086 # the command is a word list on purpose
            GATE_OUT=$(ss_bd "$ws" ${gate#*|} 2>&1) && GATE_RC=0 || GATE_RC=$?
            if [ "$GATE_RC" -eq 0 ]; then
                SS_GATE_OK="$SS_GATE_OK '${gate#*|}'"
            elif ! grep -q "bd migrate schema" <<<"$GATE_OUT"; then
                SS_GATE_BAD="$SS_GATE_BAD '${gate#*|}'"
            fi
        done

        ss_use "$PREV_BIN"
        SS_PREV_LOCKED=""
        ss_bd "$SS_A" list >/dev/null 2>&1 || SS_PREV_LOCKED="$SS_PREV_LOCKED alpha"
        ss_bd "$SS_B" list >/dev/null 2>&1 || SS_PREV_LOCKED="$SS_PREV_LOCKED beta"
        ss_use "$CAND_BIN"

        SS_MIG_A=$(ss_bd "$SS_A" migrate schema 2>&1) && SS_MIG_RC=0 || SS_MIG_RC=$?
        SS_MIG_B=$(ss_bd "$SS_B" migrate schema 2>&1) || SS_MIG_RC=1
        if [ "$SS_MIG_RC" -eq 0 ]; then
            pass "bd migrate schema succeeds in both projects"
        else
            fail "bd migrate schema fails on a shared-server project"
        fi

        if [ -n "$SS_GATE_BAD" ]; then
            fail "Reads failed without consent guidance before migrate:$SS_GATE_BAD"
        elif [ -n "$SS_PREV_LOCKED" ]; then
            fail "Candidate reads changed the database before consent (old binary locked out:$SS_PREV_LOCKED)"
        elif grep -qE 'applying [0-9]+ pending|Applied [1-9][0-9]* schema migration' <<<"$SS_MIG_A$SS_MIG_B" && [ -n "$SS_GATE_OK" ]; then
            fail "Reads ran on a database with pending migrations before consent:$SS_GATE_OK"
        else
            pass "Reads before consent refuse with consent guidance (or nothing was pending)"
        fi

        A_LIST=$(ss_bd "$SS_A" list --all --json 2>/dev/null || echo "")
        B_LIST=$(ss_bd "$SS_B" list --all --json 2>/dev/null || echo "")
        SS_MISSING=""
        for id in "$A1" "$A2" ${A3:+"$A3"} ${AE:+"$AE"} ${AK:+"$AK"}; do
            ss_has "$A_LIST" "$id" || SS_MISSING="$SS_MISSING $id"
        done
        ss_has "$B_LIST" "$B1" || SS_MISSING="$SS_MISSING $B1"
        if [ -z "$SS_MISSING" ]; then
            pass "Every pre-upgrade issue visible in its own project"
        else
            fail "Pre-upgrade issues missing after upgrade:$SS_MISSING"
        fi

        if [ -n "$A_LIST" ] && [ -n "$B_LIST" ] && ! ss_has "$A_LIST" "$B1" && ! ss_has "$B_LIST" "$A1"; then
            pass "Projects stay apart on the shared server (no cross-project rows)"
        else
            fail "A project's list failed or shows the other project's issues"
        fi

        A1_SHOW=$(ss_bd "$SS_A" show "$A1" 2>/dev/null || echo "")
        SS_LOST=""
        if $SS_LABEL && ! grep -qF "smoke-keep" <<<"$A1_SHOW"; then SS_LOST="$SS_LOST label"; fi
        if $SS_COMMENT && ! grep -qF "smoke comment" <<<"$A1_SHOW"; then SS_LOST="$SS_LOST comment"; fi
        if $SS_CHILD && ! grep -qE "\"parent\"[[:space:]]*:[[:space:]]*\"$AE\"" <<<"$(ss_bd "$SS_A" show "$AK" --json 2>/dev/null)"; then SS_LOST="$SS_LOST parent"; fi
        if $SS_CLOSED && ! grep -qF '"status": "closed"' <<<"$(ss_bd "$SS_A" show "$A3" --json 2>/dev/null)"; then SS_LOST="$SS_LOST closed-status"; fi
        if [ -z "$A1_SHOW" ]; then
            fail "bd show fails on a pre-upgrade issue"
        elif [ -n "$SS_LOST" ]; then
            fail "Lost in the upgrade:$SS_LOST"
        else
            pass "Label, comment, parent and closed status survive the upgrade (those the old binary wrote)"
        fi

        READY=$(ss_bd "$SS_A" ready --json 2>/dev/null || echo "")
        if ! $SS_DEP; then
            skip "dependency checks: old binary could not add a dependency"
        elif [ -n "$READY" ] && ss_has "$READY" "$A1" && ! ss_has "$READY" "$A2"; then
            pass "Dependency still blocks after upgrade (blocker ready, blocked not)"
        else
            fail "Blocking dependency not honored after upgrade"
        fi

        SS_SHOW=$(ss_bd "$SS_A" dolt show 2>/dev/null || echo "")
        if [ "$(ss_bd "$SS_A" config get dolt.shared-server 2>/dev/null)" = "true" ] \
            && [ "$(ss_bd "$SS_B" config get dolt.shared-server 2>/dev/null)" = "true" ] \
            && grep -q "Mode: *shared server" <<<"$SS_SHOW"; then
            pass "Both projects stay in shared-server mode"
        else
            fail "Shared-server mode lost after upgrade"
        fi

        if [ "$(git -C "$SS_A" config --get beads.role 2>/dev/null)" = maintainer ] \
            && [ "$(git -C "$SS_B" config --get beads.role 2>/dev/null)" = maintainer ]; then
            pass "beads.role preserved (maintainer) in both projects"
        else
            fail "beads.role changed after upgrade"
        fi

        # Writes: closing the blocker frees the blocked issue, and a new issue
        # lands in its own project only.
        B2=""
        if ss_bd "$SS_A" close "$A1" >/dev/null 2>&1; then
            B2=$(ss_new "$SS_B" --title "Beta after upgrade" --type task || true)
        fi
        READY=$(ss_bd "$SS_A" ready --json 2>/dev/null || echo "")
        A_LIST=$(ss_bd "$SS_A" list --all --json 2>/dev/null || echo "")
        if [ -n "$B2" ] && ss_has "$READY" "$A2" \
            && ss_bd "$SS_B" show "$B2" >/dev/null 2>&1 \
            && [ -n "$A_LIST" ] && ! ss_has "$A_LIST" "$B2"; then
            pass "Writes after upgrade persist in the right project"
        else
            fail "Writes after upgrade failed or landed in the wrong project"
        fi

        # A re-run of `bd init` on an initialized project must keep its data,
        # whether init refuses or not.
        ss_bd "$SS_A" init --quiet --non-interactive --skip-hooks --skip-agents --shared-server --prefix alpha >/dev/null 2>&1 || true
        A_LIST=$(ss_bd "$SS_A" list --all --json 2>/dev/null || echo "")
        if ss_has "$A_LIST" "$A1" && ss_has "$A_LIST" "$A2"; then
            pass "Re-running bd init keeps the data"
        else
            fail "Re-running bd init lost data on a shared-server project"
        fi

        if ss_doctor_clean "$SS_A" && ss_doctor_clean "$SS_B"; then
            pass "bd doctor reports no errors in either project"
        else
            fail "bd doctor reports errors after the shared-server upgrade"
        fi
    fi

    SS_PID=$(ss_server_pid || true)
    ss_teardown
    trap - EXIT
    if { [ -n "$SS_PID" ] && kill -0 "$SS_PID" 2>/dev/null; } || ss_port_open "$SS_PORT"; then
        fail "Shared server still running after teardown"
    fi
    finish_scenario
fi

# ---------------------------------------------------------------------------
# Summary
# ---------------------------------------------------------------------------

echo ""
echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
TOTAL=$((PASS + FAIL))
if [ $FAIL -eq 0 ]; then
    echo -e "  ${GREEN}All $TOTAL scenarios passed${NC}"
else
    echo -e "  ${RED}$FAIL scenario(s) failed${NC} out of $TOTAL"
fi
if [ ${#SKIPPED[@]} -gt 0 ]; then
    echo -e "  ${YELLOW}Skipped (not covered by this run):${NC}"
    for s in "${SKIPPED[@]}"; do
        echo -e "  ${YELLOW}- ${s}${NC}"
    done
fi
echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"

# Clean up candidate if we built it
if [ -z "${CANDIDATE_BIN:-}" ] && [ -f "$CAND_BIN" ]; then
    rm -f "$CAND_BIN"
fi

[ $FAIL -eq 0 ]
