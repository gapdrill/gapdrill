# gapdrill

**Find out whether your Helm release works without internet access, before your offline users do.**

gapdrill runs your chart in a local [kind](https://kind.sigs.k8s.io) cluster
that can't reach the internet and can pull images only from your offline
bundle. Then it runs the operations your users depend on (install, chart
tests, scheduled jobs, your own steps) and tells you which ones fail and why.

```console
$ gapdrill run -f examples/demo/gapdrill.yaml
gapdrill v0.1.0 · drill "demo" · 3 operations · 2 bundle images
[1/5] Creating an isolated network
[2/5] Copying 2 bundle images and creating the cluster
[3/5] Cutting the cluster off the internet
[4/5] Verifying the cluster is offline
[5/5] Running 3 operations
      ✗ install (22s)
      ✗ scheduled-cleanup (1m0s)
      ✓ chart-tests (3s)

✗ Failed: 2 of 3 operations failed.
  install            Job demo-post-install (Helm post-install hook) looked up pypi.org, which doesn't resolve offline.
  scheduled-cleanup  CronJob demo-cleanup needs docker.io/library/busybox:1.37.0, which isn't in the bundle.
  chart-tests        passed

Report: gapdrill-report/report.md, gapdrill-report/report.json
```

## Why

A chart can install cleanly in a disconnected cluster and still be broken
there, in code paths a basic install never touches:

- **Images pulled later.** A CronJob, or an operator, requests an image the
  bundle doesn't ship. Air-gapped Harvester clusters hit exactly this
  ([harvester/harvester#10007](https://github.com/harvester/harvester/issues/10007)).
- **Network calls that aren't image pulls.** A hook runs `pip install` or
  downloads a release asset. Every image is mirrored, and it still fails.
- **Pull policy.** `imagePullPolicy: Always` contacts a registry even when the
  image is already on the node.

Static scanners such as `zarf dev find-images` read image references out of
manifests, and they're worth running. They can't see images chosen at runtime,
or calls that aren't image pulls. gapdrill runs the release for real.

## Install

gapdrill needs **Docker** (Docker Desktop works) and **Helm** 3 or 4. You don't
need kind: it's built in.

Download a release for Linux or macOS, on amd64 or arm64:

```sh
VERSION=v0.8.0
OS=$(uname -s | tr '[:upper:]' '[:lower:]')
ARCH=$(uname -m | sed -e 's/x86_64/amd64/' -e 's/aarch64/arm64/')
curl -fsSLO "https://github.com/gapdrill/gapdrill/releases/download/${VERSION}/gapdrill_${VERSION#v}_${OS}_${ARCH}.tar.gz"
tar -xzf "gapdrill_${VERSION#v}_${OS}_${ARCH}.tar.gz" gapdrill
sudo install gapdrill /usr/local/bin/
```

Releases are signed and include SBOMs; [docs/releasing.md](docs/releasing.md#verify-a-release)
shows how to verify one. On macOS, download with `curl` as above: a file
downloaded in a browser is quarantined by Gatekeeper.

Or build it with Go 1.27 or later:

```sh
go install github.com/gapdrill/gapdrill/cmd/gapdrill@latest
```

## Quick start

Point gapdrill at a chart and the images your offline bundle ships:

```sh
gapdrill run --chart ./charts/my-chart --images images.txt
```

It installs the release, runs every CronJob once (including CronJobs the
release creates at runtime) and runs the chart's tests if it has any. Add
`--values`, `--set`, `--name` or `--namespace` as you would with Helm.

Learn mode and `gapdrill compare` require v0.2.0 or later.

Before a drill, `gapdrill check` renders the chart and compares the images
it names with the bundle and with the chart's image annotation. It needs Helm
but no Docker, and takes seconds, so it fits every pull request:

```sh
gapdrill check --chart ./charts/my-chart --images images.txt
```

It can't see images chosen at runtime or network calls; the drill does.

Customers turn features on, and features bring images. From v0.5.0,
`--configurations pairwise` also renders the chart with each feature switch
flipped and with every pair of switch settings, in N+2 configurations or a few
more rather than 2^N. It names the setting that brings in each image, and the
combinations the chart can't render:

```sh
gapdrill check --chart ./charts/my-chart --images images.txt --configurations pairwise
```

```text
Configuration coverage: 25 feature switches, 28 configurations, 27 rendered: each switch flipped on its own, then every pair of settings of the 25 that render.
  1199 of the 1200 pairs of settings rendered.
  - memcached.auth.enabled=true and memcached.enabled=true don't render together: …
  Images only some configurations render:
  - registry-1.docker.io/bitnami/apache-exporter:latest · needs metrics.enabled=true · not in the bundle
  - registry-1.docker.io/bitnami/memcached:latest · needs memcached.enabled=true · not in the bundle
```

[Design](docs/design/0011-configuration-coverage.md)

Operators are often told which images to start in a variable or a flag, such
as Longhorn's `CSI_ATTACHER_IMAGE` or `--engine-image`. From v0.5.0 the check
lists those passed images too and warns about any the bundle lacks;
`--require-passed-images` fails on them. For Longhorn that's 13 images
instead of 3.

Sites that can't configure containerd mirrors install with a registry
override, such as `global.imageRegistry` or Longhorn's
`privateRegistry.registryUrl`. `--registry-override` renders the chart with
those values pointed at a site registry and names every image, run or
passed, that still points elsewhere, or that names the registry twice.
`auto` sets every registry, repository and image value the chart and its
subcharts have, so an image it doesn't move can't be moved with values at
all. It leaves out the repository values a chart joins to a registry value,
as Bitnami's charts do: setting both would name the registry twice.

```sh
gapdrill check --chart ./charts/my-chart --images images.txt --registry-override auto
gapdrill check --chart ./charts/my-chart --images images.txt --registry-override global.imageRegistry
```

```text
Registry override: global.imageRegistry=registry.gapdrill.invalid.
✗ 1 of 5 images still names another registry, so a site that serves images only from its own registry can't pull it:
  - docker.io/library/busybox:1.37.0 · Job my-chart-migrate
```

With `--configurations pairwise`, every configuration is checked that way
too. [Design](docs/design/0013-registry-override-check.md)

The check reads manifests. It can't see an image that an operator picks at
runtime without a variable. From v0.7.0, `gapdrill run --registry-override
auto` drills the override itself. The nodes get no registry mirrors, the
bundle is served only under the site registry's name, and the chart values
the check finds point there. A pod that pulls by any other registry's name
fails, even for an image the bundle has, and the report names the workload
and the image. [Design](docs/design/0015-registry-override-drill.md)

```sh
gapdrill run --chart ./charts/my-chart --images images.txt --registry-override auto
```

Umbrella charts such as Big Bang, and app-of-apps charts, deploy other charts
through Flux HelmReleases or Argo CD Applications, and `helm template` shows
those objects, not their workloads. From v0.6.0, `--follow-releases` fetches
each release's chart from the Helm repository, OCI registry or git repository
it names, renders it with the values the chart gives it, and checks those
images too. For Big Bang 4.4.0 that's 20 releases, 47 workloads and 37 images
instead of none. With `--configurations pairwise`, it names the package
setting that brings in each image:

```sh
gapdrill check --chart ./bigbang/chart --images images.txt --follow-releases
```

```text
Followed releases (20), rendered with the values the chart gives them; their images are checked above:
  - HelmRelease bigbang/kyverno · ./chart in https://repo1.dso.mil/big-bang/product/packages/kyverno.git @ 3.10.0-bb.7 · 13 workloads
  - HelmRelease bigbang/monitoring · ./chart in https://repo1.dso.mil/big-bang/product/packages/monitoring.git @ 96.7.0-bb.0 · 3 workloads
  …
```

[Design](docs/design/0014-follow-releases.md)

Not sure what belongs in the bundle? A learn run lets the nodes pull images
the bundle lacks from their registries (the pods stay offline), then writes
every image the release pulled to `gapdrill-report/images.learned.txt`, with
the missing ones marked. Use the file as your image list:

```sh
gapdrill run --chart ./charts/my-chart --images images.txt --learn
```

Not sure a failure is about the network? From v0.5.0, `--control` runs a
drill that failed again, on a fresh cluster that can reach the internet,
after the first is gone. The report then marks each failed operation as
failing only offline, or failing online too, which means the network isn't
its cause. The exit code stays the offline drill's.
[Design](docs/design/0012-control-run.md)

```sh
gapdrill run --control
```

Is the site allowed a few hosts, rather than none? From v0.8.0,
`--allow-host` drills on a network like the site's. Each allowed name
resolves once, to the addresses it has as the drill begins, and only those
addresses, on the port if you give one, are reachable. Every other name still
gets NXDOMAIN and every other address is still rejected. The report lists the
workloads that looked up each allowed name and the allowed names nothing
used, and `gapdrill verify-report --allow-host` fails a report whose drill
allowed more than the site does.
[Design](docs/design/0016-allow-list-drills.md)

```sh
gapdrill run --allow-host pypi.org:443,files.pythonhosted.org:443,10.20.0.0/16
```

Don't know what to allow? From v0.9.0, `--find-allow-list` finds out. It
runs drill after drill, each on a fresh cluster: it allows the hosts the
failing operations looked up until a drill passes, leaves out the ones
nothing then looked up, and shrinks the rest with QuickXplain until, without
any one host left, a drill fails. `allow-list.txt` is the list for the
firewall team, with the drill that failed without each host, and
`--allow-host @allow-list.txt` drills with it. `--max-drills` (25) bounds
the search.
[Design](docs/design/0017-minimal-allow-list.md)

```sh
gapdrill run --find-allow-list
gapdrill run --allow-host @gapdrill-report/allow-list.txt
```

To exercise more than that, write the drill to a file and add the operations
your users depend on:

```sh
gapdrill init --chart ./charts/my-chart --images images.txt   # writes gapdrill.yaml
gapdrill run                                                   # reads ./gapdrill.yaml
```

A drill file looks like this:

```yaml
# gapdrill.yaml
apiVersion: gapdrill/v1alpha1
kind: Drill
metadata:
  name: my-chart
bundle:
  imagesFile: images.txt        # the images your offline bundle ships, one per line
release:
  chart: ./charts/my-chart
  name: my-chart
  valuesFiles: [values-airgap.yaml]
operations:
  - name: install
    helmInstall: {timeout: 5m}
  - name: nightly-cleanup
    runCronJob: {name: my-chart-cleanup}
  - name: chart-tests
    helmTest: {}
```

Try the demo in [examples/demo](examples/demo): one drill fails on two
realistic bugs, and the other passes once they're fixed.

An upgrade can request an image a fresh install never pulls. Run a migration
with a missing image, roll back the release, and check what the old application
can read in the [offline upgrade example](examples/upgrade).

## Run it in GitHub Actions

```yaml
jobs:
  offline:
    runs-on: ubuntu-24.04
    steps:
      - uses: actions/checkout@v7
      - uses: gapdrill/gapdrill@v0.8.0
        with:
          drill: gapdrill.yaml
```

The action downloads the gapdrill release it's referenced at, verifies its
signature and checksum, runs the drill, adds the report to the job summary and
uploads it as an artifact. The job fails when an operation fails offline. If
you pin actions to commit SHAs, pin this one to a release commit: the action
finds the release that commit belongs to. The runner needs Docker and Helm 3
or 4, for example from [azure/setup-helm](https://github.com/Azure/setup-helm).

| Input | Default | Meaning |
|---|---|---|
| `drill` | `gapdrill.yaml` | Path to the drill file |
| `report-dir` | `gapdrill-report` | Where to write `report.md` and `report.json` |
| `args` | | Extra arguments for `gapdrill run`, such as `--timeout 45m` |
| `version` | the action's release | The gapdrill release to run |
| `upload-report` | `true` | Upload the report as an artifact |
| `artifact-name` | `gapdrill-report` | The artifact's name; change it when a job runs more than one drill |
| `compare` | `true` | On pull requests, compare with the base branch's latest run and add new and fixed findings and newly failing operations to the job summary (v0.3; needs `actions: read`) |
| `comment` | `false` | Also post the comparison as a pull request comment that later runs update (v0.3; needs `pull-requests: write`) |
| `fail-on` | `any` | `new` fails a compared pull request only on findings the base branch's run didn't have and on operations that newly fail (v0.3) |
| `check` | `false` | `default` or `pairwise` runs `gapdrill check` before the drill, adds its result to the job summary and writes `check.json` to the report directory. With `fail-on: any`, a missing image fails the job (v0.5) |

Outputs: `verdict` (`passed`, `failed`, `error` or `invalid`), `exit-code`,
`report`, the path to `report.json`, `new-findings` (`true` or `false`
when the run was compared) and `check-exit-code` (with `check`).

With `fail-on: new`, gapdrill gates pull requests on what they change: a
project with known offline problems can adopt it without every pull request
failing, and a pull request that adds a problem still fails. The base is the
latest finished run of the same workflow on the base branch, so run the
workflow on pushes to that branch too, with the same `artifact-name`. Without
a base report, the action says so in a notice and gates on the drill's own
result. A drill that couldn't run always fails the job.

```yaml
permissions:
  contents: read
  actions: read         # compare with the base branch's run
  pull-requests: write  # only for comment: true

jobs:
  offline:
    runs-on: ubuntu-24.04
    steps:
      - uses: actions/checkout@v7
      - uses: gapdrill/gapdrill@v0.8.0
        with:
          drill: gapdrill.yaml
          fail-on: new
          comment: true
```

## Compare runs

```sh
gapdrill compare main-report/report.json gapdrill-report/report.json
```

prints the findings that are new or fixed since the base run, as Markdown for a
pull request comment. It exits 0 for no new findings, 1 for new findings,
2 when a drill could not run, and 3 for invalid input such as an incomplete
report or reports of two different drills. Check the head drill's verdict for
its operation results. Findings match by their `id`, which depends on what
they're about and the workload behind them, not on pod names or times.

To gate a release on both new findings and newly failing operations, run

```sh
gapdrill compare --check-operations main-report/report.json gapdrill-report/report.json
```

For example, a backup verification command can fail without a missing image
or a network lookup. This check exits 1 and names the failed operation. It
matches steps by name and type. A new, previously passing or previously
skipped step that fails counts as a regression. A step that already failed
in the base run can keep failing without blocking the comparison on its own.

## How it works

1. **Prepare.** Starts a registry holding only your bundle's images, and
   creates a kind cluster beside it.
2. **Isolate.** Points containerd at that registry for every registry name,
   with no fallback upstream. Makes CoreDNS answer "no such host" for names
   outside the cluster and log each query. Installs egress rules in every node.
3. **Verify.** Fetches a probe URL before and after isolation, from the node
   and from inside a pod's network namespace, the path workload traffic
   takes. If either can still reach it, the drill stops: a test that isn't
   really offline proves nothing. A probe that can't run never counts as a
   pass. ([design](docs/design/0006-pod-egress-probe.md))
4. **Drill.** Runs your operations in order, watching pods, DNS queries and
   registry requests.
5. **Report.** Ties each finding to the operation it happened in and to its
   owner (a CronJob, a Helm hook), suggests the likely fix, lists the bundle images nothing pulled (so
   you can trim the bundle), and writes `report.md` and `report.json`. It
   also writes `egress.cdx.json`: every outside host each workload tried to
   reach, as a CycloneDX BOM that security tooling can read.

There's no root needed on the host, and gapdrill never touches your
kubeconfig or firewall. The full design is in
[docs/design/0001-architecture.md](docs/design/0001-architecture.md).

## Test a shipped image archive

If your release ships an OCI image-layout tar, pass the same uncompressed tar
you give customers. Gapdrill stages its image manifests, platforms and layers
directly in the drill registry. The report records the SHA-256 of the entire
archive in `bundle.archiveDigest`.

```sh
gapdrill run --chart ./charts/my-chart --oci-archive site-images.tar
sha256sum site-images.tar
```

In a drill file, use `bundle.ociArchive: site-images.tar`. The path is
relative to the drill. The archive must contain `oci-layout`, `index.json`
and the referenced blobs. Modern Docker exports with the containerd image
store can produce this format. Each top-level image needs its original
reference so gapdrill can serve it under the name the chart pulls.
[Archive format and naming](docs/design/0005-oci-archives.md)

For a release gate, take the expected SHA-256 from the approved release
metadata. Supply it as `bundle.archiveDigest` in the drill, or pass it to CI
in the form `sha256:<64 lowercase hex digits>`.

```sh
gapdrill run -f delivery-drill.yaml --archive-digest "${RELEASE_ARCHIVE_DIGEST:?}"
```

A mismatch prints the expected and observed digests and exits 3 before
cluster setup. `gapdrill validate` accepts the same flag.

## Test a shipped Zarf package

If you deliver with [Zarf](https://github.com/zarf-dev/zarf), drill the
package file you ship. gapdrill reads the images Zarf put in the package,
compressed (`.tar.zst`) or not, and serves only those to the cluster.
`--archive-digest` and `bundle.archiveDigest` pin the package file itself.

```sh
gapdrill run --chart ./charts/my-chart --zarf-package zarf-package-my-app-amd64-1.0.0.tar.zst
```

In a drill file, use `bundle.zarfPackage`. Zarf creates, moves and deploys
the package; gapdrill shows which of the release's workloads would fail with
only its images. A split package (`.part000` and later) must be joined into
one file first. [Design](docs/design/0007-zarf-packages.md)

## Check the images a chart declares

Charts can list their images in a `helm.sh/images` annotation in `Chart.yaml`
([HIP-0015](https://github.com/helm/community/blob/main/hips/hip-0015.md)),
or Artifact Hub's `artifacthub.io/images`, so air-gapped sites know what to
mirror. The list is written by hand, and rendering the chart can't check it:
operators and jobs choose images at runtime. A drill records every image the
release's workloads used, so every report compares the two:

- `chartImages.undeclared` lists the images the annotation misses, with the
  workloads that used them;
- `chartImages.notUsed` lists declared images nothing used during the drill;
- `chart-images.yaml` holds the annotation for every image the release used,
  ready to paste into `Chart.yaml`.

The check doesn't change the drill's verdict. To make it a release gate:

```sh
gapdrill verify-report gapdrill-report/report.json --require-declared-images
```

[Design](docs/design/0008-declared-chart-images.md)

## Offline lifetime

A release can pass a drill on the day it's installed and still stop at a
disconnected site a year later, when a certificate expires that nothing there
can renew. Charts that generate certificates with `genSignedCert` are typical:
only an upgrade replaces them. After every drill, gapdrill reads the
certificates the release created and how each one is renewed:

- cert-manager with a self-signed or CA issuer renews offline;
- an ACME issuer on the internet doesn't;
- a certificate Helm rendered lasts until the next upgrade.

The report states how long the release can run offline, and which
certificate expires first:

```text
Offline lifetime: 364 days, until Secret demo/demo-web-tls (tls.crt) expires; it's rendered by Helm, so only an upgrade replaces it.
```

Gate a release on it:

```sh
gapdrill verify-report gapdrill-report/report.json --min-offline-lifetime 730d
```

[Design](docs/design/0009-offline-lifetime.md)

## Prove it to the site, offline

A site that receives your delivery can't see your CI, and often has no
internet. `gapdrill attest` turns a passed strict drill into an in-toto
attestation about the exact delivery that was drilled. The site can verify
it with Sigstore, without the internet.

In CI, sign it with the Action (it needs `id-token: write` and
`attestations: write`):

```yaml
      - uses: gapdrill/gapdrill@v0.8.0
        with:
          drill: gapdrill.yaml
          attest: true
          attest-subject: zarf-package-web-amd64-1.0.0.tar.zst
```

At the site, with the trust root saved at a connected staging point
(`gh attestation trusted-root > trusted_root.jsonl`):

```sh
gh attestation verify zarf-package-web-amd64-1.0.0.tar.zst --repo OWNER/REPO \
  --bundle offline-drill.sigstore.json --custom-trusted-root trusted_root.jsonl \
  --predicate-type https://github.com/gapdrill/gapdrill/blob/main/docs/attestation/offline-drill-v1.md
```

[Predicate](docs/attestation/offline-drill-v1.md) ·
[design](docs/design/0010-offline-attestations.md)

## Gate a release on a saved report

A chart with no Helm test hooks can pass a drill with its test step skipped.
If an offline rollout depends on that step, require it explicitly in the
release job. Use a report produced by your trusted CI workflow.

```sh
gapdrill verify-report gapdrill-report/report.json \
  --require-operation install --require-operation chart-tests \
  --archive-digest "${RELEASE_ARCHIVE_DIGEST:?}"
```

The gate checks that the probe was reachable before isolation and unreachable
afterward, from the node and from the pod network, that at least one operation ran, and that every operation that ran
passed. Each required name must appear and pass every time it appears. Use the
exact name from the report for a CronJob, such as `cronjobs/backup`. Warnings
on a passed operation are allowed.

The optional digest matches the recorded OCI tar against the expected
SHA-256 from your release metadata. Omit it for image-list drills or older
reports. The command reads JSON locally and needs neither Docker nor Helm.
It evaluates the report's contents. Its authenticity comes from the workflow
that produced and delivered it.

| Exit | Meaning |
|---|---|
| 0 | The report meets the offline release requirements. |
| 1 | A required operation or archive check failed, an operation failed, or all operations were skipped. |
| 2 | The drill errored, ran in learn mode, or lacked verified isolation. |
| 3 | The input or report is invalid. |

See how the gate handles live namespace metrics and a missing optional proxy
in the [kube-state-metrics example](examples/kube-state-metrics/README.md).

## Drill file reference

| Field | Meaning |
|---|---|
| `metadata.name` | Name of the drill (a lowercase DNS label). |
| `bundle.ociArchive` | Shipped OCI image-layout tar, relative to the drill. Use this as the sole image source. |
| `bundle.zarfPackage` | Shipped Zarf package (`.tar.zst` or `.tar`), relative to the drill. Its images are the bundle. Use this as the sole image source. |
| `bundle.archiveDigest` | Optional SHA-256 pin for the complete file supplied by `ociArchive` or `zarfPackage`. |
| `bundle.imagesFile` | File with one image reference per line; `#` starts a comment. Relative to the drill file. |
| `bundle.images` | More image references, added to the file's. |
| `cluster.nodeImage` | Override the kind node image (and so the Kubernetes version). |
| `release.chart` | Local chart directory, or any reference Helm accepts (`oci://…`, `repo/chart`). |
| `release.name`, `release.namespace` | Release name; the namespace defaults to the release name. |
| `release.valuesFiles`, `release.set` | Values for the release, as with `helm --values` and `--set`. |
| `operations[].helmInstall` | Install the release and wait (`timeout`, default `5m`). |
| `operations[].helmUpgrade` | Upgrade the installed release to `chart`. Optionally set a chart `version`, ordered `valuesFiles`, `set`, and `timeout` (default `5m`). Paths are relative to the drill file. |
| `operations[].helmRollback` | Restore the installed release to a positive Helm `revision` in the same namespace and wait (`timeout`, default `5m`). |
| `operations[].helmTest` | Run the chart's test hooks (`timeout`, default `3m`). With `ifPresent: true`, the operation is skipped when the chart has no tests. |
| `operations[].runCronJob` | Start a Job from a CronJob, like `kubectl create job --from=cronjob/…`, and wait for it (`name`, `namespace`, `timeout`). |
| `operations[].runCronJobs` | Run every CronJob in the cluster once, outside Kubernetes' own namespaces, including CronJobs created at runtime. Each is reported as `<operation>/<CronJob>` (`timeout` per CronJob, default `3m`). |
| `operations[].exec` | Run a command on the host, with `KUBECONFIG` set to the offline cluster. `GAPDRILL_RELEASE` and `GAPDRILL_NAMESPACE` identify the release (`command`, `timeout`). |
| `operations[].settle` | How long after the operation ends its evidence is still collected (default `5s`). |

Unknown fields are errors, so typos fail loudly. Check a file with
`gapdrill validate`. Offline, an image pull that fails keeps failing, so an
install, a chart's tests or a CronJob's Job stops 20 seconds after one of its
pods can't pull an image, rather than at its timeout. [Design doc 0002](docs/design/0002-zero-config-drills.md)
covers drills without a drill file.

The [upgrade drill](examples/demo/gapdrill-upgrade.yaml) installs a working
release, attempts an upgrade whose web image is missing, rolls back to
revision 1, and tests the restored service. A second upgrade uses a shipped
image and passes. Every step uses the same site bundle. The native operations
are available from v0.3.0. [Upgrade and rollback semantics](docs/design/0004-helm-revisions.md)

## Exit codes

| Code | Meaning |
|---|---|
| 0 | Every operation passed. |
| 1 | An operation failed: the release has a problem. |
| 2 | The drill couldn't run: setup, isolation or verification failed. |
| 3 | Invalid input. |

In GitHub Actions, the Markdown report is also added to the job summary.

## Status

gapdrill is **alpha** (v0.1). The drill and report formats are `v1alpha1` and
may change before v1. Known gaps are listed in the
[design doc](docs/design/0001-architecture.md#isolation-model).

Where it's heading: the [vision](docs/vision.md), the [roadmap](ROADMAP.md)
and the [ideas](docs/ideas.md) not yet scheduled.

## Contributing

Contributions are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md). Commits
need a [DCO](https://developercertificate.org/) sign-off (`git commit -s`).
The [gapdrill agent skill](skills/gapdrill/SKILL.md) covers running drills,
reading reports and contributing to the code. Copy the whole
`skills/gapdrill` directory into your agent's skills directory to install it.

Using gapdrill in your release pipeline? Add yourself to
[ADOPTERS.md](ADOPTERS.md).

This project follows the [CNCF Code of Conduct](https://github.com/cncf/foundation/blob/main/code-of-conduct.md).

## License

[Apache License 2.0](LICENSE).
