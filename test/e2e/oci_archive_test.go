// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"archive/tar"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/google/go-containerregistry/pkg/crane"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"

	"github.com/gapdrill/gapdrill/internal/report"
)

// The test fixture uses public BusyBox bytes under an unreachable private
// name. The drill itself can get the working image only from the delivered tar.
func TestDrillShippedOCIArchive(t *testing.T) {
	const shipped = "archive.invalid/site/worker:1"
	const omitted = "archive.invalid/site/helper:1"
	dir := t.TempDir()
	path := filepath.Join(dir, "site.tar")
	pin := writeArchive(t, path, busybox(t), shipped)
	chart := filepath.Join(dir, "chart")
	if err := os.MkdirAll(filepath.Join(chart, "templates"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(chart, "Chart.yaml"), []byte("apiVersion: v2\nname: delivery\nversion: 1.0.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	workloads := fmt.Sprintf(`apiVersion: v1
kind: Pod
metadata:
  name: worker
spec:
  containers:
    - name: worker
      image: %s
      command: [sleep, "600"]
---
apiVersion: v1
kind: Pod
metadata:
  name: helper
  annotations: {"helm.sh/hook": test}
spec:
  restartPolicy: Never
  containers:
    - name: helper
      image: %s
      command: [echo, tested]
`, shipped, omitted)
	if err := os.WriteFile(filepath.Join(chart, "templates", "workloads.yaml"), []byte(workloads), 0o600); err != nil {
		t.Fatal(err)
	}

	r, code, _ := gapdrill(t, "--chart", chart, "--oci-archive", path, "--archive-digest", pin)
	if code != 1 || r.Verdict != report.Failed || !r.Isolation.Verified || r.Isolation.Learn {
		t.Fatalf("want a failed strict drill, got exit %d, report %+v", code, r)
	}
	if r.Bundle.ArchiveDigest != pin || len(r.Bundle.Images) != 1 || r.Bundle.Images[0] != shipped {
		t.Fatalf("wrong delivered archive: %+v", r.Bundle)
	}
	if op := operation(t, r, "install"); op.Status != report.StatusPassed {
		t.Fatalf("bundled worker failed to start: %+v", op)
	}
	op := operation(t, r, "chart-tests")
	if op.Status != report.StatusFailed || !hasFinding(op, report.MissingImage, func(f report.Finding) bool { return f.Image == omitted }) {
		t.Fatalf("want the omitted helper on the chart test: %+v", op)
	}
}

// busybox returns BusyBox for the node's architecture. Tests ship its bytes
// under names no registry serves, so a drill can get them only from a tar.
func busybox(t *testing.T) v1.Image {
	t.Helper()
	img, err := crane.Pull("docker.io/library/busybox:1.36.1", crane.WithContext(t.Context()),
		crane.WithPlatform(&v1.Platform{OS: "linux", Architecture: runtime.GOARCH}))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// writeArchive writes an uncompressed OCI image-layout tar to path that ships
// img under each name, and returns the tar's SHA-256 pin.
func writeArchive(t *testing.T, path string, img v1.Image, names ...string) string {
	t.Helper()
	lp, err := layout.Write(filepath.Join(t.TempDir(), "layout"), empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if err := lp.AppendImage(img, layout.WithAnnotations(map[string]string{"org.opencontainers.image.ref.name": name})); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(f)
	if err := errors.Join(tw.AddFS(os.DirFS(string(lp))), tw.Close(), f.Close()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256(data))
}
