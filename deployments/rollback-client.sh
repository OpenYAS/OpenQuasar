#!/bin/sh
set -eu
DIR=$(cd "$(dirname "$0")" && pwd -P)
exec sh "$DIR/station-release.sh" rollback
