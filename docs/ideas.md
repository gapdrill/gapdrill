# Ideas

Proposals that aren't on the [roadmap](../ROADMAP.md) yet. Each says what
problem it solves, what's new about it and roughly how big it is. They're
grouped by the three jobs in the [vision](vision.md): prove, explain and fix,
and show.

Have an idea? Open an issue labelled `idea`, or add it here in a pull request.
When we commit to one, it moves to the roadmap, with a design doc if it
changes the drill or report formats or how isolation works.

**Effort:** S is days, M is a few weeks, L is a project of its own.

## Summary

| # | Idea | Job | Effort | Status |
|---|---|---|---|---|
| 1 | [Zero-config drills](#1-zero-config-drills) | Prove | M | Shipped in v0.1 |
| 2 | [Pull request gate](#2-pull-request-gate) | Show | M | Ships in v0.3 |
| 3 | [Offline readiness index](#3-offline-readiness-index) | Show | M | In progress |
| 4 | [Learn mode](#4-learn-mode-write-the-bundle-from-what-ran) | Explain and fix | M | Shipped in v0.2 |
| 5 | [Upgrade and rollback drills](#5-upgrade-and-rollback-drills) | Prove | M | Proposed |
| 6 | [Restricted networks](#6-restricted-networks-proxies-and-allow-lists) | Prove | M | Allow-lists ship in v0.8 |
| 7 | [Egress inventory](#7-egress-inventory) | Show | S | Shipped in v0.1 |
| 8 | [Check Artifact Hub image lists](#8-check-artifact-hub-image-lists) | Show | S | Ships in v0.3 |
| 9 | [Fix hints](#9-fix-hints) | Explain and fix | S–M | Shipped in v0.1 |
| 10 | [Readiness badge](#10-readiness-badge) | Show | S | Proposed |
| 11 | [Drills in an existing cluster](#11-drills-in-an-existing-cluster) | Prove | L | Research |
| 12 | [Fail fast during install](#12-fail-fast-during-install) | Prove | S–M | Shipped in v0.1 |
| 13 | [Unused bundle images](#13-unused-bundle-images) | Explain and fix | S | Shipped in v0.1 |
| 14 | [Registry override drills](#14-registry-override-drills) | Prove | M | Check ships in v0.5, drill in v0.7 |
| 15 | [Signature policies offline](#15-signature-policies-offline) | Prove | L | Proposed |
| 16 | [Offline-only failures: a control run](#16-offline-only-failures-a-control-run) | Explain and fix | M | Ships in v0.5 |
| 17 | [The smallest allow-list](#17-the-smallest-allow-list) | Prove | M–L | Ships in v0.9 |
| 18 | [Every configuration a customer can choose](#18-every-configuration-a-customer-can-choose) | Prove | M | Ships in v0.5 |
| 19 | [Offline lifetime](#19-offline-lifetime) | Prove | M | Ships in v0.4 |
| 20 | [Releases a chart deploys](#20-releases-a-chart-deploys) | Prove | M | Check ships in v0.6 |

"Next up" marks the ideas that matter most for adoption: they remove setup,
put gapdrill in every pull request and produce public evidence.

## 1. Zero-config drills

**Problem.** Writing a drill file is the main step between hearing about
gapdrill and seeing a result. Maintainers also forget operations they didn't
write themselves, such as a CronJob that comes from a subchart.

**Idea.** `gapdrill run --chart ./chart --images images.txt`, with no drill
file. gapdrill installs the release, runs every CronJob the release created
once, and runs `helm test` if the chart has tests. Given an earlier chart
version, it also drills the upgrade (idea 5).

**What's new.** The release's own objects define the drill, so new CronJobs
and tests are covered without anyone remembering to add them.

**Effort.** M.

**Status.** Shipped in v0.1, without the upgrade step: see
[design doc 0002](design/0002-zero-config-drills.md).

## 2. Pull request gate

**Problem.** Offline bugs arrive in ordinary changes: a new image, a hook that
downloads something. A periodic audit finds them weeks later.

**Idea.** In the GitHub Action, compare the drill with the last result from
the default branch and comment only on what the pull request changed: "This
PR adds `busybox:1.37.0` to CronJob `cleanup`, and it isn't in the bundle."

**What's new.** Offline readiness reviewed like any other diff, when the
change is made.

**Effort.** M. Needs findings with stable IDs in `report.json`.

**Status.** Ships in v0.3. Findings have a stable `id`, `gapdrill compare`
(v0.2) prints the new and fixed findings between two runs, and the GitHub
Action compares each pull request run with the base branch's latest run. With
`fail-on: new` it fails only on new findings and newly failing operations, and
with `comment: true` it keeps a pull request comment up to date.

## 3. Offline readiness index

**Problem.** People who run disconnected sites find out whether a popular chart
works offline by trying it.

**Idea.** Drill widely used charts every week and publish the results as a
static site, with each finding linked to the upstream issue we opened about
it. Maintainers hear about a finding before it's published.

**What's new.** A public, evidence-based answer to "does this chart work
offline?" It's also gapdrill's largest real-world test suite: every chart that
trips up the drill itself shows us a bug.

**Effort.** M, then ongoing.

**Status.** In progress. A weekly workflow drills widely used CNCF charts
with a learn run and a strict run, and summarizes the results
([test/field](../test/field/README.md)). Results are checked by hand before
anything is reported upstream. Publishing them as a site is next.

## 4. Learn mode: write the bundle from what ran

**Problem.** Bundle image lists are usually built by rendering the chart and
collecting image references. That misses images chosen at runtime, such as the
ones an operator or a Job creates.

**Idea.** A learn run lets image pulls that miss the bundle fall through to the
upstream registry, and records them. DNS and all other egress stay blocked.
gapdrill then writes the complete list as `images.txt`, a Zarf package
component or a Hauler manifest.

**What's new.** The list comes from a full lifecycle (install, hooks,
scheduled jobs, tests, upgrade), not from rendered templates.

**Related work.** `zarf dev find-images` finds images in rendered manifests.

**Effort.** M.

**Status.** Shipped in v0.2 as `gapdrill run --learn`, writing a plain image
list: see [design doc 0003](design/0003-learn-mode.md). Zarf and Hauler
output is still to do.

## 5. Upgrade and rollback drills

**Problem.** Upgrades bring new hooks, migration jobs and images, and offline
sites upgrade less often, so each upgrade carries more change.

**Idea.** Install version N from its bundle, upgrade to N+1 from the new
bundle, run the release's operations, then roll back.

**What's new.** chart-testing already tests in-place upgrades
(`ct install --upgrade`), with internet access. This runs the same path
offline, with each version's own bundle.

**Effort.** M.

**Status.** Native `helmUpgrade` and `helmRollback` steps exercise both
revisions against the same site inventory. Separate per-revision bundles
remain open. [Helm revision design](design/0004-helm-revisions.md)

## 6. Restricted networks: proxies and allow-lists

**Problem.** Many disconnected sites aren't fully air-gapped: traffic goes
through a proxy, or a few hosts are allowed. Components that ignore proxy
settings, or a `NO_PROXY` that misses the cluster's internal addresses, break
there and nowhere else.

**Idea.** Drill profiles where only an HTTP proxy, or a list of hosts, is
reachable. Report which workloads bypassed the proxy and which requests failed
through it.

**What's new.** Proxy compliance tested as a property of the release.

**Effort.** M. This is open question 1 in the
[design doc](design/0001-architecture.md#open-questions).

**Status.** Allow-list drills ship in v0.8: `gapdrill run --allow-host` pins
each allowed name to the addresses it has as the drill begins, in CoreDNS and
in the egress rules alike, and the report lists the workloads that looked up
each one ([design](design/0016-allow-list-drills.md)). Proxy drills are next.

## 7. Egress inventory

**Problem.** Security reviewers at regulated sites ask what a release contacts.
The answer usually comes from documentation, not evidence.

**Idea.** Write every host each workload tried to reach during the drill as a
CycloneDX BOM, using its `services` and `endpoints` fields, so the result plugs
into existing supply-chain tooling.

**What's new.** An outbound-network inventory based on observed behaviour, in
a standard format.

**Effort.** S. Drills already record the lookups.

**Status.** Shipped in v0.1 as `egress.cdx.json`. Each host is a service
marked as crossing a trust boundary, with a `dns:` endpoint (RFC 4501), since
a lookup is what the drill observes.

## 8. Check Artifact Hub image lists

**Problem.** Artifact Hub takes a chart's image list from a dry-run install
with default values, or from the chart's `artifacthub.io/images` annotation.
Both are static, so images created at runtime are missing.

**Idea.** Compare the list a chart publishes with the images the release
actually pulled, and report the difference.

**What's new.** Evidence for a list that offline users and scanners already
rely on.

**Effort.** S.

**Status.** Ships in v0.3. Every report compares the images the release's
workloads used with the chart's `helm.sh/images` annotation (HIP-0015), or
`artifacthub.io/images` when that's what the chart has, and writes the
annotation for what it saw: see [design doc 0008](design/0008-declared-chart-images.md).

## 9. Fix hints

**Problem.** A finding says what broke. The fix often still takes research.

**Idea.** Attach the likely fix to each finding: the line to add to the bundle
list, the chart value that sets the image registry when the chart has one, or
the setting that points a package manager at an internal mirror (for example
`PIP_INDEX_URL`).

**What's new.** Findings become actionable for people who don't know the
chart.

**Effort.** S to M.

**Status.** Shipped in v0.1 for missing images and blocked lookups, with
hints for package registries, release downloads, OS mirrors and container
registries. Detecting a chart's own registry value is still to do.

## 10. Readiness badge

**Problem.** "Works offline" in a README is a claim without evidence.

**Idea.** A badge backed by a published report: when it ran, and with which
gapdrill version and drill file.

**What's new.** A claim you can check.

**Effort.** S, after the GitHub Action or the index (idea 3).

## 11. Drills in an existing cluster

**Problem.** Some teams can't run Docker in CI, or need to test on their own
Kubernetes distribution.

**Idea.** Run a drill in a namespace of an existing cluster, with egress
blocked by network policy and images limited to the bundle registry by an
admission policy.

**What's new.** Offline drills without a dedicated cluster.

**Effort.** L. Isolation is weaker than in a dedicated cluster (DNS, for
example, is shared), so this needs research before a design.

## 12. Fail fast during install

**Problem.** When a release's Deployment needs an image that isn't in the
bundle, `helm install --wait` waits out its whole timeout (five minutes by
default), although offline the pull will never succeed. CronJob operations
already fail 20 seconds after a pod can't pull an image.

**Idea.** Watch the release's pods while Helm installs, and stop the install
once one has failed to pull an image for 20 seconds, reporting the image.

**What's new.** A drill takes as long as its first real failure, not its
longest timeout.

**Effort.** S to M.

**Status.** Shipped in v0.1.

## 13. Unused bundle images

**Problem.** Bundles grow and rarely shrink, and every unused image costs
transfer time to sites reached over slow links or by removable media.

**Idea.** List the bundle images that nothing pulled during the drill, so
maintainers can check them and trim the bundle.

**What's new.** Bundle hygiene based on what the release actually used.

**Effort.** S. The registry log already records every pull. An image used
only by an operation the drill didn't run would also look unused, so the
report should say "not pulled during this drill", not "unused".

**Status.** Shipped in v0.1. Each bundle image's digest in the bundle registry
is recorded when it's copied in, so a pull by digest counts for an image the
bundle lists by tag.

## 14. Registry override drills

**Problem.** Some sites can't configure containerd mirrors, because of managed
nodes or strict change control. They install charts with a registry override
such as `global.imageRegistry` pointing at their own registry instead. Charts
often miss images in that templating: hard-coded test images, hook images, or
images an operator picks at runtime keep naming the public registry.

**Idea.** A drill mode with no mirror configuration, where only the site
registry's name resolves and every image must be referenced through it. Any
pod that still names a public registry fails, and the report names the
workload and the image.

**What's new.** Proof that a chart's registry override covers every image,
including the ones created at runtime.

**Effort.** M.

**Status.** `gapdrill check --registry-override` ships in v0.5: it renders the
charts with their registry values pointed at a site registry, in seconds,
and names every image that doesn't move, including images passed to
operators in variables and flags
([design](design/0013-registry-override-check.md)). The drill mode ships in
v0.7: `gapdrill run --registry-override auto` installs with no mirrors and
serves the bundle only under the site registry's name, so it also catches
images operators choose without a variable
([design](design/0015-registry-override-drill.md)).

## 15. Signature policies offline

**Problem.** Sites that enforce signed images, for example with Sigstore's
policy-controller or Kyverno, need signatures, attestations and trust roots
that work without internet access. Verification that needs a transparency log
or a key server online fails there, and pods are rejected.

**Idea.** Run the site's admission policy in the drill, with the bundle's
signatures in the bundle registry, and report the pods the policy rejected and
why.

**What's new.** Signature enforcement tested under the same offline
conditions as everything else.

**Effort.** L.

## 16. Offline-only failures: a control run

**Problem.** A drill can fail for reasons that have nothing to do with the
internet, such as a chart that needs a CNI or a kernel module kind lacks, a
resource limit, or a bug that fails online too. Reported as an offline
problem, such a failure costs a maintainer's time and gapdrill's credibility.

**Idea.** Run the drill twice, on two identical clusters: the strict drill,
and a control that is online. Then classify every failure. Either it fails
only offline, which is an offline problem, or it fails online too, which
isn't. This is differential testing (W. M. McKeeman, *Differential Testing
for Software*, Digital Technical Journal 10(1), 1998): two runs that should
agree, where a difference points at the cause. Here the runs differ in one
variable, the network.

**What's new.** A finding reports its cause, not only its symptom. The field
tests can report upstream only what the control shows is offline-specific.

**Effort.** M. The control cluster doubles a run's resources, so it should be
optional.

**Status.** `gapdrill run --control` ships in v0.5. The control runs only when
the drill fails, after its cluster is gone, so a passing drill costs nothing
extra and the machine never holds two clusters
([design](design/0012-control-run.md)).

## 17. The smallest allow-list

**Problem.** Many disconnected sites let a few hosts through a firewall rather
than none ([idea 6](#6-restricted-networks-proxies-and-allow-lists)). Teams
guess the list from documentation, and the guess is either too broad for the
security review or too narrow for the release.

**Idea.** Start from the hosts a learn run saw the release look up. Allow a
subset in each drill, and search for a 1-minimal set: one where removing any
host makes an operation fail. The search is delta debugging (A. Zeller and R.
Hildebrandt, *Simplifying and Isolating Failure-Inducing Input*, IEEE TSE
28(2), 2002). The learn run's lineage, which operation looked up which host,
narrows the search the way lineage-driven fault injection does (P. Alvaro, J.
Rosen and J. M. Hellerstein, *Lineage-driven Fault Injection*, SIGMOD 2015,
[doi:10.1145/2723372.2723711](https://doi.org/10.1145/2723372.2723711)).
Write the result as a NetworkPolicy and a firewall list.

**What's new.** An allow-list taken from evidence, minimal by construction.

**Effort.** M to L. Each step of the search is a drill, so the lineage has to
keep the search short.

**Status.** `gapdrill run --find-allow-list` ships in v0.9. It grows the list
from the drills themselves rather than a learn run, since hosts such as a
mirror's CDN appear only once another host is allowed. It leaves out the
hosts nothing looked up in the drill that passed, then shrinks the rest
with QuickXplain, which needs fewer drills than ddmin. It writes a firewall
list of names, not a NetworkPolicy, since a NetworkPolicy takes only
addresses ([design](design/0017-minimal-allow-list.md)).

## 18. Every configuration a customer can choose

**Problem.** The images and hosts a release needs depend on its values. Enable
metrics, for example, and an exporter image appears. A bundle tested with the
default values can miss what another customer's configuration needs, and
testing every combination is impossible.

**Idea.** Find the chart's feature switches (boolean values, `enabled` flags,
subchart conditions), and check a covering array over them. A covering array
tests every pair of switch settings in a handful of configurations (D. M.
Cohen, S. R. Dalal, M. L. Fredman and G. C. Patton, *The AETG System*, IEEE
TSE 23(7), 1997). Kuhn, Wallace and Gallo found that the failures they studied
were triggered by combinations of few conditions (*Software Fault Interactions
and Implications for Software Testing*, IEEE TSE 30(6), 2004,
[doi:10.1109/TSE.2004.24](https://doi.org/10.1109/TSE.2004.24)), so
low-strength coverage finds most configuration-dependent needs. With
`gapdrill check`, each configuration takes seconds. The report names the
setting that needs each image, for example "`metrics.enabled=true` needs
`quay.io/example/exporter:2`".

**What's new.** A bundle that covers the configurations customers can choose,
with the reason each image is in it.

**Effort.** M with `check`; more with drills.

**Status.** `gapdrill check --configurations pairwise` ships in v0.5. It also
isolates the switch combinations a chart can't render and covers the pairs
around them ([design](design/0011-configuration-coverage.md)).

## 19. Offline lifetime

**Problem.** A release can pass every drill on the day it's installed and still
stop at a disconnected site months later, when certificates expire. Many
charts create webhook certificates valid for a year and renew them only on
upgrade. Linkerd's, for example, default to
[365 days](https://linkerd.io/2.16/tasks/rotating_webhooks_certificates/).
An ACME issuer needs the internet to renew at all, and offline sites upgrade
rarely. This is software aging (Y. Huang, C. Kintala, N. Kolettis and N. D.
Fulton, *Software Rejuvenation: Analysis, Module and Applications*, FTCS-25,
1995): the failure comes from elapsed time, not from any one event.

**Idea.** After the operations, list every certificate the release created:
TLS secrets, and webhook and APIService CA bundles. Record each one's expiry,
and whether anything in the cluster can renew it offline. cert-manager with a
self-signed or CA issuer can; an ACME issuer can't. The report states the
release's offline lifetime, for example "works offline for 364 days, until
secret `x` expires, and nothing renews it". A release gate can require a
minimum.

**What's new.** The time dimension of running offline, measured before a
release ships.

**Effort.** M.

**Status.** Ships in v0.4: see [design doc 0009](design/0009-offline-lifetime.md).

## 20. Releases a chart deploys

**Problem.** Umbrella charts install software by deploying other charts.
Big Bang renders a Flux `HelmRelease` for each package, and app-of-apps
charts render Argo CD `Application`s. `helm template` shows those objects,
not the workloads they become, so a check of the rendered images sees
nothing. For Big Bang 4.4.0 it saw 20 HelmReleases and no workloads.

**Idea.** Read the GitOps objects the way their controllers do: the chart
from the source each one names, and the values from Flux's `valuesFrom` and
`values`, or Argo CD's value files, values and parameters, merged in the
controller's order. Then render each release and check its images too.

**What's new.** A static check of what an umbrella chart installs, in
seconds and without a cluster or a GitOps controller.

**Effort.** M.

**Status.** `gapdrill check --follow-releases` ships in v0.6
([design](design/0014-follow-releases.md)). A drill of an umbrella chart
needs its controllers in the cluster, and the bundle needs their git
repositories as well as their images.
