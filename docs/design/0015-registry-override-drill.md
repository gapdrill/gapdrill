# 0015. Registry override drills

## Problem

Some disconnected sites can't configure containerd mirrors. Their nodes are
managed, or a change board owns their configuration. They install charts
with a registry override instead, such as `global.imageRegistry` pointing at
the site's registry, and every image has to come from there under the
override's name.

`gapdrill check --registry-override` ([0013](0013-registry-override-check.md))
renders the charts with those values and names the images that don't move.
It reads manifests, so it can't see an image that an operator picks at
runtime without a variable, a hook an init container runs, or a controller
that rewrites an image. A drill sees those. But a drill with containerd
mirrors serves every registry's name, so it passes a release that names
`docker.io` and fails only at the site.

## Design

`gapdrill run --registry-override auto` (or the value names) drills the way
such a site installs.

### The values

The runner finds the values the way `gapdrill check --registry-override` does,
by rendering the charts with them. So a drill sets the same values the check
reports, including `auto`'s handling of repository values a chart joins to a
registry value. The values go after the release's own values and after each
upgrade's, so they win. A chart that doesn't render with them stops the drill
before a cluster starts.

### Serving only the site's names

The site registry is `registry.gapdrill.invalid`, the check's. Its name never
resolves (RFC 2606), and it doesn't need to: containerd reaches it through a
hosts file.

- **Bundle.** Each bundle image is copied into the bundle registry as usual,
  then served under the site registry's names for it:
  - its path, as a registry value makes it
    (`registry.gapdrill.invalid/bitnami/nginx`);
  - its registry and path, as a registry value joined to a repository that
    names a registry makes it
    (`registry.gapdrill.invalid/quay.io/jetstack/cert-manager-controller`);
  - for Docker Hub's official images, the short name as well as `library/…`.

  The aliases mount the layers from the image's own repository, so each costs
  one manifest write.
- **Containerd.** The nodes get two hosts files. `registry.gapdrill.invalid`
  points at the aliases. `_default` points every other registry's name at the
  bundle registry's root, where nothing is stored. A pull of
  `docker.io/acme/web` fails with "not found", even when the bundle has the
  image, and the registry's access log records the name. There is no
  per-registry mirror and no upstream fallback.

Isolation is the same as any drill: the egress rules, CoreDNS answering
NXDOMAIN, and the node and pod probes.

### The report

- `isolation.registryOverride` records the site registry, the values set, and
  the values left out.
- A pull by another registry's name becomes a `not-overridden` finding: the
  workload, the image, and whether the bundle has it.
- A pull of a site name the bundle doesn't serve is a `missing-image`, and its
  fix lists the names the site registry serves.
- Pulls of site names count as pulls of their bundle images, so
  `bundle.notPulled` and the `helm.sh/images` comparison use the bundle's
  names.

### With --control

The online control run serves the same site names. Other registries' names
fall back to the registries themselves, as in any control run. An operation
that failed only because an image wasn't overridden passes online, so its
cause is `offline`: a site without mirrors and without internet access can't
run it.

## Alternatives considered

- **A registry container named `registry.gapdrill.invalid` on the drill's
  network.** This would need DNS for the name on the nodes, and a second
  registry to fill. The hosts file reaches the same registry without either.
- **Rewrite images at admission, as Zarf's agent does.** That tests the
  rewriter, not the chart. A site that can't configure mirrors often can't
  add a mutating webhook either, and the point is whether the chart's values
  reach every image.
- **Let the user name the site registry.** A site's real name, such as
  `harbor.example.internal`, could collide with an image's own registry in
  the bundle. The check and the drill would then disagree about what moved.
  One name that no image can use keeps them in step.

## Limits

- Two bundle images with the same path on different registries, such as
  `docker.io/acme/web` and `quay.io/acme/web`, move to the same site name.
  The first is served, and the drill warns.
- `--learn` can't be combined with it: a learn run pulls by the images' own
  registries' names.
- The values are the ones the check finds. A site that also moves images
  with values the check can't recognize needs to set them with `--set` or
  the drill's values files.
