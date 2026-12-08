// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/gapdrill/gapdrill/internal/report"
)

// TestDrillZarfPackage drills a package that the zarf CLI itself created, so
// the test fails if Zarf's package format moves away from what gapdrill
// reads. CI installs a pinned zarf and sets GAPDRILL_E2E_REQUIRE_ZARF, so the
// test can't be skipped there.
func TestDrillZarfPackage(t *testing.T) {
	zarf, err := exec.LookPath("zarf")
	if err != nil {
		if os.Getenv("GAPDRILL_E2E_REQUIRE_ZARF") != "" {
			t.Fatal("zarf isn't on PATH")
		}
		t.Skip("zarf isn't on PATH")
	}
	const (
		shipped = "docker.io/library/busybox:1.36.1"
		omitted = "docker.io/library/busybox:1.37.0"
	)
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("package/zarf.yaml", `kind: ZarfPackageConfig
metadata:
  name: gapdrill-e2e
  version: 1.0.0
components:
  - name: worker
    required: true
    images:
      - `+shipped+`
`)
	create := exec.Command(zarf, "package", "create", filepath.Join(dir, "package"), "--confirm", "--skip-sbom",
		"--output", filepath.Join(dir, "out"), "--architecture", runtime.GOARCH, "--no-color")
	create.Stdout, create.Stderr = os.Stdout, os.Stderr
	if err := create.Run(); err != nil {
		t.Fatalf("zarf package create: %v", err)
	}
	pkgs, err := filepath.Glob(filepath.Join(dir, "out", "zarf-package-gapdrill-e2e-*.tar.zst"))
	if err != nil || len(pkgs) != 1 {
		t.Fatalf("want one zstd package, got %v, %v", pkgs, err)
	}
	data, err := os.ReadFile(pkgs[0])
	if err != nil {
		t.Fatal(err)
	}
	pin := fmt.Sprintf("sha256:%x", sha256.Sum256(data))

	write("chart/Chart.yaml", "apiVersion: v2\nname: delivery\nversion: 1.0.0\n")
	write("chart/templates/workloads.yaml", `apiVersion: v1
kind: Pod
metadata:
  name: worker
spec:
  containers:
    - name: worker
      image: `+shipped+`
      command: [sleep, "600"]
---
apiVersion: v1
kind: Pod
metadata:
  name: checker
  annotations: {"helm.sh/hook": test}
spec:
  restartPolicy: Never
  containers:
    - name: checker
      image: `+omitted+`
      command: [echo, checked]
`)
	r, code, _ := gapdrill(t, "--chart", filepath.Join(dir, "chart"), "--zarf-package", pkgs[0], "--archive-digest", pin)
	if code != 1 || r.Verdict != report.Failed || !r.Isolation.Verified || !r.Isolation.PodVerified {
		t.Fatalf("want a failed strict drill, got exit %d, report %+v", code, r)
	}
	if r.Bundle.ArchiveFormat != "Zarf package" || r.Bundle.ArchiveDigest != pin {
		t.Errorf("report doesn't identify the Zarf package: %+v", r.Bundle)
	}
	if len(r.Bundle.Images) != 1 || r.Bundle.Images[0] != shipped {
		t.Errorf("bundle images %v, want only %s", r.Bundle.Images, shipped)
	}
	if op := operation(t, r, "install"); op.Status != report.StatusPassed {
		t.Errorf("the packaged image should install: %+v", op)
	}
	op := operation(t, r, "chart-tests")
	if op.Status != report.StatusFailed || !hasFinding(op, report.MissingImage, func(f report.Finding) bool { return f.Image == omitted }) {
		t.Errorf("want the image left out of the package on the chart test: %+v", op)
	}
}
