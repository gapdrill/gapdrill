#!/usr/bin/env bash
# Copyright The gapdrill Authors
# SPDX-License-Identifier: Apache-2.0
#
# Prints a `go test -run` pattern for shard I of N of the e2e tests. Every
# test lands in exactly one shard: tests are taken longest first (by
# durations.txt) and each goes to the shard with the least work so far.
# Tests come from the source, so a new test is picked up without a change
# here.
set -euo pipefail

n=${1:?usage: shard.sh SHARDS INDEX}
i=${2:?usage: shard.sh SHARDS INDEX}
dir=$(dirname "$0")

grep -h -o '^func Test[A-Za-z0-9_]*(t \*testing\.T)' "$dir"/*_test.go |
  sed -e 's/^func //' -e 's/(.*//' |
  awk -v n="$n" -v want="$i" -v durations="$dir/durations.txt" '
    BEGIN {
      while ((getline line < durations) > 0) {
        if (line ~ /^#/ || line == "") continue
        split(line, f, " "); secs[f[1]] = f[2]
      }
    }
    { names[++count] = $1; w[$1] = ($1 in secs) ? secs[$1] : 120 }
    END {
      # Longest first; ties by name, so every shard agrees on the order.
      for (a = 1; a <= count; a++)
        for (b = a + 1; b <= count; b++)
          if (w[names[b]] > w[names[a]] || (w[names[b]] == w[names[a]] && names[b] < names[a])) {
            t = names[a]; names[a] = names[b]; names[b] = t
          }
      for (s = 1; s <= n; s++) load[s] = 0
      for (a = 1; a <= count; a++) {
        best = 1
        for (s = 2; s <= n; s++) if (load[s] < load[best]) best = s
        load[best] += w[names[a]]
        if (best == want) picked = picked (picked == "" ? "" : "|") names[a]
      }
      print (picked == "" ? "^$" : "^(" picked ")$")
    }'
