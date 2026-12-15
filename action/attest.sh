#!/usr/bin/env bash
# Copyright The gapdrill Authors
# SPDX-License-Identifier: Apache-2.0
#
# Prepares the offline drill attestation that the next step signs with
# actions/attest: writes the predicate into the report directory, and the
# subjects as a checksums file. Runs only after a passed drill.
set -euo pipefail

args=()
if [[ -n ${SUBJECT:-} ]]; then
  args+=(--subject "$SUBJECT")
fi
work=$RUNNER_TEMP/gapdrill/attest
mkdir -p "$work"
predicate=$REPORT_DIR/offline-drill.predicate.json
statement=$work/statement.json
gapdrill attest "$REPORT_DIR/report.json" --output "$predicate" --statement "$statement" ${args[@]+"${args[@]}"}

# actions/attest reads subjects from a file in the sha256sum format.
checksums=$work/subjects.sha256
jq -r '.subject[] | "\(.digest.sha256)  \(.name)"' "$statement" >"$checksums"
{
  echo "predicate=$predicate"
  echo "predicate-type=$(jq -r .predicateType "$statement")"
  echo "checksums=$checksums"
} >>"$GITHUB_OUTPUT"
