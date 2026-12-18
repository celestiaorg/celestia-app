#!/usr/bin/env bash
set -euo pipefail

# Exercise scripts/report_flaky_tests.sh on gotestsum --rerun-fails-report
# output: a test that failed and then passed is reported as flaky, a test
# that failed every run is not, and an empty or missing report says so.
SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
REPORT="$SCRIPT_DIR/report_flaky_tests.sh"
FIXTURE_DIR=$(mktemp -d)
trap 'rm -rf "$FIXTURE_DIR"' EXIT
cd "$FIXTURE_DIR"

fail() {
  echo "FAIL: $*" >&2
  exit 1
}

cat > rerun.txt <<'REPORT'
flaky.TestBroken: 2 runs, 2 failures
flaky.TestFlaky: 2 runs, 1 failures
REPORT

GITHUB_STEP_SUMMARY=summary.md "$REPORT" rerun.txt "unit" > out.txt
grep -q '^::warning title=Flaky test::flaky.TestFlaky failed and then passed on rerun (unit)$' out.txt ||
  fail "a test that passed on rerun must get a warning annotation"
grep -q 'TestBroken' out.txt && fail "a test that failed every run is not flaky"
grep -q '| `flaky.TestFlaky` | 2 | 1 |' summary.md || fail "the summary must list the flaky test"
grep -q 'TestBroken' summary.md && fail "the summary must not list a test that failed every run"

: > empty.txt
GITHUB_STEP_SUMMARY=summary2.md "$REPORT" empty.txt "unit" > out2.txt
grep -q '::warning' out2.txt && fail "an empty report has no flaky tests"
[ ! -s summary2.md ] || fail "an empty report writes no summary"

GITHUB_STEP_SUMMARY=summary3.md "$REPORT" missing.txt "unit" > out3.txt ||
  fail "a missing report (no test failed) must not fail the step"

echo "PASS: report_flaky_tests.sh"
