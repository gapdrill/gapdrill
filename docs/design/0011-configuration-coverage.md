# 0011. Configuration coverage

## Problem

The images a release needs depend on its values. Enable metrics and an
exporter image appears; enable a subchart and its images do. `gapdrill check`
and a drill test the values the drill sets, so a bundle can pass and still
miss what another customer's configuration needs. Testing every combination is
out of reach: kube-prometheus-stack has 113 feature switches, so 2^113
configurations.

## Design

`gapdrill check --configurations pairwise` renders the charts under other
settings of their feature switches, in two stages, and checks every image any
of them renders against the bundle.

- **Switches.** Boolean values named `enabled` or ending in `Enabled`, and the
  conditions of the charts' dependencies. A condition with no value in
  `values.yaml` defaults to true, as Helm then leaves the dependency enabled.
  The switches come from every chart the drill installs, the upgrade's
  included, since a site's settings carry through its upgrades. Keys that
  `--set` can't address plainly are left out.
- **One switch at a time.** Each switch is flipped from its default on its
  own. An image that appears is brought in by that setting, so the report
  names it: "needs `metrics.enabled=true`". A setting that doesn't render on
  its own, such as an ingress with no host, is reported and stays at its
  default from then on.
- **Every pair.** For boolean switches, the default configuration, the single
  flips and one configuration with every switch flipped already contain all
  four value combinations of every pair: (default, default), (flipped,
  default), (default, flipped) and (flipped, flipped). That's N+2
  configurations, and each image still gets its attribution.
- **Constraints.** Charts reject some combinations, for example Bitnami's
  memcached with authentication on and no username. The all-flipped
  configuration then fails, and with it every pair it covered. So when a
  configuration doesn't render, gapdrill narrows it to a smallest combination
  of its settings that doesn't render, with QuickXplain (U. Junker,
  *QuickXplain: Preferred Explanations and Relaxations for Over-Constrained
  Problems*, AAAI 2004). Then it chooses configurations that cover the
  remaining pairs and avoid that combination, with a greedy covering array
  generator in the style of AETG (D. M. Cohen, S. R. Dalal, M. L. Fredman and
  G. C. Patton, IEEE TSE 23(7), 1997) that avoids forbidden combinations as
  Cohen, Dwyer and Shi's constrained construction does (M. B. Cohen, M. B.
  Dwyer and J. Shi, IEEE TSE 34(5), 2008). A conflict between two switches
  costs the one pair it rules out. The generator starts from the
  configurations already rendered, so it adds only what's missing.
- **The report.** How many of the pairs of settings rendered, each conflict
  with its error, and the images only some configurations render, with the
  setting that brings each in or a combination that does, and whether the
  bundle has it. `--json` has every configuration and what it rendered.
- **Speed.** `helm template` uses about one CPU, so configurations render up
  to eight at a time. QuickXplain needs O(k·log(n/k)) renders to find a
  conflict of k settings among n changed ones: 15 for a pair among 40, where
  ddmin (A. Zeller and R. Hildebrandt, IEEE TSE 28(2), 2002) takes 61.

## Measurements

Charts as published, on a laptop, with Helm 3.14:

| Chart | Switches | Configurations | Pairs rendered | Conflicts | Time |
|---|---|---|---|---|---|
| bitnami/wordpress 34.2.16 | 25 | 28 | 1,199 of 1,200 | 1 | 1.2 s |
| kube-prometheus-stack 96.2.2 | 113 (5 don't render alone) | 116 | 23,111 of 23,112 | 1 | 7.5 s |

With default values, wordpress renders two images. Pairwise coverage found
three more, each with the setting that brings it in: the Apache exporter
(`metrics.enabled=true`), memcached (`memcached.enabled=true`) and os-shell
(`volumePermissions.enabled=true`). In kube-prometheus-stack it found four,
among them the Windows exporter (`windowsMonitoring.enabled=true`), and a
pair of switches whose templates don't render together.

## Alternatives considered

- **A covering array alone.** About log N configurations instead of N+2, but
  no attribution: an image that appears in some rows has many candidate
  causes. And one row that doesn't render loses every pair it held. Renders
  take a fraction of a second and run in parallel, so attribution is worth N
  of them.
- **ddmin to isolate conflicts.** It finds the same conflicts with several
  times the renders; QuickXplain is built for minimal conflicts.
- **Higher strength.** The all-flipped configuration covers every combination
  of flipped settings, of any size, but not mixed ones such as two switches
  on and a third off. A `--strength 3` would cover those.

## Limits

- Only boolean switches. Enumerations (`architecture: replication`), image
  overrides and numbers aren't varied.
- A setting that needs other values to render, and the images behind it,
  aren't checked; the report names it.
- Interactions of three or more switches that mix flipped and default
  settings.
- At most eight conflicts are isolated; later configurations that don't render
  are counted and listed in `--json`.
- As with every check, images chosen at runtime, such as an operator's, need a
  drill.
