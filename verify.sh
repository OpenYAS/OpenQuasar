#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
LOCAL_TOOLCHAIN="$(cd "$SCRIPT_DIR/../.toolchains" 2>/dev/null && pwd || echo "")"

# Поиск Go: сначала явная переменная окружения, затем локальный тулчейн, затем PATH, затем абсолютный fallback
if [ -z "${GO:-}" ]; then
    if [ -n "$LOCAL_TOOLCHAIN" ] && [ -f "$LOCAL_TOOLCHAIN/go/bin/go.exe" ]; then
        GO="$LOCAL_TOOLCHAIN/go/bin/go.exe"
    elif [ -n "$LOCAL_TOOLCHAIN" ] && [ -f "$LOCAL_TOOLCHAIN/go/bin/go" ]; then
        GO="$LOCAL_TOOLCHAIN/go/bin/go"
    elif command -v go >/dev/null 2>&1; then
        GO="go"
    elif [ -f "R:/OpenYa/reverse/quasar/.toolchains/go/bin/go.exe" ]; then
        GO="R:/OpenYa/reverse/quasar/.toolchains/go/bin/go.exe"
    else
        echo "ERROR: Go toolchain not found" >&2
        exit 1
    fi
fi

if [ -n "$LOCAL_TOOLCHAIN" ] && [ -d "$LOCAL_TOOLCHAIN/go" ]; then
    export GOROOT="${GOROOT:-$LOCAL_TOOLCHAIN/go}"
    export GOPATH="${GOPATH:-$LOCAL_TOOLCHAIN/gopath}"
    export GOCACHE="${GOCACHE:-$LOCAL_TOOLCHAIN/gocache}"
elif [ -d "R:/OpenYa/reverse/quasar/.toolchains/go" ]; then
    export GOROOT="${GOROOT:-R:/OpenYa/reverse/quasar/.toolchains/go}"
    export GOPATH="${GOPATH:-R:/OpenYa/reverse/quasar/.toolchains/gopath}"
    export GOCACHE="${GOCACHE:-R:/OpenYa/reverse/quasar/.toolchains/gocache}"
fi

export GOFLAGS="-mod=mod -buildvcs=false"
export GOTOOLCHAIN="local"

echo "===> 1. go vet ./..."
"$GO" vet ./...

echo "===> 2. go test ./..."
"$GO" test ./... -count=1

echo "===> 3. go test ./tests/e2e -v -count=1"
"$GO" test ./tests/e2e -v -count=1

echo "===> 4. Verifying compatibility matrix and fixtures..."
"$GO" run tools/matrix_gen/main.go -check

echo "===> 5. Checking for secrets/unmasked credentials (OQ-A25)..."
if grep -rnE "BEGIN (RSA |EC |OPENSSH )?PRIVATE KEY" --exclude="*.pem" --exclude="*.key" --exclude="verify.sh" --exclude="Makefile" --exclude="ci.yml" . 2>/dev/null; then
    echo "ERROR: raw private keys found!" >&2
    exit 1
fi

echo "===> ALL VERIFICATION CHECKS PASSED!"
