#!/usr/bin/env bash
# Reads the paths a pull request changes (one per line) and prints "true" when CI must run the
# heavy test jobs (databases, and any added later), "false" when every path is documentation they
# cannot be affected by. Anything not known to be documentation runs them, and so does an empty list (the diff could
# not be read): skipping is the exception. The ci job (lint, unit tests, build, notices and release
# checks) always runs. The list must name both paths of a rename (git diff --no-renames): a file
# moved to a .md name still removes the old one. Run from the repo root.
#   git diff --no-renames --name-only BASE HEAD | scripts/ci-needs-tests.sh
set -euo pipefail

docs_only() {
  case "$1" in
    *.md | LICENSE) return 0 ;;
    *) return 1 ;;
  esac
}

seen=false
while IFS= read -r path || [ -n "$path" ]; do
  [ -n "$path" ] || continue
  seen=true
  if ! docs_only "$path"; then
    echo true
    exit 0
  fi
done

if [ "$seen" = true ]; then
  echo false
else
  echo true
fi
