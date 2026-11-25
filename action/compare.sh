#!/usr/bin/env bash
# Copyright The gapdrill Authors
# SPDX-License-Identifier: Apache-2.0
#
# Compares this run's report with the latest finished run of the same
# workflow on the pull request's base branch. It adds the new and fixed
# findings, and any newly failing operations, to the job summary and, if
# COMMENT is true, to a pull request comment that later runs update. Exits
# like `gapdrill compare --check-operations` (0 nothing new, 1 something new),
# or 4 when there's no base report to compare with.
set -uo pipefail

no_base() {
  echo "::notice::gapdrill: $1, so this run isn't compared with $GITHUB_BASE_REF."
  exit 4
}

command -v gh >/dev/null || no_base "the GitHub CLI (gh) isn't installed on this runner"

head_report=$REPORT_DIR/report.json
work=$RUNNER_TEMP/gapdrill/compare
rm -rf "$work" && mkdir -p "$work"

# GITHUB_WORKFLOW_REF is owner/repo/.github/workflows/<file>@<ref>.
workflow=${GITHUB_WORKFLOW_REF%%@*}
workflow=${workflow##*/}

# A run that finished, failed ones included: the report is uploaded even when
# the drill fails, and a base branch with known problems never passes.
# Cancelled and skipped runs may have no report.
run_id=$(gh run list --repo "$GITHUB_REPOSITORY" --workflow "$workflow" --branch "$GITHUB_BASE_REF" \
  --status completed --limit 20 --json databaseId,event,conclusion \
  --jq '[.[] | select(.event != "pull_request" and .event != "pull_request_target")
          | select(.conclusion == "success" or .conclusion == "failure")][0].databaseId // empty' 2>/dev/null)
[[ -n $run_id ]] || no_base "there's no finished run of $workflow on $GITHUB_BASE_REF to compare with (or the workflow lacks actions: read)"

if ! gh run download "$run_id" --repo "$GITHUB_REPOSITORY" --name "$ARTIFACT_NAME" --dir "$work/base" >/dev/null 2>&1 ||
  [[ ! -s $work/base/report.json ]]; then
  no_base "run $run_id on $GITHUB_BASE_REF has no $ARTIFACT_NAME report"
fi

comparison=$work/comparison.md
# Operations are compared too: an operation that newly fails without a new
# finding, such as a timeout, is still a regression.
gapdrill compare --check-operations "$work/base/report.json" "$head_report" >"$comparison" 2>&1
code=$?
if ((code > 1)); then
  no_base "the reports can't be compared ($(head -n 1 "$comparison"))"
fi
cat "$comparison" >>"$GITHUB_STEP_SUMMARY"

if [[ ${COMMENT:-false} == true ]]; then
  pr=$(jq -r '.pull_request.number // empty' "$GITHUB_EVENT_PATH")
  export MARKER="<!-- gapdrill compare: $ARTIFACT_NAME -->"
  body="$MARKER"$'\n'"$(cat "$comparison")"
  existing=$(gh api --paginate "repos/$GITHUB_REPOSITORY/issues/$pr/comments" \
    --jq '.[] | select(.body | startswith(env.MARKER)) | .id' 2>/dev/null | head -n 1)
  if [[ -n $existing ]]; then
    gh api -X PATCH "repos/$GITHUB_REPOSITORY/issues/comments/$existing" -f body="$body" >/dev/null
  else
    gh api -X POST "repos/$GITHUB_REPOSITORY/issues/$pr/comments" -f body="$body" >/dev/null
  fi || echo "::warning::gapdrill: couldn't comment on the pull request. The workflow needs pull-requests: write, and pull requests from forks get a read-only token."
fi
exit "$code"
