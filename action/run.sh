#!/usr/bin/env bash
# Copyright The gapdrill Authors
# SPDX-License-Identifier: Apache-2.0
#
# Runs the drill for the GitHub Action and records the action's outputs.
# gapdrill adds the report to the job summary itself. On pull requests, it
# also compares the report with the base branch's (see compare.sh).
#
# It exits with gapdrill's exit code, except that with FAIL_ON=new a pull
# request whose run was compared fails only on findings the base run didn't
# have and on operations that newly fail. With FAIL_ON=any, a check (see
# check.sh) that found a missing image or couldn't render fails it too.
set -uo pipefail

invalid() {
  echo "::error::$1"
  echo "verdict=invalid" >>"$GITHUB_OUTPUT"
  exit 3
}

case ${FAIL_ON:-any} in
any | new) ;;
*) invalid "fail-on must be any or new, not: $FAIL_ON" ;;
esac
for input in "compare=${COMPARE:-true}" "comment=${COMMENT:-false}"; do
  case ${input#*=} in
  true | false) ;;
  *) invalid "${input%%=*} must be true or false, not: ${input#*=}" ;;
  esac
done

read -r -a extra <<<"${ARGS:-}"
# ${extra[@]+...} keeps an empty array from tripping `set -u` in bash < 4.4.
gapdrill run -f "$DRILL" --report-dir "$REPORT_DIR" ${extra[@]+"${extra[@]}"}
code=$?

case $code in
0) verdict=passed ;;
1) verdict=failed ;;
2) verdict=error ;;
*) verdict=invalid ;;
esac

{
  echo "exit-code=$code"
  echo "verdict=$verdict"
  echo "report=$REPORT_DIR/report.json"
} >>"$GITHUB_OUTPUT"

result=$code
# Compare only when the drill ran: exit codes 0 and 1.
if [[ ${COMPARE:-true} == true && ${GITHUB_EVENT_NAME:-} == pull_request* ]] && ((code <= 1)); then
  bash "$GITHUB_ACTION_PATH/action/compare.sh"
  compared=$?
  if ((compared <= 1)); then
    echo "new-findings=$([[ $compared == 1 ]] && echo true || echo false)" >>"$GITHUB_OUTPUT"
    if [[ ${FAIL_ON:-any} == new ]]; then
      result=$compared
    fi
  fi
fi
if [[ ${FAIL_ON:-any} == any && ${CHECK_CODE:-0} =~ ^[12]$ ]] && ((result == 0)); then
  echo "::error::gapdrill check found images the bundle lacks, or couldn't render the charts; see the job summary"
  result=1
fi
exit "$result"
