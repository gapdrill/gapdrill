# 0013. Registry override check and passed images

## Problem

Many disconnected sites can't configure containerd mirrors: their nodes are
managed, or a change board owns their configuration. They install charts with
a registry override instead, a value that points every image at the site's
registry: `global.imageRegistry` in Bitnami-style charts,
`privateRegistry.registryUrl` in Longhorn, `global.cattle.systemDefaultRegistry`
in Rancher's charts, one `image.repository` per component in others. An image
the override doesn't reach, such as a hook's hard-coded image or an image an
operator starts, keeps naming the public registry, and the site finds out when
the pull fails.

`gapdrill check` couldn't help, for a second reason: it read only the images
containers run. Operators are often told which images to start through a
variable or a flag. Longhorn's manager gets `--engine-image` and
`--instance-manager-image`, and its driver deployer gets
`CSI_ATTACHER_IMAGE` and five more CSI images. For Longhorn 1.13.1 the
check saw 3 images; the release needs 13.

## Design

### Passed images

The check now also reads the images a container passes to its program:

- the values of environment variables whose names contain `IMAGE`;
- the values of flags whose names contain `image`, as `--flag=value` or
  `--flag value`, in `command` and `args`.

Only full references with a tag or digest count. A bare repository, or a
value like `IfNotPresent`, is usually something the program completes or a
setting.

A passed image isn't always started: kube-prometheus-stack's operator gets
`--thanos-default-base-image` but starts Thanos only when it's configured.
So passed images are reported in their own section, with whether the bundle
has each, and one the bundle lacks is a warning. `--require-passed-images`
makes it a failure, for charts like Longhorn whose programs always start
them. A workload that runs the image it passes, or an image another workload
runs, is a rendered image as before. A chart's image annotation may declare
passed images; they no longer show as "no rendered workload names" them,
and an annotation that leaves them out isn't held to them.

### The registry override check

`gapdrill check --registry-override VALUES` renders the charts a second time
with the given values pointed at `registry.gapdrill.invalid`, and lists every
image, run or passed, that still names another registry. The `.invalid`
top-level domain never resolves (RFC 2606), so no image names it by chance.

`--registry-override auto` sets every value whose name says it sets a
registry or an image:

- **Registry values**, named `registry` or `registryUrl` or ending in
  `Registry`, with a string or empty value that isn't a URL, get the
  registry.
- **Repository and image values**, named `repository` or `image` or ending in
  `Repository` or `Image`, whose value is an image repository or reference,
  keep their path and any tag or digest under the registry:
  `ghcr.io/fluxcd/source-controller` becomes
  `registry.gapdrill.invalid/fluxcd/source-controller`. Charts such as Argo
  CD, Flux and CloudNativePG have no registry value and name each image's
  full repository instead.
- **Subcharts' values** count, under the dependency's alias or name, and a
  level down for theirs; their `global` values stay global. A chart's own
  value wins over a subchart's default at the same path. Without this, Argo
  CD's `redis-ha` test image and Kyverno's `reports-server` images looked
  unmovable when they aren't.

Since `auto` sets everything a site could, an image it doesn't move can't be
moved with values at all. Naming values, such as
`--registry-override global.imageRegistry`, answers whether that one value
is enough.

### Values joined to a registry value

Many charts build an image's reference from two values: Bitnami's
`common.images.image` prints `registry/repository:tag`, and Longhorn,
Kyverno and kube-prometheus-stack do the same. With both values moved, the
image names the registry twice, as
`registry.gapdrill.invalid/registry.gapdrill.invalid/bitnami/nginx`, which no
registry serves. The check flags such images, since a site that copied the
values would fail to pull them.

With `auto`, the check then finds the values behind them. Such an image ends
with a value's moved reference after a registry, so that value is joined to
a registry value. The check leaves the joined values out and renders every
configuration again. An image that still names the registry twice, for
example because a chart joins two registry values, is reported, and the
check exits 1.

Some images render in no configuration, such as Bitnami nginx's git-clone
image, which needs a repository URL. A value for such an image can't show
whether it's joined. If it's placed like a joined one, it's left out too:
the same name, next to a registry value of the same name, as
`metrics.image.repository` beside `metrics.image.registry` is placed like
`image.repository` beside `image.registry`. An alike value stays if a
rendered image carries its path, because then an image was built from it.
Leaving out a value only restores the chart's default, so this needs no
further render. The check prints the values it left out.

With `--configurations pairwise`, the override applies to every
configuration too: an optional exporter can ignore the override while every
default image honours it.

Without `--registry-override`, the check says how many such values the charts
have and suggests the flag. Exit code 1 means an image doesn't move; 2 means
the charts don't render with the override.

## Measurements

Charts as published, on a laptop, with Helm 3.14. "Passed" counts the passed
images that no container runs.

| Chart | Images run | Passed | Values `auto` finds | Left out, joined | `auto` | With `pairwise` (configurations) | Images not moved |
|---|---|---|---|---|---|---|---|
| longhorn 1.13.1 | 3 | 10 | 30 | 13 | 1.2 s | 1.3 s (12) | 0 |
| cert-manager v1.22.0 | 4 | 1 | 2 | 0 | 0.1 s | 1.0 s (18) | 0 |
| kube-prometheus-stack 96.14.1 | 7 | 1 | 45 | 22 | 0.6 s | 20.6 s (112) | 0 |
| argo-cd 10.21.2 | 3 | 0 | 11 | 0 | 0.7 s | 15.7 s (96) | 0 |
| kyverno 3.10.0 | 7 | 0 | 39 | 14 | 2.0 s | 29.9 s (60) | 0 |

cert-manager passes its ACME solver image in `--acme-http01-solver-image`;
kube-prometheus-stack passes Thanos as described above.

Up to v0.6.0, `auto` set every value it found, and the check tested only
each image's registry. Every image of Longhorn, kube-prometheus-stack and
Kyverno then named the registry twice: 13, 12 and 10 images with pairwise.
The check said they all moved, and this table said 0 images weren't moved.
Since v0.6.1, `auto` leaves out the joined values and every image moves.
cert-manager and Argo CD name each image's full repository and have no
joined values. Rendering again costs a second override pass on charts that
have joined values: with pairwise, kube-prometheus-stack takes 21 s instead
of 14 s, and Kyverno 30 s instead of 20 s, on the same laptop.

## Alternatives considered

- **Treat passed images as rendered images.** Simpler, and right for Longhorn,
  but it would fail the check for every kube-prometheus-stack bundle without
  Thanos. A check that fails good bundles stops being read.
- **`auto` sets registry values only.** It reports every image of Argo CD,
  Flux or CloudNativePG as unmovable, though a site moves them with their
  repository values.
- **Leave out a repository value when its map has a registry value.** This
  rule needs no render, and it's right for Bitnami's charts. But a chart can
  have a registry value its templates don't use, and the rule would then
  leave that image's only working value out. Rendering shows which values a
  chart joins, so the check renders; only values whose images no
  configuration renders are inferred, and then only from values rendering
  proved joined.
- **Only a drill.** A drill with no containerd mirrors, where only the site
  registry's name resolves ([idea 14](../ideas.md#14-registry-override-drills)),
  also catches images operators choose without a variable. It takes minutes
  per run and needs the bundle registry to serve images under the paths the
  override produces. The check comes first because it takes seconds; the drill
  remains the proof for what it can't see.

## Limits

- Passed images in flags whose names don't mention an image, such as the
  Prometheus operator's `--prometheus-config-reloader`, in bare repositories,
  in ConfigMaps, or in an operator's built-in defaults. A drill sees those.
- Values inside lists, and keys `--set` can't address plainly.
- A chart that uses the same subchart under two aliases gets the first alias.
- The check proves that every reference names the site's registry once, not
  that the site's registry uses the same paths; a site that flattens
  `library/busybox` to `busybox` needs its values to match.
- An alike value is inferred from its name and place, so it's left out
  without a render of its image. If a chart uses such a value but never
  renders its image, the printed values can miss it.
