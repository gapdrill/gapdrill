#!/usr/bin/env bash
# Copyright The gapdrill Authors
# SPDX-License-Identifier: Apache-2.0
#
# Runs gapdrill check before the drill, for the GitHub Action: it renders the
# charts and compares their images with the bundle in seconds, and with
# pairwise also every pair of the charts' feature switch settings. The result
# goes to the log, the job summary and check.json next to the report.
#
# It always exits 0, unless the input is invalid, so the drill still runs and
# the report has the full evidence; run.sh applies the check's result.
set -uo pipefail

case ${CHECK:-false} in
default | pairwise) ;;
*)
  echo "::error::check must be false, default or pairwise, not: $CHECK"
  echo "exit-code=3" >>"$GITHUB_OUTPUT"
  exit 3
  ;;
esac

mkdir -p "$REPORT_DIR"
out=$(gapdrill check -f "$DRILL" --configurations "$CHECK" 2>&1)
code=$?
echo "$out"
if ((code <= 1)); then
  gapdrill check -f "$DRILL" --configurations "$CHECK" --json >"$REPORT_DIR/check.json" ||
    true # exit 1 is a finding, already recorded
fi

case $code in
0) headline="✓ Every image the charts render is in the bundle." ;;
1) headline="✗ The charts render images the bundle lacks." ;;
*) headline="⚠ The check couldn't run." ;;
esac
{
  echo "## gapdrill check ($CHECK)"
  echo
  echo "$headline"
  echo
  echo '```text'
  echo "$out"
  echo '```'
  echo
} >>"${GITHUB_STEP_SUMMARY:-/dev/null}"

echo "exit-code=$code" >>"$GITHUB_OUTPUT"
exit 0
