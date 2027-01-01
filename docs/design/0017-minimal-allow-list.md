# 0017. Finding a minimal allow-list

## Problem

Allow-list drills ([0016](0016-allow-list-drills.md)) test an allow-list
someone already wrote. The question sites ask first is what to write. Teams
guess from documentation, and a guess is either too broad for the security
review or too narrow for the release.

An egress inventory or a learn run doesn't answer it either. It lists every
host the release looked up, but a lookup doesn't mean the release needs the
host. A telemetry endpoint the release does without shows up just like the
mirror it can't install without. And some hosts don't show up at all until
another host is allowed: an installer that can't reach its mirror never asks
the mirror's CDN.

## Design

`gapdrill run --find-allow-list` runs allow-list drills, each on a fresh
cluster with a different allow-list, reads each drill's report, and stops at
a list it can show the release needs: with it a drill passes, and without any
one of its hosts a drill fails. Entries given with `--allow-host` are in
every drill and are never dropped.

### Grow: follow the failures

The first drill allows nothing. While drills fail, the next one also allows
the hosts the failing operations looked up. That set is the failures'
lineage, and searching only what failures depended on is how lineage-driven
fault injection keeps its search small (P. Alvaro, J. Rosen and J. M.
Hellerstein, *Lineage-driven Fault Injection*, SIGMOD 2015,
[doi:10.1145/2723372.2723711](https://doi.org/10.1145/2723372.2723711)).
Each round can uncover hosts the last one hid, such as the CDN behind the
mirror.

If the failing operations looked up nothing new, the next drill allows every
host the drill looked up. A lookup that an earlier operation did without
can still break a later one: an install that carries on after a failed
download leaves a CronJob with no data. If nothing new can be allowed at all,
no allow-list of host names makes the drill pass, and the search says so.

Some hosts can't be allowed. A name without a domain, or in the cluster
domain, isn't an allow-list entry. A name that doesn't resolve from the
drill's machine can't be pinned to addresses. And a name that resolves to the
probe's address would let the probe through, so the drill couldn't prove
everything else was cut off. The report lists each of these, and why.

### Shrink: lineage, then QuickXplain

The list that first passes can hold hosts the release doesn't need. The
search first drops, without a drill, every host that nothing looked up in
the drill that passed: the report counts every query for an allowed name,
from pods gapdrill can name and from those it can't, so a host with no
queries wasn't used. A fallback mirror that the installer tried only while
its first mirror was blocked is dropped this way.

Then it shrinks what is left with QuickXplain (U. Junker, *QuickXplain:
Preferred Explanations and Relaxations for Over-Constrained Problems*, AAAI
2004), which `gapdrill check` already uses to isolate settings that don't
render together ([0011](0011-configuration-coverage.md)). It now lives in
`internal/isolate`, where it returns errors, since a drill can fail to run.
QuickXplain finds k needed hosts among n in O(k·log(n/k)) tests, where ddmin
(A. Zeller and R. Hildebrandt, *Simplifying and Isolating Failure-Inducing
Input*, IEEE TSE 28(2), 2002) can take quadratically many: to find 2 among
40, QuickXplain takes 15 tests and ddmin 34, even when ddmin remembers the
sets it has tested. Every test here is a drill that takes a minute or more,
so the count matters more than anywhere else in gapdrill. Drills are remembered by the set of hosts they allowed, so
no set is drilled twice.

QuickXplain infers the list it returns and doesn't always run it. If no drill
ran that list, one more drill does, so the list reported has always passed a
real drill.

Both phases assume that allowing more hosts never turns a passing drill into
a failing one. If a drill contradicts what earlier drills showed, the search
reports the smallest list a drill passed with, marked as not minimal, and
says the release may not behave the same way every time.

### The evidence

For each host, `allow-list.md` names a drill that allowed every other host on
the list, but not that one, and failed, with the operations that failed. It
picks the drill that allowed the fewest hosts. A security review can open
that drill's report in `steps/NN/` and see the failure for itself.

### The budget

`--max-drills` (25 by default) bounds the search, and `--timeout` bounds each
drill. If the budget runs out before a drill passes, nothing is found. If it
runs out while shrinking, the search reports the smallest list a drill passed
with, marked as not minimal.

### Output

- `allow-list.txt`: the list, with a comment on each host saying which drill
  failed without it. It's what the firewall team gets, and `--allow-host
  @allow-list.txt` reads it back, in `run` and in `verify-report`.
- `allow-list.md`: the list with the evidence, the hosts that couldn't be
  allowed, and a table of every drill.
- `allow-list.json`: the same, for tools.
- `steps/NN/`: each drill's report and log.

The exit code is 0 when a list was found, 1 when no list makes the drill
pass, 2 when a drill couldn't run and 3 for invalid input.

## Alternatives considered

- **Start from a learn run's lookups**, as [idea 17](../ideas.md#17-the-smallest-allow-list)
  first proposed. A learn run keeps the pods offline, so it sees the lookups
  the first drill sees, and it can't see the hosts that appear only once
  another is allowed. Growing from the drills finds those and needs no extra
  run.
- **ddmin.** It also finds a 1-minimal list, but in up to quadratically many
  drills.
- **Try each host once.** Dropping each host in turn, and keeping the drop
  if the drill still passes, takes exactly n drills. QuickXplain takes 2n−2
  when every host is needed, and far fewer than n when few are; dropping
  unused hosts first keeps n small.
- **Write a NetworkPolicy.** A NetworkPolicy's `ipBlock` takes addresses,
  not names, and the addresses behind a CDN name change between lookups, so
  the policy would be stale by the next deploy. Policies with host names
  exist only in some CNIs, such as Cilium and Calico. A firewall list of
  names is what sites use.

## Limits

- The list is 1-minimal: no single host can be dropped. When the release can
  use either of two hosts, the search keeps one, and a different list could
  be as small.
- Each verdict comes from one drill. A release that fails some of the time
  can mislead the search, though the final list has always passed once.
  Drill again with `--allow-host @allow-list.txt` to confirm it.
- Only names are searched. A release that fails because an address it dials
  directly is blocked needs that address on the list by hand.
- A search is many drills, each a minute or more on a fresh cluster, so a
  search that uses 25 takes half an hour or more.
