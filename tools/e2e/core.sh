#!/usr/bin/env bash
# Build the Go core on demand, seed the disposable browser-test instance, then
# hand it the arguments of this script.
#
# The browser suite used to boot `apps/server/src/index.ts`; the Node
# compatibility core is gone, so the suite runs the real single binary. The
# build is cached under .local/ (never committed) and rebuilt only when a Go
# source file or the module files are newer than the binary.
#
# Seeding happens here, not in the Playwright global setup: the core takes an
# exclusive instance lock, so `setup` must run before `serve` owns the database.
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
runtime=${SEDGE_E2E_RUNTIME:-"$root/.local/e2e-runtime"}
binary="$runtime/bin/sedge"
module="$root/apps/core-go"

# CI installs the toolchain into /usr/local/go (see tools/ci/install-go.sh) but
# each stage gets a fresh shell, so PATH does not survive between them.
if ! command -v go >/dev/null 2>&1 && [ -x /usr/local/go/bin/go ]; then
  export PATH="/usr/local/go/bin:$PATH"
fi

mkdir -p "$runtime/bin"

rebuild=0
if [ ! -x "$binary" ]; then
  rebuild=1
elif [ -n "$(find "$module" -type f \( -name '*.go' -o -name 'go.mod' -o -name 'go.sum' \) -newer "$binary" -print -quit)" ]; then
  rebuild=1
fi

if [ "$rebuild" = 1 ]; then
  command -v go >/dev/null 2>&1 || {
    echo "[e2e] go toolchain missing; run tools/ci/install-go.sh first" >&2
    exit 1
  }
  echo "[e2e] building sedge core" >&2
  (cd "$module" && go build -o "$binary" ./cmd/sedge)
fi

if [ "${SEDGE_E2E_SEED:-0}" = "1" ]; then
  # A disposable database: an already-created administrator is the expected
  # state on every run after the first, and the core reports it as an error.
  SEDGE_ADMIN_PASSWORD=${SEDGE_E2E_PASSWORD:-} \
    "$binary" setup --username "${SEDGE_E2E_USERNAME:-e2e-owner}" >/dev/null 2>&1 || true
fi

exec "$binary" "$@"
