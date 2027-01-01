# Roadmap

The design behind these milestones is in
[docs/design/0001-architecture.md](docs/design/0001-architecture.md). Where the
project is heading, and why, is in [docs/vision.md](docs/vision.md). Ideas
that aren't scheduled yet are in [docs/ideas.md](docs/ideas.md).

## v0.1: walking skeleton

- `gapdrill run`, `validate`, `cleanup` and `version`.
- Isolation: bundle registry with no upstream fallback, NXDOMAIN DNS, egress
  rules in every node, verified before any operation runs.
- Operations: Helm install, Helm test, run one CronJob or all of them, exec.
- Zero-config drills: `gapdrill run --chart … --images …` and `gapdrill init`
  ([design](docs/design/0002-zero-config-drills.md)).
- Reports in Markdown and JSON, with findings attributed to operations and
  owners.
- Reports list the bundle images nothing pulled, so bundles can be trimmed.
- Fix hints: each missing image and blocked lookup comes with the likely fix.
- An egress inventory: the outside hosts each workload looked up, as a
  CycloneDX BOM.
- A demo that fails on two realistic offline bugs and passes once they're
  fixed.
- Release binaries for Linux and macOS, signed, with SBOMs.
- A GitHub Action that runs a drill and publishes the report.

## v0.2: easy to adopt in CI

- `gapdrill compare`: the findings that are new or fixed since another run,
  for pull request gates.
- Learn mode: `--learn` lists every image the release pulled, marking the
  ones the bundle lacked ([design](docs/design/0003-learn-mode.md)).

## v0.3: shipped deliveries, Helm revisions and release gates

- The GitHub Action compares each pull request run with the base branch's
  latest run. With `fail-on: new` it fails only on new findings and newly
  failing operations, and it can keep a pull request comment up to date.
- Drill the shipped OCI image-layout tar and optionally pin its SHA-256
  ([archive input](docs/design/0005-oci-archives.md)).
- Drill the shipped Zarf package
  ([design](docs/design/0007-zarf-packages.md)).
- Helm upgrade and rollback operations
  ([design](docs/design/0004-helm-revisions.md)).
- Check a saved report against the release's required operations, isolation
  evidence and optional archive SHA-256 with `gapdrill verify-report`.
- A probe from a running pod's network namespace verifies pod egress
  directly, in strict and learn runs
  ([design](docs/design/0006-pod-egress-probe.md)).
- Check the images a chart declares in `helm.sh/images` (HIP-0015) or
  `artifacthub.io/images` against the images its workloads used, and gate on
  it with `verify-report --require-declared-images`
  ([design](docs/design/0008-declared-chart-images.md)).

## v0.4: fast feedback, in any CI

- **A pre-check in seconds.** `gapdrill check` renders the chart and compares
  the images it names, and the images its annotation declares, with the
  bundle. It needs no Docker or cluster, so it fits every pull request, before
  the drill.
- **Field tests.** Drill widely used CNCF charts every week, and check the
  results by hand before reporting them upstream
  ([test/field](test/field/README.md)).
- **Any CI system.** A JUnit report next to `report.json`, for GitLab,
  Jenkins, Azure DevOps and others.
- **Offline lifetime.** How long a release can run offline before a
  certificate it created expires that nothing at the site can renew, and a
  release gate on it ([design](docs/design/0009-offline-lifetime.md)).
- **Faster runs.** Copy bundle images in parallel, and reuse an image cache
  across runs.
- **Charts from the site's registry.** Install the chart from the bundle
  registry as an OCI artifact, the way many sites deliver charts, so a chart
  the site could only fetch from the internet fails the drill.

## v0.5: evidence a site can trust

- **Attestations a site verifies offline.** `gapdrill attest` writes an
  in-toto predicate of the drill's evidence about the exact delivery, the
  Action signs it with Sigstore, and a disconnected site verifies it with
  `gh attestation verify` and no network
  ([design](docs/design/0010-offline-attestations.md)).
- **Every configuration a customer can choose.** `gapdrill check
  --configurations pairwise` flips each feature switch and covers every pair
  of switch settings, isolates the combinations a chart can't render, and
  names the setting that brings in each image
  ([design](docs/design/0011-configuration-coverage.md)). The Action runs it
  before the drill with `check: pairwise`.
- **Offline-only failures.** `gapdrill run --control` runs a failed drill
  again online and marks each failure as offline-only or not, so a finding
  reports its cause ([design](docs/design/0012-control-run.md)).
- **Registry overrides, proven.** `gapdrill check --registry-override` points
  a chart's registry, repository and image values at a site registry and
  names every image that still points elsewhere, and the check reads the
  images containers pass to operators in variables and flags
  ([design](docs/design/0013-registry-override-check.md)).

## v0.6: umbrella and GitOps charts

Many disconnected sites don't install charts one at a time. They deploy an
umbrella chart such as Big Bang, whose GitOps objects install the rest.

- **The releases a chart deploys.** `gapdrill check --follow-releases`
  renders the charts that a chart's Flux HelmReleases and Argo CD
  Applications deploy, with the values it gives them, and checks their images
  too: for Big Bang 4.4.0, 20 releases and 37 images where `helm template`
  shows none. With `--configurations pairwise`, it covers every pair of the
  umbrella's package switches and names the setting that brings in each
  package's images ([design](docs/design/0014-follow-releases.md)).

## v0.7: the install paths sites use

- Zarf package deploys, drilled: `zarf init` and `zarf package deploy`
  themselves as the operations, with Zarf's own registry, offline.
- **Registry override drills** (done). `gapdrill run --registry-override
  auto` installs with no containerd mirrors, serves the bundle only under the
  site registry's name, and sets the chart values `gapdrill check` finds. A
  pod that pulls by another registry's name fails, and the report names it
  ([idea 14](docs/ideas.md#14-registry-override-drills),
  [design](docs/design/0015-registry-override-drill.md)).

## v0.8 and v0.9: the networks sites really have

Few disconnected sites have no network at all. Most allow a few hosts or a
proxy.

- **Allow-list drills** (done). `gapdrill run --allow-host` lets the cluster
  reach the hosts, addresses and ranges a site allows, with each name pinned
  to the addresses it had as the drill began, and reports who used each
  ([idea 6](docs/ideas.md#6-restricted-networks-proxies-and-allow-lists),
  [design](docs/design/0016-allow-list-drills.md)).
- **A minimal allow-list** (done in v0.9). `gapdrill run --find-allow-list`
  grows an allow-list from the hosts failing drills looked up, then shrinks
  it with QuickXplain until, without any one host, a drill fails, and writes
  it for the firewall team with the drill that failed without each host
  ([idea 17](docs/ideas.md#17-the-smallest-allow-list),
  [design](docs/design/0017-minimal-allow-list.md)).
- Proxy drills: only an HTTP proxy is reachable, and the report names the
  workloads that bypassed it (the rest of idea 6).
- Blocked connections attributed to the pods that made them.

## v0.10: more places to run

- Podman, and k3s through k3d, next to kind.
- Multi-architecture runs.
- Hauler store input.
- Operator workflows: apply manifests and wait for conditions.
- Drills in an existing cluster
  ([idea 11](docs/ideas.md#11-drills-in-an-existing-cluster)), after research.

## v1: stable

- Stable drill and report formats.
- At least two projects outside the maintainers' organizations using gapdrill
  in their release pipelines, and at least one documented packaging mistake
  it caught before users received a release.
