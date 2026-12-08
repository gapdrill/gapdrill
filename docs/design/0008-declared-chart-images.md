# 0008. Check the images a chart declares (HIP-0015)

## Problem

[HIP-0015](https://github.com/helm/community/blob/main/hips/hip-0015.md)
proposes a `helm.sh/images` annotation in `Chart.yaml` that lists the images a
chart uses, so tools that mirror images for air-gapped sites and build bills of
materials don't have to guess. It is a draft, and
[helm/helm#32742](https://github.com/helm/helm/pull/32742) proposes a parser
and lint rules for it. Many published charts already carry Artifact Hub's
`artifacthub.io/images` annotation, which has the same shape.

The chart author writes the list by hand. HIP-0015 notes that rendering a chart
misses images operators create at runtime. Helm doesn't check the list against
what a release renders or runs
([helm/community#463](https://github.com/helm/community/pull/463)). A list that
misses an image reaches the site as a bundle that misses it.

A drill already records every image the release's workloads use, including
hooks, CronJobs and operator-created pods. It can check the list.

## Design

### Declared images

gapdrill reads the annotation from every chart the drill installs: the
release's chart, each `helmUpgrade` chart, and their subcharts. It reads
subcharts both packaged (`charts/<sub>.tgz`) and unpacked
(`charts/<sub>/Chart.yaml`). A chart on disk is read where it is; any other
reference is fetched with `helm pull` on the online host.

`helm.sh/images` is parsed as helm/helm#32742 parses it:

- a YAML list;
- each entry needs a `name` and an `image`;
- `dependency` is optional;
- other fields, such as Artifact Hub's `whitelisted`, are ignored.

A chart without it falls back to `artifacthub.io/images`, read the same way.
An annotation that can't be read is a problem in the report, never a guess.

### Used images

The observer records the image of every container and init container in every
pod outside the cluster's own namespaces, with the pod's workload. Recording
uses the pod spec, so an image counts whether or not it could be pulled. That
covers a strict drill's missing images, and a learn run's upstream pulls.
Images are compared by registry, repository, and tag or digest, after the
normalization container runtimes apply (`busybox:1.36.1` is
`docker.io/library/busybox:1.36.1`).

### Results

`report.json` gets `chartImages`:

| Field | Contents |
|---|---|
| `annotated` | Whether any chart has an annotation |
| `annotations` | Which annotations were read |
| `declared` | The declared references |
| `used` | Every image used, with its workloads |
| `undeclared` | Used images no annotation lists, with their workloads |
| `notUsed` | Declared images nothing used. An operation the drill didn't run may need them. |
| `problems` | Charts or annotations that couldn't be read |

`report.md` gets a section. `chart-images.yaml` holds a ready-to-paste
`helm.sh/images` annotation for every image the drill saw, so a chart without
one can start from evidence.

The check doesn't change the drill's verdict: a missing list entry isn't an
offline failure by itself. `gapdrill verify-report --require-declared-images`
makes it a release gate. The gate fails when there's no annotation, when a
used image isn't listed, or when an annotation couldn't be read.

## Alternatives considered

- **Rendering the chart and comparing.** That is what Artifact Hub and most
  bundle tools do, and it misses runtime images, the gap HIP-0015 names.
- **Comparing with registry pulls.** Pull logs see only images that reached
  the registry, and by digest after a tag. Pod specs name every image as the
  workload wrote it, with its owner.

## Limits

- `notUsed` lists images the drill's operations didn't need. Report it, but
  don't remove an image from the annotation on that alone.
- Images named only by an ephemeral debug container aren't recorded.
