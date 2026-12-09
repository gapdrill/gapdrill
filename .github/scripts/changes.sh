#!/usr/bin/env bash
# Copyright The gapdrill Authors
# SPDX-License-Identifier: Apache-2.0
#
# Writes code=true or code=false to $GITHUB_OUTPUT: false only for a pull
# request that changes nothing but documentation (Markdown files, docs/, the
# agent skill and LICENSE), so its heavy jobs can be skipped. Anything else,
# including every push and an empty or unreadable diff, counts as code.
set -euo pipefail

code=true
if [[ ${GITHUB_EVENT_NAME:-} == pull_request ]]; then
  # The checkout is the pull request's merge commit; its first parent is the
  # base branch, so this is exactly what the pull request changes.
  if changed=$(git diff --name-only HEAD^1 HEAD) && [[ -n $changed ]]; then
    echo "Changed files:"
    printf '  %s\n' "$changed"
    if ! grep -qvE '^(docs/.*|skills/.*|.*\.md|LICENSE)$' <<<"$changed"; then
      code=false
    fi
  fi
fi
echo "Code changed: $code"
echo "code=$code" >>"$GITHUB_OUTPUT"
