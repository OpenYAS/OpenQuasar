#!/bin/sh
set -eu
if [ "$#" -lt 1 ]; then
    echo 'usage: launch.sh BUNDLE [SOLOIST OPTIONS]' >&2
    exit 2
fi
root=$(CDPATH='' cd -- "$1" && pwd -P)
shift
loader=
for path in "$root/lib64/ld-linux-aarch64.so.1" "$root/lib64/ld-linux-armhf.so.3"; do
    [ -x "$path" ] || continue
    [ -z "$loader" ] || { echo 'multiple runtime loaders' >&2; exit 2; }
    loader=$path
done
[ -n "$loader" ] && [ -f "$root/bin/soloist" ] || { echo 'incomplete Soloist runtime' >&2; exit 2; }
unset LD_LIBRARY_PATH LD_PRELOAD LD_AUDIT APULSE_EXTERNAL_VOLUME
export APULSE_PLAYBACK_DEVICE=plug:default
export MALLOC_ARENA_MAX=1
if [ -d "$root/lib64/alsa-lib" ]; then
    export ALSA_PLUGIN_DIR="$root/lib64/alsa-lib"
fi
exec "$loader" --inhibit-cache --library-path "$root/lib64" "$root/bin/soloist" "$@"
