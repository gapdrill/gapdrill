// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	testregistry "github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/gapdrill/gapdrill/internal/mirror"
)

func writeTestArchive(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "site.tar")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(f)
	if err := errors.Join(tw.AddFS(os.DirFS(dir)), tw.Close(), f.Close()); err != nil {
		t.Fatal(err)
	}
	return path
}

func archiveLayout(t *testing.T) (layout.Path, v1.Image) {
	t.Helper()
	p, err := layout.Write(t.TempDir(), empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	img, err := random.Image(128, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.AppendImage(img, layout.WithAnnotations(map[string]string{
		"io.containerd.image.name":          "archive.invalid/acme/worker:site",
		"org.opencontainers.image.ref.name": "site",
	})); err != nil {
		t.Fatal(err)
	}
	return p, img
}

func TestArchivePushPreservesImageAndIndex(t *testing.T) {
	p, img := archiveLayout(t)
	idx := mutate.AppendManifests(empty.Index, mutate.IndexAddendum{Add: img})
	if err := p.AppendIndex(idx, layout.WithAnnotations(map[string]string{
		"org.opencontainers.image.ref.name": "archive.invalid/acme/platforms:site",
	})); err != nil {
		t.Fatal(err)
	}
	digest, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if err := p.AppendImage(img, layout.WithAnnotations(map[string]string{
		"io.containerd.image.name": "archive.invalid/acme/pinned@" + digest.String(),
	})); err != nil {
		t.Fatal(err)
	}
	path := writeTestArchive(t, string(p))
	// Some tar writers pad past the end markers. The digest includes those bytes.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(make([]byte, 1024)); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	a, err := OpenArchive(ctx, path, "")
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if a.Digest != fmt.Sprintf("sha256:%x", sha256.Sum256(original)) || len(a.Images) != 3 {
		t.Fatalf("digest %s, images %v", a.Digest, a.Images)
	}
	// Replace the supplied tar before staging images in the registry. The run
	// must serve the original verified bytes.
	if err := os.WriteFile(path, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(testregistry.New(testregistry.Logger(log.New(io.Discard, "", 0))))
	defer srv.Close()
	reg := &Registry{HostAddr: strings.TrimPrefix(srv.URL, "http://")}
	indexDigest, err := idx.Digest()
	if err != nil {
		t.Fatal(err)
	}
	want := []v1.Hash{digest, indexDigest, digest}
	for i, image := range a.Images {
		actual, err := a.Push(ctx, reg, image)
		if err != nil || actual != want[i].String() {
			t.Fatalf("push %s: %q, %v", image, actual, err)
		}
		ref, err := name.ParseReference(image.MirrorReference(reg.HostAddr))
		if err != nil {
			t.Fatal(err)
		}
		got, err := remote.Get(ref)
		if err != nil || got.Digest != want[i] {
			t.Fatalf("get %s: %v, %v", ref, got, err)
		}
	}
	missing, _ := mirror.Parse("archive.invalid/acme/missing:site")
	if _, err := a.Push(ctx, reg, missing); err == nil {
		t.Fatal("imported a reference that was absent from the delivered archive")
	}
	ref, err := name.ParseReference(missing.MirrorReference(reg.HostAddr))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remote.Get(ref); err == nil {
		t.Fatal("the registry serves a missing image")
	}
}

func TestArchiveRejectsIncompleteOrAmbiguousContent(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		change     func(*testing.T, layout.Path, v1.Image)
	}{
		{"wrong layer bytes", "content digest does not match", func(t *testing.T, p layout.Path, img v1.Image) {
			m, err := img.Manifest()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(string(p), "blobs", "sha256", m.Layers[0].Digest.Hex), []byte("short"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"omitted layer", "archive blob", func(t *testing.T, p layout.Path, img v1.Image) {
			m, err := img.Manifest()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(string(p), "blobs", "sha256", m.Layers[0].Digest.Hex)); err != nil {
				t.Fatal(err)
			}
		}},
		{"conflicting tags", "assigns", func(t *testing.T, p layout.Path, _ v1.Image) {
			if err := p.AppendImage(empty.Image, layout.WithAnnotations(map[string]string{
				"org.opencontainers.image.ref.name": "archive.invalid/acme/worker:site",
			})); err != nil {
				t.Fatal(err)
			}
		}},
		{"ref label only", "needs an image reference", func(t *testing.T, p layout.Path, img v1.Image) {
			if err := p.AppendImage(img, layout.WithAnnotations(map[string]string{"org.opencontainers.image.ref.name": "latest"})); err != nil {
				t.Fatal(err)
			}
		}},
		{"descriptor size", "descriptor requires", func(t *testing.T, p layout.Path, _ v1.Image) {
			file := filepath.Join(string(p), "index.json")
			var root v1.IndexManifest
			if err := readArchiveJSON(file, &root); err != nil {
				t.Fatal(err)
			}
			root.Manifests[0].Size++
			data, err := json.Marshal(root)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, data, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, img := archiveLayout(t)
			tc.change(t, p, img)
			path := writeTestArchive(t, string(p))
			scratch := t.TempDir()
			t.Setenv("TMPDIR", scratch)
			if _, err := OpenArchive(t.Context(), path, ""); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
			entries, err := os.ReadDir(scratch)
			if err != nil || len(entries) != 0 {
				t.Fatalf("incomplete archive left staged files: %v, %v", entries, err)
			}
		})
	}
}

func TestArchiveCancelsAndRejectsDuplicateMetadata(t *testing.T) {
	var data bytes.Buffer
	tw := tar.NewWriter(&data)
	for range 2 {
		if err := tw.WriteHeader(&tar.Header{Name: "index.json", Typeflag: tar.TypeReg, Mode: 0o600}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "duplicate.tar")
	if err := os.WriteFile(path, data.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenArchive(t.Context(), path, ""); !errors.Is(err, os.ErrExist) {
		t.Fatalf("duplicate index: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := OpenArchive(ctx, path, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled import: %v", err)
	}
}
