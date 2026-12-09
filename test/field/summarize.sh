#!/usr/bin/env bash
# Copyright The gapdrill Authors
# SPDX-License-Identifier: Apache-2.0
#
# Renders the field tests' summary.json files under $1 as one Markdown page.
set -euo pipefail

dir=${1:?usage: summarize.sh REPORT_DIR}
files=()
while IFS= read -r f; do
  files+=("$f")
done < <(find "$dir" -name summary.json | sort)

# The jq programs live in quoted heredocs, so their apostrophes and quotes
# never meet the shell's.
row=$(
  cat <<'JQ'
def annotation:
  if .images == null then "–"
  elif (.images.annotated | not) then "none"
  elif ((.images.undeclared // []) | length) == 0 then "complete"
  else "misses \((.images.undeclared // []) | length)" end;
def offline:
  if .strict.verdict == "passed" then "✓ works"
  elif .strict.verdict == "failed" then "✗ \(.strict.failed | length) failed"
  else "⚠ couldn't run" end;
def hosts: if (.hosts | length) == 0 then "none" else ([.hosts[].host] | join(", ")) end;
"| \(.name) | \(.version) | \(offline) | \(hosts) | \(.images.used // [] | length) | \(annotation) |"
JQ
)
details=$(
  cat <<'JQ'
select(.strict.verdict != "passed" or ((.images.undeclared // []) | length) > 0 or ((.images.notUsed // []) | length) > 0 or (.hosts | length) > 0)
| "## \(.name) \(.version)\n",
  (if .strict.error != "" then "- The strict drill couldn't run: \(.strict.error)" else empty end),
  (.strict.failed[] | "- `\(.name)` failed: \(.summary)"),
  (.strict.verdict as $v | .hosts[] | "- \(.workloads | join(", ")) looked up `\(.host)`, which doesn't resolve offline\(if $v == "passed" then "; the release tolerated it" else "" end)."),
  (if .images == null then empty
   elif (.images.annotated | not) then "- Declares no image annotation (`helm.sh/images` or `artifacthub.io/images`); the learn run's `chart-images.yaml` has one for its \(.images.used // [] | length) images."
   else ((.images.undeclared // [])[] | "- The image annotation misses `\(.image)`, used by \(.workloads | join(", "))."),
        ((.images.notUsed // [])[] | "- The image annotation lists `\(.)`, which no workload used during the drill.")
   end),
  ""
JQ
)

cat <<'HEAD'
# gapdrill field tests

Published charts drilled offline with gapdrill: a learn run lists every image
the release uses and every outside host it looks up, then a strict run with
exactly those images shows whether the release works offline. **These results
need human review before anyone reports them upstream**: a failure can come
from running on kind rather than from being offline.

| Chart | Version | Offline (strict run) | Outside hosts looked up | Images used | Image annotation |
|---|---|---|---|---|---|
HEAD
for f in "${files[@]}"; do
  jq -r "$row" "$f"
done
echo
for f in "${files[@]}"; do
  jq -r "$details" "$f"
done
