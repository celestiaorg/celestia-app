#!/usr/bin/env bash
# Checks how the GitHub workflows use external code and event data:
#   1. Every external action is pinned to a full commit SHA.
#   2. No `run:` script contains a release tag expression. Scripts read the tag
#      from an environment variable instead.
#   3. The release tag pattern accepts release tags and nothing else.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."

status=0

unpinned="$(grep -rnE '^[[:space:]]*(- )?uses:' .github/workflows .github/actions 2>/dev/null |
    grep -vE 'uses: *(\./|[^@ ]+@[0-9a-f]{40}( |$))' || true)"
if [[ -n "$unpinned" ]]; then
    echo "actions that are not pinned to a full commit SHA:" >&2
    echo "$unpinned" >&2
    status=1
fi

# The tag expression is only allowed as the whole value of a YAML key, or in an
# `if:` condition, which GitHub evaluates itself.
inline="$(grep -rnE 'github\.event\.release\.tag_name' .github/workflows |
    grep -vE ':[[:space:]]+((RELEASE_TAG|TAG|ref|version): \$\{\{ github\.event\.release\.tag_name \}\}$|if: )' || true)"
if [[ -n "$inline" ]]; then
    echo "release tag expressions that are not an environment variable or an input:" >&2
    echo "$inline" >&2
    status=1
fi

patterns="$(grep -hoE '\^v\[0-9\].*\$ \]\]' .github/workflows/buf-release.yml .github/workflows/goreleaser.yml | sort -u)"
pattern="${patterns% \]\]}"
if [[ -z "$pattern" || "$pattern" == *$'\n'* ]]; then
    echo "expected one release tag pattern in buf-release.yml and goreleaser.yml, got: $patterns" >&2
    exit 1
fi
for tag in v11.0.3 v12.0.0-corto v13.0.0-rc0 v1.2.3-rc.1; do
    [[ "$tag" =~ $pattern ]] || { echo "release tag pattern rejects $tag" >&2; status=1; }
done
# shellcheck disable=SC2016 # the expressions must stay literal
for tag in 11.0.3 v11.0 'v11.0.3$(id)' 'v11.0.3;id' 'v11.0.3-`id`' 'v11.0.3 x' v11.0.3-; do
    [[ ! "$tag" =~ $pattern ]] || { echo "release tag pattern accepts $tag" >&2; status=1; }
done

if [[ "$status" -ne 0 ]]; then
    exit 1
fi
echo "workflow reference checks passed"
