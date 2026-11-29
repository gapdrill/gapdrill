# 0005. Drill the shipped OCI image archive

## Problem

A release team can publish a correct image list and still omit a layer, a
platform or an entire image from its offline delivery. Rebuilding a registry
from image names can also test a newer version of a mutable tag. The drill
needs the same bytes that travel to the site.

## Inputs

Use `bundle.ociArchive` in a drill, or `--oci-archive` with `run --chart`
and `init`. The archive is a regular, uncompressed tar of an OCI image layout
1.0.0 with `oci-layout`, `index.json` and `blobs/<algorithm>/<digest>` at
its root. A valid empty index represents a delivery containing zero images.
The archive and the existing registry-backed inputs (`images` and
`imagesFile`) are mutually exclusive.

Each top-level image or platform index identifies the name that a workload
pulls. Use the `io.containerd.image.name` annotation when available.
Otherwise set `org.opencontainers.image.ref.name` to an image reference such
as `registry.example/team/app:1.0` or `busybox:1.36.1`. A bare OCI label
such as `latest` gives insufficient information to identify the repository.
Nested platform descriptors inherit the top-level repository. Multiple names
can identify one manifest. Conflicting definitions for the same normalized
name make the input invalid.

## Pin the delivery in a release pipeline

An optional `bundle.archiveDigest` identifies the approved archive using
`sha256:` followed by 64 lowercase hexadecimal digits. A pipeline can supply
the same value independently with `--archive-digest` on `run` or `validate`.
It also works with `run --chart`. Using the flag with `init` writes the pin
into the drill. If both a drill and a flag supply a pin, they must agree.
An explicitly empty flag is invalid, including when a CI variable is empty.

Gapdrill compares the pin with the digest of the exact stream it staged.
A mismatch returns exit 3 before Docker, prints the expected and observed
digests, and creates no drill report. A release team can pin a value from
its signed release metadata. Digest comparison establishes agreement with
that value. Signature verification belongs to the process that supplies it.

## Staging and execution

Gapdrill reads the tar once, hashes the full byte stream and stages the
layout in a private temporary directory. Only the two layout metadata files
and digest-named regular blobs are materialized. Archive links are never
followed. Every blob is checked against its digest. Before starting Docker,
the importer checks the size and presence of every referenced manifest,
image config and layer, including entries of platform indexes. The per-file
limit for JSON metadata is 16 MiB. Layers stream to disk. Allow temporary
space for a copy of the image blobs.

The drill publishes the staged objects to its local registry under the same
mirror names used for registry-backed drills. It preserves manifest and
index digests, including for digest-pinned workloads. Upstream registry
credentials and pulls are unnecessary for loading the archive. Replacing
the source tar during a drill cannot change the snapshot used for image
pushes. The temporary image data is removed when validation or the run ends.

An omitted image is diagnosed when an operation asks for it in a strict
drill. A referenced but absent or corrupted blob makes the archive invalid
and returns exit 3. Learn mode still allows the nodes to fetch additional
images and marks the report accordingly. Docker may still fetch gapdrill's
registry and kind node images during cluster setup. A remote Helm chart can
also require network access from the host.

## Evidence

The optional `bundle.archiveDigest` in `report.json` is the SHA-256 of the
tar, including tar headers and padding. The digest also appears in
`report.md`. It identifies the image delivery used by this run, including
when cluster setup fails. Read the verdict, isolation status and operation
results to decide what succeeded. The chart and its values are separate drill
inputs. Existing image-list reports keep their format.

[OCI image layout specification](https://github.com/opencontainers/image-spec/blob/v1.1.1/image-layout.md)
