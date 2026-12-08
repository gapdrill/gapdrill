// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	testregistry "github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/klauspost/compress/zstd"
)

// zarfPackage writes a package laid out as `zarf package create` writes one
// (Zarf v1.1.0): zarf.yaml, checksums.txt and components/ at the root, and
// the images as an OCI image layout under images/. An empty layoutDir ships no
// images. It returns the file's path.
func zarfPackage(t *testing.T, layoutDir string, compress bool, manifest bool) string {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	file := func(name, content string) {
		t.Helper()
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, content); err != nil {
			t.Fatal(err)
		}
	}
	dir := func(name string) {
		t.Helper()
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Typeflag: tar.TypeDir}); err != nil {
			t.Fatal(err)
		}
	}
	dir("components/")
	file("components/web.tar", "chart and manifests")
	// Members outside images/ are never materialized, links included.
	if err := tw.WriteHeader(&tar.Header{Name: "components/escape", Linkname: "/etc/passwd", Typeflag: tar.TypeSymlink}); err != nil {
		t.Fatal(err)
	}
	file("checksums.txt", "")
	if layoutDir != "" {
		err := filepath.WalkDir(layoutDir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(layoutDir, path)
			if err != nil {
				return err
			}
			name := "images/" + filepath.ToSlash(rel)
			if d.IsDir() {
				dir(strings.TrimSuffix(name, "/.") + "/")
				return nil
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			file(name, string(b))
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if manifest {
		file("zarf.yaml", "kind: ZarfPackageConfig\nmetadata:\n  name: web\nbuild:\n  architecture: amd64\n")
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	suffix := ".tar"
	if compress {
		enc, err := zstd.NewWriter(nil)
		if err != nil {
			t.Fatal(err)
		}
		data = enc.EncodeAll(data, nil)
		suffix = ".tar.zst"
	}
	path := filepath.Join(t.TempDir(), "zarf-package-web-amd64-1.0.0"+suffix)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestZarfPackageImages(t *testing.T) {
	for _, compress := range []bool{true, false} {
		t.Run(fmt.Sprintf("compressed=%v", compress), func(t *testing.T) {
			p, img := archiveLayout(t)
			path := zarfPackage(t, string(p), compress, true)
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			pin := fmt.Sprintf("sha256:%x", sha256.Sum256(original))
			ctx := t.Context()
			a, err := OpenZarfPackage(ctx, path, pin)
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			// The digest is of the file that ships, compressed or not.
			if a.Digest != pin || a.Format != ZarfPackageFormat {
				t.Fatalf("digest %s, format %+v", a.Digest, a.Format)
			}
			if len(a.Images) != 1 || a.Images[0].String() != "archive.invalid/acme/worker:site" {
				t.Fatalf("images %v", a.Images)
			}
			if _, err := os.Lstat(filepath.Join(a.dir, "escape")); err == nil {
				t.Fatal("a member outside images/ was written to disk")
			}

			srv := httptest.NewServer(testregistry.New(testregistry.Logger(log.New(io.Discard, "", 0))))
			defer srv.Close()
			reg := &Registry{HostAddr: strings.TrimPrefix(srv.URL, "http://")}
			got, err := a.Push(ctx, reg, a.Images[0])
			want, _ := img.Digest()
			if err != nil || got != want.String() {
				t.Fatalf("push: %q, %v; want %s", got, err, want)
			}
			ref, err := name.ParseReference(a.Images[0].MirrorReference(reg.HostAddr))
			if err != nil {
				t.Fatal(err)
			}
			if d, err := remote.Get(ref); err != nil || d.Digest != want {
				t.Fatalf("the registry serves %v, %v; want %s", d, err, want)
			}
		})
	}
}

func TestZarfPackageWithoutImages(t *testing.T) {
	a, err := OpenZarfPackage(t.Context(), zarfPackage(t, "", true, true), "")
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if len(a.Images) != 0 {
		t.Fatalf("images %v, want none", a.Images)
	}
}

func TestZarfPackageRejects(t *testing.T) {
	p, _ := archiveLayout(t)
	split := filepath.Join(t.TempDir(), "zarf-package-web-amd64-1.0.0.tar.zst.part000")
	if err := os.WriteFile(split, []byte(`{"Sha256Sum":"abc","Bytes":10,"Count":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ociOnly := writeTestArchive(t, string(p))
	for _, tc := range []struct {
		name, path, pin, want string
	}{
		{"no zarf.yaml", zarfPackage(t, string(p), true, false), "", "not a Zarf package"},
		{"a plain OCI archive", ociOnly, "", "not a Zarf package"},
		{"the first part of a split package", split, "", "split Zarf package"},
		{"another digest", zarfPackage(t, string(p), true, true), "sha256:" + strings.Repeat("0", 64), "digest mismatch"},
		{"not zstd or tar", writeFile(t, "zstd? no"), "", "Zarf package"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, err := OpenZarfPackage(t.Context(), tc.path, tc.pin)
			if err == nil {
				a.Close()
				t.Fatal("want an error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q, want %q", err, tc.want)
			}
		})
	}
}

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "package.tar.zst")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
