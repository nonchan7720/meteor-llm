#!/usr/bin/env bash
# Tests scripts/ci-needs-tests.sh: which changed paths make CI run the database, compat and live
# jobs. Run from the repo root (mise run test:scripts).
set -euo pipefail

script=scripts/ci-needs-tests.sh
failed=0

expect() {
  local want=$1 name=$2 got
  shift 2
  got=$(printf '%s\n' "$@" | "$script")
  if [ "$got" != "$want" ]; then
    echo "FAIL $name: got $got, want $want"
    failed=1
  fi
}

expect_empty() {
  local got
  got=$(printf '' | "$script")
  if [ "$got" != true ]; then
    echo "FAIL no paths: got $got, want true"
    failed=1
  fi
}

# documentation only: nothing the heavy jobs run can change
expect false "README" README.md
expect false "nested markdown" README.md docs/guide.md test/compat/NOTES.md
expect false "changelog and license" CHANGELOG.md LICENSE
expect false "notices" THIRD_PARTY_NOTICES.md

# anything else runs them
expect true "go code" pkg/domain/router/router.go
expect true "docs and code" README.md pkg/domain/router/router.go
expect true "go.mod" go.mod
expect true "workflow" .github/workflows/ci.yml
expect true "mise" mise.toml
expect true "test data" test/compat/cases/messages.json
expect true "config example" config.example.yaml
expect true "a file named like markdown in a path" pkg/md/README.go
# a rename lists the old path too (git diff --no-renames): moving test data to a .md name runs them
expect true "rename into docs" test/compat/cases/messages.json test/compat/cases/messages.md
# a last line without a newline still counts
got=$(printf 'README.md\npkg/a.go' | "$script")
if [ "$got" != true ]; then
  echo "FAIL last line without a newline: got $got, want true"
  failed=1
fi
# an empty list (no diff could be read) must not skip the tests
expect_empty

if [ "$failed" = 1 ]; then
  exit 1
fi
echo "ok scripts/ci-needs-tests.sh"
