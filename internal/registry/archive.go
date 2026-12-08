// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/klauspost/compress/zstd"

	"github.com/gapdrill/gapdrill/internal/mirror"
)

// Archive is a private snapshot of the OCI layout shipped in a file: an OCI
// image-layout tar, or the images of a Zarf package. Its digest covers the
// entire shipped file as it is, compressed or not.
type Archive struct {
	Digest      string
	Images      []mirror.Image
	Format      ArchiveFormat
	dir         string
	index       v1.ImageIndex
	descriptors map[mirror.Image]v1.Descriptor
}

// ArchiveFormat says where the OCI image layout sits in a shipped file.
type ArchiveFormat struct {
	// Kind names the format in reports and messages.
	Kind string
	// prefix is the layout's directory inside the tar, "" for its root.
	prefix string
	// zarf packages may be zstd-compressed, must have a zarf.yaml, and may
	// ship no images at all.
	zarf bool
}

// The supported formats.
var (
	OCIArchiveFormat  = ArchiveFormat{Kind: "OCI archive"}
	ZarfPackageFormat = ArchiveFormat{Kind: "Zarf package", prefix: "images/", zarf: true}
)

// zstdMagic starts every zstd frame (RFC 8878).
var zstdMagic = []byte{0x28, 0xb5, 0x2f, 0xfd}

// OpenArchive stages and checks an OCI image-layout tar before any registry
// or cluster is started. The caller owns the snapshot until Close.
func OpenArchive(ctx context.Context, filename, expectedDigest string) (*Archive, error) {
	return openArchive(ctx, filename, expectedDigest, OCIArchiveFormat)
}

// OpenZarfPackage stages and checks the images of a Zarf package, as
// `zarf package create` writes it: a tar, usually zstd-compressed, with the
// images as an OCI image layout under images/. Nothing else in the package is
// written to disk.
func OpenZarfPackage(ctx context.Context, filename, expectedDigest string) (*Archive, error) {
	return openArchive(ctx, filename, expectedDigest, ZarfPackageFormat)
}

func openArchive(ctx context.Context, filename, expectedDigest string, format ArchiveFormat) (*Archive, error) {
	info, err := os.Stat(filename)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a regular %s file", filename, format.Kind)
	}
	f, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	dir, err := os.MkdirTemp("", "gapdrill-oci-")
	if err != nil {
		return nil, err
	}
	a := &Archive{Format: format, dir: dir, descriptors: make(map[mirror.Image]v1.Descriptor)}
	err = a.stage(ctx, f)
	if err == nil && expectedDigest != "" && a.Digest != expectedDigest {
		err = fmt.Errorf("archive digest mismatch: expected %s, got %s", expectedDigest, a.Digest)
	}
	if err == nil {
		err = a.readIndex(ctx)
	}
	if err != nil {
		a.Close()
		return nil, fmt.Errorf("read %s %s: %w", format.Kind, filename, err)
	}
	return a, nil
}

// Close removes the private image blobs, including after a failed drill.
func (a *Archive) Close() { _ = os.RemoveAll(a.dir) }

// Archive reads can span large layers. Check the drill deadline between reads.
type archiveReader struct {
	ctx context.Context
	r   io.Reader
}

func (r archiveReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

const maxArchiveJSON = 16 << 20

func (a *Archive) stage(ctx context.Context, source io.Reader) error {
	sum := sha256.New()
	// Every byte of the file passes through the hash once, however much of it
	// the decompressor and the tar reader consume.
	input := bufio.NewReader(io.TeeReader(archiveReader{ctx, source}, sum))
	var stream io.Reader = input
	if a.Format.zarf {
		head, _ := input.Peek(len(zstdMagic))
		switch {
		case bytes.Equal(head, zstdMagic):
			dec, err := zstd.NewReader(input, zstd.WithDecoderConcurrency(1))
			if err != nil {
				return err
			}
			defer dec.Close()
			stream = dec
		case len(head) > 0 && head[0] == '{':
			// zarf package create --max-package-size writes a JSON part000.
			return errors.New("this is the first part of a split Zarf package; join the parts after it into one file and use that")
		}
	}
	tr := tar.NewReader(stream)
	sawManifest := false
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		entry := strings.TrimPrefix(h.Name, "./")
		if a.Format.zarf && entry == "zarf.yaml" {
			sawManifest = true
		}
		if a.Format.prefix != "" {
			rest, ok := strings.CutPrefix(entry, a.Format.prefix)
			if !ok {
				continue // the rest of the package isn't image content
			}
			entry = rest
		}
		if h.Typeflag == tar.TypeDir {
			continue
		}
		var blob v1.Hash
		switch {
		case entry == "oci-layout" || entry == "index.json":
			if h.Size > maxArchiveJSON {
				return fmt.Errorf("%s exceeds %d bytes", entry, maxArchiveJSON)
			}
		case strings.HasPrefix(entry, "blobs/"):
			algorithm, hex, ok := strings.Cut(strings.TrimPrefix(entry, "blobs/"), "/")
			if !ok {
				return fmt.Errorf("invalid OCI blob path %q", entry)
			}
			blob, err = v1.NewHash(algorithm + ":" + hex)
			if err != nil {
				return fmt.Errorf("invalid OCI blob path %q: %w", entry, err)
			}
			if err := os.MkdirAll(filepath.Join(a.dir, "blobs", blob.Algorithm), 0o700); err != nil {
				return err
			}
		default:
			// Exporters can add other formats alongside the layout. Never
			// materialize unrelated tar members or follow links.
			continue
		}
		if h.Typeflag != tar.TypeReg {
			return fmt.Errorf("%s must be a regular tar member", entry)
		}
		if err := a.writeMember(entry, blob, tr); err != nil {
			return err
		}
	}
	if a.Format.zarf && !sawManifest {
		return errors.New("no zarf.yaml at the root: not a Zarf package")
	}
	// tar.Reader stops at the end markers. The shipped file can have more
	// padding, and a compressed one more frames.
	if _, err := io.Copy(io.Discard, input); err != nil {
		return err
	}
	a.Digest = fmt.Sprintf("sha256:%x", sum.Sum(nil))
	return nil
}

func (a *Archive) writeMember(entry string, blob v1.Hash, data io.Reader) error {
	f, err := os.OpenFile(filepath.Join(a.dir, filepath.FromSlash(entry)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("%s: %w", entry, err)
	}
	var out io.Writer = f
	var digest hash.Hash
	if blob.Algorithm != "" {
		digest, err = v1.Hasher(blob.Algorithm)
		if err != nil {
			f.Close()
			return err
		}
		out = io.MultiWriter(f, digest)
	}
	_, err = io.Copy(out, data)
	if err == nil && digest != nil && fmt.Sprintf("%x", digest.Sum(nil)) != blob.Hex {
		err = fmt.Errorf("content digest does not match %s", blob)
	}
	return errors.Join(err, f.Close())
}

func (a *Archive) readIndex(ctx context.Context) error {
	var version struct{ ImageLayoutVersion string }
	if err := readArchiveJSON(filepath.Join(a.dir, "oci-layout"), &version); err != nil {
		if errors.Is(err, os.ErrNotExist) && a.Format.zarf && !exists(filepath.Join(a.dir, "index.json")) {
			// A Zarf package of charts or manifests alone ships no images.
			a.index = empty.Index
			return nil
		}
		if errors.Is(err, os.ErrNotExist) {
			return errors.New("missing oci-layout metadata, expected an OCI image-layout tar")
		}
		return fmt.Errorf("oci-layout: %w", err)
	}
	if version.ImageLayoutVersion != "1.0.0" {
		return fmt.Errorf("unsupported OCI image layout version %q", version.ImageLayoutVersion)
	}
	var root v1.IndexManifest
	if err := readArchiveJSON(filepath.Join(a.dir, "index.json"), &root); err != nil {
		return err
	}
	if root.SchemaVersion != 2 || root.Manifests == nil {
		return errors.New("index.json must be a schema version 2 image index with a manifests array")
	}
	checked := make(map[v1.Hash]types.MediaType)
	for _, d := range root.Manifests {
		if err := a.checkManifest(ctx, d, checked); err != nil {
			return err
		}
		ref := d.Annotations["io.containerd.image.name"]
		if ref == "" {
			ref = d.Annotations["org.opencontainers.image.ref.name"]
			if !strings.ContainsAny(ref, "/:@") {
				return fmt.Errorf("%s needs an image reference in its top-level annotations (got %q)", d.Digest, ref)
			}
		}
		img, err := mirror.Parse(ref)
		if err != nil {
			return err
		}
		if img.Digest != "" && img.Digest != d.Digest.String() {
			return fmt.Errorf("image name %q disagrees with archive descriptor %s", ref, d.Digest)
		}
		if prior, ok := a.descriptors[img]; ok {
			if prior.Digest != d.Digest {
				return fmt.Errorf("archive assigns %s to both %s and %s", img, prior.Digest, d.Digest)
			}
			continue
		}
		a.Images = append(a.Images, img)
		a.descriptors[img] = d
	}
	var err error
	a.index, err = layout.Path(a.dir).ImageIndex()
	return err
}

func readArchiveJSON(path string, target any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxArchiveJSON+1))
	if err != nil {
		return err
	}
	if len(data) > maxArchiveJSON {
		return fmt.Errorf("%s exceeds %d bytes", filepath.Base(path), maxArchiveJSON)
	}
	return json.Unmarshal(data, target)
}

// Blob names have already been verified against the staged bytes. Check the
// referenced sizes and graph as well, before a push can partially populate a registry.
func (a *Archive) blobPath(d v1.Descriptor) (string, error) {
	if d.Digest.Algorithm == "" {
		return "", errors.New("OCI descriptor has no digest")
	}
	path := filepath.Join(a.dir, "blobs", d.Digest.Algorithm, d.Digest.Hex)
	st, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("archive blob %s is missing", d.Digest)
	}
	if err != nil {
		return "", fmt.Errorf("archive blob %s: %w", d.Digest, err)
	}
	if st.Size() != d.Size {
		return "", fmt.Errorf("archive blob %s has %d bytes, descriptor requires %d", d.Digest, st.Size(), d.Size)
	}
	return path, nil
}

func (a *Archive) checkManifest(ctx context.Context, d v1.Descriptor, checked map[v1.Hash]types.MediaType) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path, err := a.blobPath(d)
	if err != nil {
		return err
	}
	if checked[d.Digest] == d.MediaType && d.MediaType != "" {
		return nil
	}
	switch {
	case d.MediaType.IsIndex():
		var m v1.IndexManifest
		if err := readArchiveJSON(path, &m); err != nil {
			return err
		}
		if m.SchemaVersion != 2 || m.Manifests == nil {
			return fmt.Errorf("invalid image index %s", d.Digest)
		}
		for _, child := range m.Manifests {
			if err := a.checkManifest(ctx, child, checked); err != nil {
				return err
			}
		}
	case d.MediaType.IsImage():
		var m v1.Manifest
		if err := readArchiveJSON(path, &m); err != nil {
			return err
		}
		if m.SchemaVersion != 2 || m.Layers == nil {
			return fmt.Errorf("invalid image manifest %s", d.Digest)
		}
		configPath, err := a.blobPath(m.Config)
		if err != nil {
			return err
		}
		if m.Config.Size > maxArchiveJSON {
			return fmt.Errorf("image config %s exceeds %d bytes", m.Config.Digest, maxArchiveJSON)
		}
		if m.Config.MediaType.IsConfig() {
			var config v1.ConfigFile
			if err := readArchiveJSON(configPath, &config); err != nil {
				return fmt.Errorf("image config %s: %w", m.Config.Digest, err)
			}
		}
		for _, child := range m.Layers {
			if _, err := a.blobPath(child); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unsupported archive manifest type %q for %s", d.MediaType, d.Digest)
	}
	checked[d.Digest] = d.MediaType
	return nil
}

// Push copies the archived manifest (or complete platform index) and blobs
// into the local bundle registry under the original image's mirror name.
func (a *Archive) Push(ctx context.Context, reg *Registry, img mirror.Image) (string, error) {
	d, ok := a.descriptors[img]
	if !ok {
		return "", fmt.Errorf("%s is absent from the archive", img)
	}
	dst, err := name.ParseReference(img.MirrorReference(reg.HostAddr))
	if err != nil {
		return "", err
	}
	var content remote.Taggable
	if d.MediaType.IsIndex() {
		content, err = a.index.ImageIndex(d.Digest)
	} else {
		content, err = a.index.Image(d.Digest)
	}
	if err != nil {
		return "", err
	}
	if err := remote.Push(dst, content, remote.WithContext(ctx), remote.WithUserAgent("gapdrill"), remote.WithNondistributable); err != nil {
		return "", fmt.Errorf("push archived image %s: %w", img, err)
	}
	return d.Digest.String(), nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
