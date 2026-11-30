#!/usr/bin/env bash
# Install the Go toolchain the browser test needs.
#
# Playwright runs in a Node image, but the suite now boots the real `sedge`
# binary instead of the deleted Node compatibility core, so that job needs a
# compiler. Node images ship node but not go.
#
# The tarball comes from the official China mirror (golang.google.cn) and is
# verified against the same host's JSON index: HTTPS alone does not catch a
# truncated or swapped archive, and the checksum travels over the same channel
# only because this mirror is the distribution point itself.
#
# Usage: bash tools/ci/install-go.sh [version]
set -euo pipefail

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
version="${1:-$(sed -n 's/^go \([0-9][0-9.]*\)$/\1/p' "$repo_root/apps/core-go/go.mod" | head -n 1)}"
[ -n "$version" ] || {
  echo "cannot read the Go version from apps/core-go/go.mod" >&2
  exit 1
}

if command -v go >/dev/null 2>&1 && [ "$(go env GOVERSION 2>/dev/null)" = "go$version" ]; then
  echo "go$version already installed: $(command -v go)"
  exit 0
fi

case "$(uname -m)" in
  x86_64) arch=amd64 ;;
  aarch64 | arm64) arch=arm64 ;;
  *)
    echo "unsupported architecture: $(uname -m)" >&2
    exit 1
    ;;
esac

file="go${version}.linux-${arch}.tar.gz"
base="${GO_DOWNLOAD_BASE:-https://golang.google.cn/dl}"
target="/usr/local/go"

echo "downloading ${base}/${file}"
archive=$(mktemp)
trap 'rm -f "$archive"' EXIT
curl -fsSL --retry 3 --retry-delay 2 -o "$archive" "${base}/${file}"

want=$(curl -fsSL --retry 3 "${base}/?mode=json&include=all" |
  node -e '
    let raw = "";
    process.stdin.on("data", (chunk) => (raw += chunk));
    process.stdin.on("end", () => {
      const wanted = process.argv[1];
      const entry = JSON.parse(raw).find((release) => release.files?.some((f) => f.filename === wanted));
      const file = entry?.files?.find((f) => f.filename === wanted);
      process.stdout.write(file?.sha256 || "");
    });
  ' "$file")
[ -n "$want" ] || {
  echo "no published checksum for ${file}" >&2
  exit 1
}
got=$(node -e '
  const { createHash } = require("node:crypto");
  const { createReadStream } = require("node:fs");
  const hash = createHash("sha256");
  createReadStream(process.argv[1])
    .on("data", (chunk) => hash.update(chunk))
    .on("end", () => process.stdout.write(hash.digest("hex")));
' "$archive")
if [ "$want" != "$got" ]; then
  echo "checksum mismatch for ${file}: want ${want}, got ${got}" >&2
  exit 1
fi

rm -rf "$target"
tar -C /usr/local -xzf "$archive"
export PATH="/usr/local/go/bin:$PATH"
installed=$(go version)
echo "$installed"
case "$installed" in
  *"go${version} "*) ;;
  *)
    echo "installed toolchain does not report go${version}" >&2
    exit 1
    ;;
esac
