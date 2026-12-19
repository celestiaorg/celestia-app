#!/usr/bin/env bash
set -euo pipefail

# Reports the flaky tests in a gotestsum --rerun-fails-report file: tests
# that failed and then passed on rerun. Each one gets a warning annotation
# and a row in the job summary, so a flake is visible even though the job
# passes. A test that failed on every run fails the job in gotestsum and is
# not listed here.
#
# Usage: report_flaky_tests.sh <rerun-report> <job-label>
report=${1:?usage: report_flaky_tests.sh <rerun-report> <job-label>}
label=${2:-tests}

# gotestsum writes no report when no test failed.
[ -s "$report" ] || exit 0

# Lines look like "pkg.TestName: 2 runs, 1 failures".
flaky=$(awk -F': ' '{
  split($2, n, /[ ,]+/)
  if (n[3] + 0 < n[1] + 0) print $1 "\t" n[1] "\t" n[3]
}' "$report")
[ -n "$flaky" ] || exit 0

summary=${GITHUB_STEP_SUMMARY:-/dev/null}
{
  echo "### Flaky tests (${label})"
  echo
  echo "These tests failed and then passed on rerun. Please fix or file an issue."
  echo
  echo "| Test | Runs | Failures |"
  echo "| --- | --- | --- |"
} >> "$summary"
while IFS=$'\t' read -r name runs failures; do
  echo "::warning title=Flaky test::${name} failed and then passed on rerun (${label})"
  echo "| \`${name}\` | ${runs} | ${failures} |" >> "$summary"
done <<< "$flaky"
