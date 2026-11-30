#!/bin/sh
set -eu

# All paths below belong to one explicitly selected release directory.
DIR=$(cd "$(dirname "$0")" && pwd -P)
TARGET="$DIR/openquasar-client"
BACKUP="$TARGET.backup"
PIDFILE="$DIR/client.pid"
HEALTH_URL='http://127.0.0.1:9850/api/v1/system/info'
MIN_FREE_KB="${OPENQUASAR_MIN_FREE_KB:-1024}"
LOG_MAX_BYTES="${OPENQUASAR_LOG_MAX_BYTES:-524288}"

fail() {
    echo "station-release: $*" >&2
    exit 1
}

require_uint() {
    case "$2" in
        ''|*[!0-9]*) fail "invalid $1: $2" ;;
    esac
}

digest() {
    sha256sum "$1" | cut -d ' ' -f 1
}

owned_path() {
    proc_pid="$1"
    exe_target="$2"
    case "$proc_pid" in
        ''|*[!0-9]*|0|1) return 1 ;;
    esac
    [ "$(readlink "/proc/$proc_pid/exe" 2>/dev/null)" = "$exe_target" ]
}

owned() {
    owned_path "$1" "$TARGET"
}

any_process_uses() {
    exe_target="$1"
    for exe in /proc/[0-9]*/exe; do
        if [ "$(readlink "$exe" 2>/dev/null)" = "$exe_target" ]; then
            return 0
        fi
    done
    return 1
}

bytes_to_kb() {
    echo $((($1 + 1023) / 1024))
}

file_size_bytes() {
    wc -c < "$1" | tr -d '[:space:]'
}

avail_kb() {
    { df -Pk "$1" 2>/dev/null || df -k "$1"; } | awk 'NR>1 && NF>=5 {v=$(NF-2)} END {if (v ~ /^[0-9]+$/) print v}'
}

check_space_for_install() {
    stage_bytes="$1"
    include_stage="$2"
    require_uint "min free KiB" "$MIN_FREE_KB"
    require_uint "staging size" "$stage_bytes"

    stage_kb=0
    if [ "$include_stage" = 1 ]; then
        stage_kb=$(bytes_to_kb "$stage_bytes")
    fi
    backup_kb=0
    if [ -f "$TARGET" ]; then
        backup_kb=$(bytes_to_kb "$(file_size_bytes "$TARGET")")
    fi
    need_kb=$((stage_kb + backup_kb + MIN_FREE_KB))
    avail=$(avail_kb "$DIR")
    [ -n "$avail" ] || fail "cannot determine available space for $DIR"
    if [ "$avail" -lt "$need_kb" ]; then
        fail "insufficient free space in $DIR (need ${need_kb} KiB: staging=${stage_kb} KiB, temp-backup=${backup_kb} KiB, margin=${MIN_FREE_KB} KiB; available ${avail} KiB)"
    fi
}

rotate_startup_log() {
    require_uint "log max bytes" "$LOG_MAX_BYTES"
    if [ -f "$DIR/client.log" ] && [ -s "$DIR/client.log" ]; then
        prev="$DIR/client.log.prev"
        if [ "$LOG_MAX_BYTES" -gt 0 ]; then
            log_bytes=$(file_size_bytes "$DIR/client.log")
            if [ "$log_bytes" -gt "$LOG_MAX_BYTES" ]; then
                tail -c "$LOG_MAX_BYTES" "$DIR/client.log" > "$prev.tmp" && mv -f "$prev.tmp" "$prev"
                rm -f "$DIR/client.log"
            else
                mv -f "$DIR/client.log" "$prev"
            fi
        else
            mv -f "$DIR/client.log" "$prev"
        fi
    fi
}

stop_client() {
    if [ -f "$PIDFILE" ]; then
        pid=$(cat "$PIDFILE") || return 1
        if owned "$pid"; then
            kill -TERM "$pid" || return 1
            for second in 1 2 3 4 5 6 7 8 9 10 11 12; do
                owned "$pid" || break
                sleep 1
            done
            if owned "$pid"; then
                echo "station-release: client did not stop after TERM" >&2
                return 1
            fi
        fi
    fi
    for exe in /proc/[0-9]*/exe; do
        if [ "$(readlink "$exe" 2>/dev/null)" = "$TARGET" ]; then
            echo "station-release: untracked client in this release directory" >&2
            return 1
        fi
    done
    rm -f "$PIDFILE"
}

start_client() {
    expected="$1"
    [ -f "$DIR/client.yaml" ] && [ -x "$TARGET" ] || return 1
    usage=$(command -v wget) && [ -n "$usage" ] || return 1
    # Prevent a different listener on the fixed local health port from
    # satisfying the probe for the candidate.
    if wget -q -T 2 -O /dev/null "$HEALTH_URL"; then
        echo "station-release: health port already in use" >&2
        return 1
    fi
    rotate_startup_log
    if "$TARGET" -h 2>&1 | grep -q -- '-log-file'; then
        nohup "$TARGET" -config "$DIR/client.yaml" -settings "$DIR/client.settings.json" \
            -auto-update=false -sdk-gateway 127.0.0.1:9850 \
            -log-file "$DIR/client.log" -log-max-bytes "$LOG_MAX_BYTES" \
            > "$DIR/client.err" 2>&1 < /dev/null &
    else
        nohup "$TARGET" -config "$DIR/client.yaml" -settings "$DIR/client.settings.json" \
            -auto-update=false -sdk-gateway 127.0.0.1:9850 > "$DIR/client.log" 2>&1 < /dev/null &
    fi
    pid=$!
    printf '%s\n' "$pid" > "$PIDFILE" || {
        kill -TERM "$pid" 2>/dev/null || :
        return 1
    }
    for second in 1 2 3 4 5 6 7 8 9 10; do
        if owned "$pid" && wget -q -T 2 -O /dev/null "$HEALTH_URL"; then
            [ "$(digest "/proc/$pid/exe")" = "$expected" ] && owned "$pid"
            return $?
        fi
        kill -0 "$pid" 2>/dev/null || return 1
        sleep 1
    done
    return 1
}

restore_client() {
    [ -f "$BACKUP" ] && [ -f "$BACKUP.sha256" ] || return 1
    expected=$(cat "$BACKUP.sha256") || return 1
    [ -n "$expected" ] && [ "$(digest "$BACKUP")" = "$expected" ] || return 1
    cp "$BACKUP" "$TARGET.restore" &&
        chmod 755 "$TARGET.restore" &&
        mv -f "$TARGET.restore" "$TARGET" &&
        start_client "$expected"
}

is_working_release_dir() {
    rel_dir="$1"
    [ -d "$rel_dir" ] && [ ! -L "$rel_dir" ] && [ -x "$rel_dir/openquasar-client" ] && [ -f "$rel_dir/client.yaml" ]
}

prune_releases() {
    base_dir="${1:-$(dirname "$DIR")}"
    keep_count="${2:-2}"
    dry_run="${3:-0}"
    [ -d "$base_dir" ] || fail "release base directory missing: $base_dir"
    base_dir=$(cd "$base_dir" && pwd -P)
    require_uint "keep count" "$keep_count"
    if [ "$keep_count" -lt 2 ]; then
        fail "keep_count must be >= 2 to preserve active release and at least one working rollback"
    fi

    # Enumerate only release-* directories newest-first. User data, spotify/, etc. are never matched.
    kept_working=0
    for cand in $(ls -1dt "$base_dir"/release-* 2>/dev/null || :); do
        [ -d "$cand" ] && [ ! -L "$cand" ] || continue
        cand_real=$(cd "$cand" && pwd -P)
        is_working=0
        if is_working_release_dir "$cand_real"; then
            is_working=1
        fi
        # Preserve current dir, any dir with a live running binary, non-working/custom dirs,
        # and the newest keep_count working releases.
        if [ "$cand_real" = "$DIR" ] || any_process_uses "$cand_real/openquasar-client"; then
            [ "$is_working" -eq 1 ] && kept_working=$((kept_working + 1))
            continue
        fi
        if [ "$is_working" -eq 0 ]; then
            continue
        fi
        if [ "$kept_working" -lt "$keep_count" ]; then
            kept_working=$((kept_working + 1))
            continue
        fi
        if [ "$dry_run" = "--dry-run" ] || [ "$dry_run" = "-n" ] || [ "$dry_run" = "1" ]; then
            echo "would-remove $cand_real"
        else
            rm -rf "$cand_real"
            echo "removed $cand_real"
        fi
    done
}

umask 077
LOCK="$DIR/.client-release-lock"
mkdir "$LOCK" 2>/dev/null || fail "another client operation holds the release lock"
trap 'rm -f "$LOCK/backup" "$LOCK/hash"; rmdir "$LOCK"' EXIT
trap 'exit 1' HUP INT TERM

case "${1:-}" in
    check-space)
        [ "$#" -eq 2 ] || fail "check-space requires candidate byte size"
        check_space_for_install "$2" 1
        ;;
    install)
        [ "$#" -eq 4 ] || fail "install requires staging name, SHA-256 and size"
        case "$2" in
            .openquasar-client-*.stage) ;;
            *) fail "invalid staging name" ;;
        esac
        case "$2" in */*) fail "invalid staging name" ;; esac
        stage="$DIR/$2"
        candidate_hash="$3"
        [ -f "$stage" ] && [ ! -L "$stage" ] || fail "staging file missing"
        [ "$(file_size_bytes "$stage")" = "$4" ] || fail "staging size mismatch"
        [ "$(digest "$stage")" = "$candidate_hash" ] || fail "staging SHA-256 mismatch"
        [ -f "$DIR/client.yaml" ] || fail "client.yaml is required"
        check_space_for_install "$4" 0
        command -v wget >/dev/null || fail "wget is required for the local health probe"
        chmod 755 "$stage"
        previous=false
        if [ -f "$TARGET" ]; then
            cp "$TARGET" "$LOCK/backup"
            expected=$(digest "$LOCK/backup")
            [ -n "$expected" ] || fail "cannot hash the previous binary"
            printf '%s\n' "$expected" > "$LOCK/hash"
            previous=true
        fi
        stop_client || fail "could not stop the owned client"
        if [ "$previous" = true ]; then
            mv -f "$LOCK/backup" "$BACKUP"
            mv -f "$LOCK/hash" "$BACKUP.sha256"
        fi
        mv -f "$stage" "$TARGET"
        if ! start_client "$candidate_hash"; then
            stop_client || fail "candidate failed health and could not be stopped"
            if [ "$previous" = true ]; then
                if restore_client; then
                    fail "candidate failed health, previous binary restored and healthy"
                fi
                stop_client || :
                fail "candidate failed health and rollback could not be verified"
            fi
            rm -f "$TARGET"
            fail "first installation failed health and the candidate was removed"
        fi
        ;;
    start)
        stop_client && start_client "$(digest "$TARGET")" || fail "client start failed"
        ;;
    stop)
        stop_client || fail "client stop failed"
        ;;
    rollback)
        stop_client && restore_client || fail "rollback failed or health was not verified"
        ;;
    prune-releases)
        shift
        prune_releases "$@"
        ;;
    *) fail "usage: station-release.sh check-space|install|start|stop|rollback|prune-releases" ;;
esac
