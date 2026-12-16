# 0012. A control run for offline-only failures

## Problem

A drill can fail for reasons that have nothing to do with the internet: a
script with a bug, a resource limit, a chart that needs something kind lacks.
Reported as an offline problem, such a failure costs a maintainer's time and
gapdrill's credibility. The drill's findings name the symptom, such as a
lookup that failed, but not whether the network caused the failure.

## Design

`gapdrill run --control` adds one comparison, in the spirit of differential
testing (W. M. McKeeman, *Differential Testing for Software*, Digital
Technical Journal 10(1), 1998): two runs that should agree, differing in one
variable.

- **Only on failure.** A drill that passes has nothing to explain, so the
  control runs only when the drill fails. Passing drills cost nothing extra.
- **One variable.** The control runs the same drill on a fresh cluster with
  the same node image, bundle registry and operations. It installs no egress
  rules and leaves DNS alone. containerd still asks the bundle registry first
  and falls back to the image's own registry, as in a learn run. The network
  is the only difference.
- **One cluster at a time.** The drill's cluster is deleted before the control
  starts, so the machine never holds two clusters. The cost is time, not
  memory or disk.
- **Classification.** Each operation that failed offline pairs up with the
  same operation in the control, by name and occurrence:
  - `offline`: it passed online. The site lacks something the internet
    provides.
  - `notOffline`: it failed online too, so the network isn't what makes it
    fail.
  - `unknown`: the control didn't run it to a result, for example because the
    control couldn't start.
- **Reports.** The drill's report gets a `control` section, and its summary
  gets a line such as "Online control run: install fails only offline;
  migrate fails online too, so the network isn't the cause." The control's own
  report goes to `control/` in the report directory. Its isolation says
  `online`, and `verify-report` and `attest` refuse it, so it can never pass
  as offline evidence. It isn't added to the GitHub job summary, which
  already gets the drill's report with the control section.
- **Exit code.** The offline drill's. The control explains a failure; it
  doesn't excuse it.

## Alternatives considered

- **Always run both, in parallel.** Faster when the drill fails, but it
  doubles the resources of every run, including the passing ones, on CI
  runners that have little to spare.
- **Rerun only the failed operations online.** Operations build on each
  other, such as an upgrade on an install, so a failed operation can't run
  without the ones before it.
- **Infer the cause from the findings.** A failed lookup suggests a network
  cause but doesn't prove one: the operation may have failed for another
  reason first. The control observes the outcome instead.

## Limits

- An operation that fails intermittently can be classified either way. The
  control is one sample.
- Some failures depend on the network and on the cluster together, such as a
  webhook that times out only when its upstream is unreachable. Those are
  correctly `offline`; the drill's findings say why.
- The control needs the internet. It checks that the drill's probe URL is
  reachable first; if it isn't, the control stops and every failure stays
  `unknown`, rather than showing as one that fails online too.
