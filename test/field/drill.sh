#!/usr/bin/env bash
# Copyright The gapdrill Authors
# SPDX-License-Identifier: Apache-2.0
#
# Drills one published chart for the field tests: a learn run finds every
# image the release uses and every outside host it looks up, then a strict
# run with exactly those images answers whether the release works offline.
# Writes both reports and a summary.json to $OUT/$NAME.
#
# Environment: NAME, REPO, CHART, SETS (a JSON list of key=value), OUT.
set -uo pipefail

out=${OUT:?}/${NAME:?}
mkdir -p "$out"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# Keep Helm's repository settings out of the runner's own configuration.
export HELM_REPOSITORY_CONFIG=$work/repositories.yaml HELM_REPOSITORY_CACHE=$work/cache

helm repo add field "${REPO:?}" >/dev/null || exit 2
helm pull "field/${CHART:?}" --untar --untardir "$work/chart" || exit 2
dir=$work/chart/$CHART
version=$(awk '/^version:/ { gsub(/"/, "", $2); print $2; exit }' "$dir/Chart.yaml")
echo "Drilling $NAME: chart $CHART $version"

sets=()
while IFS= read -r kv; do
  [[ -n $kv ]] && sets+=(--set "$kv")
done < <(jq -r '.[]?' <<<"${SETS:-[]}")

# A learn run needs one bundle image; the nodes fetch the rest upstream.
printf 'registry.k8s.io/pause:3.10\n' >"$work/seed.txt"
gapdrill run --chart "$dir" --name "$NAME" --images "$work/seed.txt" --learn \
  --timeout 30m --report-dir "$out/learn" ${sets[@]+"${sets[@]}"}
learn=$?
images=$out/learn/images.learned.txt
[[ -s $images ]] || images=$work/seed.txt
cp "$images" "$out/bundle-images.txt"
gapdrill run --chart "$dir" --name "$NAME" --images "$out/bundle-images.txt" \
  --timeout 30m --report-dir "$out/strict" ${sets[@]+"${sets[@]}"}
strict=$?

report() { [[ -s $out/$1/report.json ]] && cat "$out/$1/report.json" || echo '{}'; }
jq -n --arg name "$NAME" --arg chart "$CHART" --arg version "$version" --arg repo "$REPO" \
  --argjson learnExit "$learn" --argjson strictExit "$strict" \
  --argjson learn "$(report learn)" --argjson strict "$(report strict)" '
  def lookups(r): [r.operations[]?.findings[]?, r.unattributedFindings[]?]
    | map(select(.kind == "network-lookup") | {host, workload: (.pod.owner // "an unknown workload")});
  {
    name: $name, chart: $chart, version: $version, repo: $repo,
    strict: {
      exit: $strictExit, verdict: ($strict.verdict // "missing"), error: ($strict.error // ""),
      failed: [$strict.operations[]? | select(.status == "failed") | {name, summary}],
      skipped: [$strict.operations[]? | select(.status == "skipped") | .name]
    },
    learn: {
      exit: $learnExit, verdict: ($learn.verdict // "missing"),
      imagesPulled: ([$learn.learnedImages[]?] | length)
    },
    hosts: (lookups($strict) + lookups($learn) | group_by(.host)
      | map({host: .[0].host, workloads: (map(.workload) | unique)})),
    images: ($learn.chartImages // null)
  }' >"$out/summary.json"
echo "Strict verdict: $(jq -r .strict.verdict "$out/summary.json")"
