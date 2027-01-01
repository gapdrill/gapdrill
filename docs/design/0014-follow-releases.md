# 0014. Following the releases a chart deploys

## Problem

Some charts install software by deploying other charts. Big Bang, the
umbrella chart many disconnected US government sites run, renders a Flux
`HelmRelease` for each package it turns on, a `GitRepository` for each
package's chart, and a `Secret` with each package's values. App-of-apps
charts do the same with Argo CD `Application`s. `helm template` shows those
objects, not the workloads they become. For Big Bang 4.4.0 with its default
values, `gapdrill check` rendered 20 HelmReleases and 0 workloads, and
passed whatever the bundle held.

These are the charts air-gapped sites depend on most. Their packages' images
are exactly the ones a site has to carry, and a check that can't see them
gives no signal at all.

## Design

`gapdrill check --follow-releases` renders the releases too. It reads each
rendered `HelmRelease` (`helm.toolkit.fluxcd.io`, any version) and
`Application` (`argoproj.io`), fetches its chart, renders it as the
controller would, and checks its workloads with the chart's own. It follows
three levels deep, so an umbrella of umbrellas works, and it stops a release
that deploys itself.

### Flux HelmRelease

- **Chart.** From `spec.chart.spec` and its `sourceRef`: a `HelmRepository`,
  or one of type `oci`, or a `GitRepository`. Or from `spec.chartRef`: an
  `OCIRepository` or a `HelmChart`. The source must be among the rendered
  objects. A `GitRepository` checks out its commit, ref name, tag or branch,
  in Flux's order of precedence; an `OCIRepository` its digest, semver range
  or tag.
- **Release.** `spec.releaseName`, or Flux's default `[targetNamespace-]name`,
  in `spec.targetNamespace` or the object's namespace.
- **Values.** Each `spec.valuesFrom` entry in order, from a rendered
  `ConfigMap` or `Secret` (`data`, base64, or `stringData`), with `valuesKey`
  (default `values.yaml`), `targetPath` and `optional`; then `spec.values` on
  top. This is helm-controller's order. `valuesFiles`, and the older
  `valuesFile` before them, are passed as values files from the repository.
- **Post-renderers.** Kustomize `images` replacements apply to the images,
  since they change them. Patches don't apply; the release says so.

### Argo CD Application

- **Chart.** Each source of `spec.source` or `spec.sources` with a chart: a
  `chart` from a Helm repository; a `chart` from an OCI repository, which
  Argo CD names without a scheme; an `oci://` artifact; or a `path` in a git
  repository at `targetRevision`. A path without a `Chart.yaml`, or a
  `directory`, `kustomize` or `plugin` source, isn't a Helm chart.
- **Release.** `helm.releaseName`, or the Application's name, in
  `helm.namespace` or `destination.namespace`.
- **Values.** `helm.valueFiles` from the chart's directory, then
  `helm.valuesObject`, which replaces `helm.values` when both are set, then
  `helm.parameters` as `--set`, or `--set-string` with `forceString`. This
  follows Argo CD's `helmTemplate` and `ValuesYAML`.

### Rendering

Charts are fetched with `helm pull --untar`, or a shallow `git fetch` of the
revision into an empty repository. That works for a branch, a tag, a ref or
a commit. Each chart is fetched once per check, and each git revision once
for every chart in it. Each release renders once for the same values across
the configurations `--configurations pairwise` renders. A chart in git whose
dependencies aren't vendored gets `helm dependency build`. A followed
workload is named for the object that deploys it, for example `Deployment
kyverno (HelmRelease bigbang/kyverno)`.

A release that can't be fetched or rendered with the drill's values doesn't
stop the check. It's reported as an error, its images aren't checked, and
the check exits 2. A release the check doesn't follow by design, such as an
`ApplicationSet`, whose generators run in the cluster, or a source defined
outside the chart, is reported as skipped. A drill sees those.

With `--configurations pairwise`, the switches flip the releases too: an
umbrella's `enabled` values turn packages on, and an image a package brings
in is listed with the setting that needs it. A release only other
configurations deploy is marked so. A release that renders with the drill's
values but not in some other configuration, such as cert-manager's Let's
Encrypt issuer turned on without an email address, is counted with the
release and its first error. It doesn't fail the check, since it needs values
a site would give, as a setting that doesn't render on its own does.

Each helm and git command has ten minutes. A git transfer slower than 1 kB/s
for a minute ends sooner. Either way the release fails and the check goes on.
On Linux and macOS a command runs in its own process group, and the whole
group is killed, so git's HTTP helper doesn't outlive it.

The chart's image annotation needn't list the images of the releases it
deploys. So they aren't reported as missing from it, but an annotation that
lists them isn't faulted either.

Without the flag, the check says how many HelmReleases and Applications the
charts deploy and suggests it.

### Safety

Following releases fetches what the chart names. Git runs with
`GIT_ALLOW_PROTOCOL=https:http:ssh:git`, so `ext::` and `file://` URLs don't
run, with `GIT_TERMINAL_PROMPT=0` and SSH in batch mode, so a private
repository fails rather than waits. URLs and revisions that look like flags
are refused, and a chart path or values file that leaves its repository is an
error. Values from Secrets are written to files in the check's temporary
directory, which it removes.

### Istio's `image: auto`

Istio's gateway charts name the proxy container's image `auto`, which the
sidecar injector replaces. In a pod template that Istio injects (the
`inject.istio.io/templates` annotation, or `sidecar.istio.io/inject: "true"`),
`auto` is no longer reported as the image `docker.io/library/auto:latest`.
This applies with or without following.

## Measurements

Big Bang 4.4.0's chart from git, default values, Helm 3.14, on a laptop with
nothing cached:

| | Releases | Workloads | Images | Time |
|---|---|---|---|---|
| `gapdrill check` | 20 found, not followed | 0 | 0 | 1.5 s |
| `gapdrill check --follow-releases` | 20 rendered | 47 | 35 run, 2 passed | 3.8 s |
| `… --configurations pairwise` | 44 rendered, 24 only in other configurations | 119 | 73 | 51 s |

With pairwise, 78 configurations of Big Bang's 77 switches cover all 10,804
pairs of settings, and 38 images are listed with the package setting that
brings each in. Four releases didn't render in some configurations without
site values: Alloy (a log destination), Anchore Enterprise (an external
PostgreSQL endpoint), cert-manager (an email address for Let's Encrypt) and
GitLab (object storage).

With the default values, every image found is in Big Bang's own
`package-images.yaml` for those packages: 37 of its 59. The rest include images operators create, such as
Prometheus and Alertmanager; Istio's injected proxy; and images of tests and
of features the default values leave off. These need a drill.

## Alternatives considered

- **Render with Flux's or Argo CD's libraries.** That would be exact, but it
  brings in two controllers' dependency trees for value merging that takes a
  page of code. The merge orders come from their source and are tested.
- **Run the controllers in a kind cluster.** `gapdrill run` already does
  this, and it sees what static rendering can't. `check` is meant to take
  seconds.
- **Follow by default.** It fetches from the network and runs git, which a
  check that only rendered a local chart never did. Opt-in keeps that a
  choice.

## Limits

- Sources defined outside the rendered charts, such as a shared
  `HelmRepository` in `flux-system`, aren't followed.
- GitRepository semver ranges, `ApplicationSet`s, Argo CD value files from
  other sources (`$values/...`) or URLs, file parameters, `directory`,
  Kustomize and plugin sources, and Flux post-renderer patches.
- Flux's `valuesFiles` replace a chart's `values.yaml`; the check merges them
  over it and says so.
- With `--registry-override`, the override sets the drill's charts' values. A
  followed release's images move only if the chart passes the override down
  to it, which is what a site gets too.
- Credentials: private Helm repositories and registries need the same login
  `helm pull` uses, and private git repositories an SSH agent or credential
  helper.
