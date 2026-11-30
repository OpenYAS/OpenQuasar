#!/bin/sh
set -eu
root=$(mktemp -d)
cleanup() {
    sh "$root/station-release.sh" stop >/dev/null 2>&1 || :
    rm -rf "$root"
}
trap cleanup EXIT
cp deployments/station-release.sh "$root/station-release.sh"
printf 'device_id: fixture\nmode: mock\nsmart_home:\n  provider: none\n' > "$root/client.yaml"

config_hash=$(sha256sum "$root/client.yaml" | cut -d ' ' -f 1)
stage=.openquasar-client-fixture.stage
printf 'incomplete' > "$root/$stage"
if sh "$root/station-release.sh" install "$stage" wrong 999 > "$root/trace" 2>&1; then
    echo 'installer accepted truncated input' >&2
    exit 1
fi
grep -q 'staging size mismatch' "$root/trace"
if sh "$root/station-release.sh" install "$stage" wrong 10 > "$root/trace" 2>&1; then
    echo 'installer accepted incorrect checksum' >&2
    exit 1
fi
grep -q 'staging SHA-256 mismatch' "$root/trace"
test ! -e "$root/openquasar-client"
test ! -e "$root/.client-release-lock"
echo 'PASS: corrupt staging rejected before activation'

# Pre-staging check-space must fail cleanly when space cannot cover staging + margin.
if sh "$root/station-release.sh" check-space 99999999999999 > "$root/trace" 2>&1; then
    echo 'check-space unexpectedly accepted oversized image' >&2
    exit 1
fi
grep -q 'insufficient free space' "$root/trace"

# Even after pushing staging, install must fail with clear error if backup+margin exceeds free space.
if OPENQUASAR_MIN_FREE_KB=999999999999 sh "$root/station-release.sh" install "$stage" "$(sha256sum "$root/$stage" | cut -d ' ' -f 1)" 10 > "$root/trace" 2>&1; then
    echo 'install unexpectedly proceeded without free-space margin' >&2
    exit 1
fi
grep -q 'insufficient free space' "$root/trace"
test ! -e "$root/openquasar-client"
echo 'PASS: free-space pre-checks fail cleanly without leaving partial state'

# Verify prune-releases preserves active dir, at least one working rollback, non-working dirs, and non-release files.
prune_base="$root/prune-fixture"
mkdir -p "$prune_base/release-old" "$prune_base/release-mid" "$prune_base/release-new" "$prune_base/release-partial" "$prune_base/spotify/data"
printf '{"device":"keep"}\n' > "$prune_base/spotify/data/session.json"
printf '{"timers":[]}\n' > "$prune_base/timers.json"
cp deployments/station-release.sh "$prune_base/release-new/station-release.sh"
for rel in release-old release-mid release-new; do
    printf '#!/bin/sh\nexit 0\n' > "$prune_base/$rel/openquasar-client"
    chmod 755 "$prune_base/$rel/openquasar-client"
    printf 'device_id: %s\n' "$rel" > "$prune_base/$rel/client.yaml"
done
# Guarantee distinct timestamps oldest -> newest where supported.
touch -t 202601010101 "$prune_base/release-old"
touch -t 202601020101 "$prune_base/release-mid"
touch -t 202601030101 "$prune_base/release-new"

if sh "$prune_base/release-new/station-release.sh" prune-releases "$prune_base" 1 > "$root/trace" 2>&1; then
    echo 'prune-releases unexpectedly accepted keep_count=1' >&2
    exit 1
fi
grep -q 'keep_count must be >= 2' "$root/trace"

sh "$prune_base/release-new/station-release.sh" prune-releases "$prune_base" 2 > "$root/trace"
test ! -d "$prune_base/release-old"
test -d "$prune_base/release-mid"
test -d "$prune_base/release-new"
test -d "$prune_base/release-partial"
test -f "$prune_base/spotify/data/session.json"
test -f "$prune_base/timers.json"
# Calling again must keep both release-new and release-mid untouched.
sh "$prune_base/release-new/station-release.sh" prune-releases "$prune_base" 2 > "$root/trace"
test -d "$prune_base/release-mid"
test -d "$prune_base/release-new"
echo 'PASS: prune-releases keeps active + rollback + user data safe'

if [ "$#" -eq 0 ]; then
    exit 0
fi

install_stage() {
    checksum=$(sha256sum "$root/$stage" | cut -d ' ' -f 1)
    size=$(wc -c < "$root/$stage" | tr -d '[:space:]')
    sh "$root/station-release.sh" install "$stage" "$checksum" "$size"
}

cp "$1" "$root/$stage"
install_stage
expected=$(sha256sum "$root/openquasar-client" | cut -d ' ' -f 1)
initial_pid=$(cat "$root/client.pid")
cp "$1" "$root/$stage"
install_stage
old_pid=$(cat "$root/client.pid")
test "$old_pid" != "$initial_pid"
test "$(sha256sum "$root/client.yaml" | cut -d ' ' -f 1)" = "$config_hash"
echo 'PASS: repeated installation preserved client.yaml'

# Correct size and checksum, but the candidate cannot start.
printf 'invalid executable\n' > "$root/$stage"
if install_stage > "$root/trace" 2>&1; then
    echo 'broken client unexpectedly passed health' >&2
    exit 1
fi
grep -q 'previous binary restored and healthy' "$root/trace"
new_pid=$(cat "$root/client.pid")
test "$new_pid" != "$old_pid"
test "$(sha256sum "/proc/$new_pid/exe" | cut -d ' ' -f 1)" = "$expected"
test "$(sha256sum "$root/openquasar-client" | cut -d ' ' -f 1)" = "$expected"
wget -q -T 2 -O /dev/null http://127.0.0.1:9850/api/v1/system/info
test "$(sha256sum "$root/client.yaml" | cut -d ' ' -f 1)" = "$config_hash"
echo 'PASS: failed activation rolled back to a verified healthy client'
