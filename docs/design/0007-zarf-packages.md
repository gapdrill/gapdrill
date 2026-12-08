# 0007. Drill the shipped Zarf package

## Problem

Many teams that deliver to disconnected sites use
[Zarf](https://github.com/zarf-dev/zarf): `zarf package create` collects a
release's images, charts and manifests into one package file, which is moved
to the site and deployed with `zarf package deploy`. The images a site gets
are the images in that file. A drill against a separate image list tests what
the team meant to ship, not what it shipped.

Zarf decides what goes into a package from its `zarf.yaml`, and
`zarf dev find-images` finds images in rendered manifests. Neither runs the
release, so neither sees an image that a hook, a CronJob or an operator picks
at runtime.

## Input

`bundle.zarfPackage` in a drill, or `--zarf-package` with `run --chart` and
`init`, names the package file. It is the drill's only image source, like
`bundle.ociArchive`. `bundle.archiveDigest` and `--archive-digest` pin the
package file as it ships, compressed or not, so a release gate can require the
package its release metadata names.

## Package format

As of Zarf v1.1.0, read from its source (`src/pkg/packager/layout`):

- A package is a tar, zstd-compressed (`.tar.zst`) unless the package sets
  `metadata.uncompressed` (`.tar`).
- Its root holds `zarf.yaml`, `checksums.txt`, `components/` and, when the
  package has images, an OCI image layout under `images/`: `images/oci-layout`,
  `images/index.json` and `images/blobs/sha256/…`.
- Each image's manifest descriptor in `images/index.json` carries its full
  reference in `org.opencontainers.image.ref.name` (and
  `org.opencontainers.image.base.name`).
- `--max-package-size` splits a package into `.part000`, a JSON description,
  and parts that concatenate to the package.

## Design

The OCI archive importer ([0005](0005-oci-archives.md)) already stages an
image layout from a tar, checks every blob against its digest and every
manifest's references, and pushes the images under their original names. A
Zarf package is that layout inside a different envelope, so the importer gets
a format with three differences:

1. A stream that starts with the zstd magic number is decompressed. The digest
   is computed over the file's bytes, before decompression.
2. Only members under `images/` are read, with that prefix removed. Nothing
   else in the package is ever written to disk, links included.
3. The package must have a `zarf.yaml` at its root, or it isn't a Zarf
   package. A package without `images/` ships no images, which is a valid
   bundle: every pull fails, as at the site.

The first part of a split package starts with `{`. gapdrill says so and asks
for the joined file, rather than failing on a tar error.

The report records `bundle.archiveFormat: Zarf package` next to
`bundle.archiveDigest`.

## Testing

Unit tests build packages in Zarf's layout, compressed and not, and check the
images, the digest, members outside `images/`, packages without images and the
rejections. The e2e suite installs a pinned, checksum-verified `zarf` CLI,
creates a package with `zarf package create`, and drills it, so a change in
Zarf's format fails gapdrill's CI.

## Not in scope

- Deploying the package's own charts and manifests. The drill's release still
  comes from `release.chart`. Running a package's components as the release is
  possible future work.
- Verifying the package's signature (`zarf.yaml.sig`). Pin the file with
  `archiveDigest`, or verify it with Zarf before the drill.
- Split packages, which must be joined first.
