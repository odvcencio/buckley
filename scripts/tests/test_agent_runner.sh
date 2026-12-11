#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
tmpdir="$(mktemp -d)"
trap 'rm -rf "$tmpdir"' EXIT

fixture="$tmpdir/agent tests"
mkdir -p "$fixture/scenarios" "$fixture/.bin" "$tmpdir/bin" "$tmpdir/scenarios-ok" "$tmpdir/scenarios-mixed"
cp "$repo_root/scripts/agent-tests/runner.sh" "$fixture/runner.sh"
chmod +x "$fixture/runner.sh"
printf '%s\n' 'module fixture' 'go 1.21' >"$fixture/go.mod"
printf '%s\n' 'package main' 'func main() {}' >"$fixture/main.go"

for name in pass-one.json pass-two.json; do printf '{}' >"$tmpdir/scenarios-ok/$name"; done
printf '{}' >"$tmpdir/scenarios-mixed/a-pass.json"
printf '{}' >"$tmpdir/scenarios-mixed/b-fail.json"
printf '{}' >"$tmpdir/scenarios-mixed/c-pass.json"

cat >"$tmpdir/bin/go" <<'STUB_GO'
#!/usr/bin/env bash
set -euo pipefail
printf 'go:%s\n' "$*" >>"${FAKE_GO_LOG:?}"
if [[ "${1:-}" != "build" ]]; then echo "stub go: unsupported command" >&2; exit 1; fi
output=""
shift
while [[ $# -gt 0 ]]; do case "$1" in -o) output="$2"; shift 2 ;; *) shift ;; esac; done
[[ -n "$output" ]]
mkdir -p "$(dirname "$output")"
cat >"$output" <<'STUB_DRIVER'
#!/usr/bin/env bash
set -euo pipefail
printf 'driver:%s\n' "$*" >>"${DRIVER_LOG:?}"
scenario=""
while [[ $# -gt 0 ]]; do case "$1" in --scenario) scenario="${2:-}"; shift 2 ;; *) shift ;; esac; done
case "$(basename "$scenario")" in *fail*) exit 1 ;; esac
exit 0
STUB_DRIVER
chmod +x "$output"
STUB_GO
chmod +x "$tmpdir/bin/go"

export FAKE_GO_LOG="$tmpdir/go.log"
export DRIVER_LOG="$tmpdir/driver.log"
export PATH="$tmpdir/bin:$PATH"

driver_bin="$fixture/.bin/agent-test-driver"
run_status=0
run_runner() {
  local scenario_dir="$1" out_file="$2"
  set +e
  "$fixture/runner.sh" --scenario "$scenario_dir" >"$out_file" 2>&1
  run_status=$?
  set -e
}
assert_contains() {
  grep -F -- "$2" "$1" >/dev/null || { echo "missing expected text: $2" >&2; echo "--- $1 ---" >&2; cat "$1" >&2; exit 1; }
}
assert_not_contains() {
  if grep -F -- "$2" "$1" >/dev/null; then echo "unexpected text: $2" >&2; cat "$1" >&2; exit 1; fi
}
count_lines() { grep -c -- "$2" "$1" || true; }

# Up-to-date driver is reused (and all-success run exits zero).
mkdir -p "$(dirname "$driver_bin")"
printf '%s\n' '#!/usr/bin/env bash' 'exit 0' >"$driver_bin"
chmod +x "$driver_bin"
# Deterministically order fixtures in the past: sources/go.mod < driver.
touch -t 202001010000 "$fixture/main.go" "$fixture/go.mod"
touch -t 202101010000 "$driver_bin"
: >"$FAKE_GO_LOG"; : >"$DRIVER_LOG"
run_runner "$tmpdir/scenarios-ok" "$tmpdir/out-ok.log"
[[ "$run_status" -eq 0 ]] || { cat "$tmpdir/out-ok.log" >&2; echo "expected exit 0, got $run_status" >&2; exit 1; }
assert_not_contains "$FAKE_GO_LOG" 'build'
assert_contains "$tmpdir/out-ok.log" 'Passed: 2'
assert_contains "$tmpdir/out-ok.log" 'Failed: 0'

# A newer Go file triggers a rebuild via the stub go command.
# Source is strictly newer than the driver without sleeps; the rebuilt
# driver gets a real current timestamp newer than this fixture, so it
# remains up-to-date for subsequent runs.
touch -t 202201010000 "$fixture/main.go"
: >"$FAKE_GO_LOG"; : >"$DRIVER_LOG"
run_runner "$tmpdir/scenarios-ok" "$tmpdir/out-rebuild.log"
[[ "$run_status" -eq 0 ]] || { cat "$tmpdir/out-rebuild.log" >&2; echo "expected exit 0, got $run_status" >&2; exit 1; }
assert_contains "$FAKE_GO_LOG" 'build -o'
assert_contains "$FAKE_GO_LOG" "$driver_bin"

# Two successes and one failure: all scenarios run, summary and status are correct.
: >"$FAKE_GO_LOG"; : >"$DRIVER_LOG"
run_runner "$tmpdir/scenarios-mixed" "$tmpdir/out-mixed.log"
[[ "$run_status" -eq 1 ]] || { cat "$tmpdir/out-mixed.log" >&2; echo "expected exit 1, got $run_status" >&2; exit 1; }
assert_contains "$tmpdir/out-mixed.log" 'a-pass.json'
assert_contains "$tmpdir/out-mixed.log" 'b-fail.json'
assert_contains "$tmpdir/out-mixed.log" 'c-pass.json'
assert_contains "$tmpdir/out-mixed.log" 'Passed: 2'
assert_contains "$tmpdir/out-mixed.log" 'Failed: 1'
[[ "$(count_lines "$DRIVER_LOG" 'driver:')" -eq 3 ]] || { cat "$DRIVER_LOG" >&2; echo "expected 3 driver invocations" >&2; exit 1; }

echo 'test_agent_runner: ok'
