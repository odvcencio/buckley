#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
repo_root="$(cd -- "$script_dir/../.." && pwd)"
output_dir="$repo_root/dist/docs"

cd "$repo_root"

gosx_version="$(awk '$1 == "m31labs.dev/gosx" {print $2; exit}' go.mod)"
if [[ -z "$gosx_version" ]]; then
  echo "m31labs.dev/gosx version not found in go.mod" >&2
  exit 1
fi

tmpdir="$(mktemp -d "${TMPDIR:-/tmp}/docs-build.XXXXXX")"
cleanup() {
  rm -f "$tmpdir/links_test.go" "$tmpdir/shell.go" "$tmpdir/main.go" "$tmpdir/sections.go"
  rmdir "$tmpdir" 2>/dev/null || true
}
trap cleanup EXIT

go run "m31labs.dev/gosx/cmd/gosx@${gosx_version}" compile docs/site/site.gsx > "$tmpdir/shell.go"
cp "docs/site/main.go" "$tmpdir/main.go"
cp "docs/site/sections.go" "$tmpdir/sections.go"

cp docs/site/links_test.go "$tmpdir/links_test.go"

sources=("$tmpdir/main.go" "$tmpdir/shell.go" "$tmpdir/sections.go")
go run "${sources[@]}" "$output_dir"
BUCKLEY_DOCS_ROOT="$repo_root" BUCKLEY_DOCS_OUTPUT="$output_dir" go test "${sources[@]}" "$tmpdir/links_test.go"
