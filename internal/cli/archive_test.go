// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gapdrill/gapdrill/internal/report"
	"github.com/gapdrill/gapdrill/internal/runner"
	"github.com/gapdrill/gapdrill/internal/spec"
)

func TestOCIArchiveFromCLIToReport(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	data := writeEmptyArchive(t)
	if err := os.Mkdir("drills", 0o700); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := execute(t, "init", "--chart", "./web", "--oci-archive", "site images.tar", "-o", "drills/generated.yaml")
	if code != runner.ExitPassed {
		t.Fatalf("init exit %d: %s", code, stderr)
	}
	d, err := spec.Load("drills/generated.yaml")
	if err != nil || d.Bundle.OCIArchive != "../site images.tar" {
		t.Fatalf("relative archive path: %+v, %v", d, err)
	}
	if code, _, stderr := execute(t, "validate", "-f", "drills/generated.yaml"); code != runner.ExitPassed {
		t.Fatalf("validate exit %d: %s", code, stderr)
	}

	// A setup failure is enough to inspect the report without a Docker daemon.
	writeFile(t, "drills/check.yaml", `apiVersion: gapdrill/v1alpha1
kind: Drill
metadata: {name: delivery}
bundle: {ociArchive: "../site images.tar"}
release: {name: delivery, chart: ./web}
operations:
  - name: verify
    exec: {command: ["true"]}
`)
	t.Setenv("PATH", t.TempDir())
	code, _, stderr = execute(t, "run", "-f", "drills/check.yaml", "--report-dir", "report")
	if code != runner.ExitError {
		t.Fatalf("expected setup failure, got exit %d: %s", code, stderr)
	}
	var r report.Report
	js, err := os.ReadFile(filepath.Join("report", "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(js, &r); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("sha256:%x", sha256.Sum256(data))
	if r.Verdict != report.Errored || r.Bundle.ArchiveDigest != want {
		t.Fatalf("unexpected archive evidence: %s", js)
	}
	md, err := os.ReadFile(filepath.Join("report", "report.md"))
	if err != nil || !strings.Contains(string(md), want) {
		t.Fatalf("Markdown archive evidence: %s, %v", md, err)
	}
}

func writeEmptyArchive(t *testing.T) []byte {
	t.Helper()
	writeFile(t, "layout/oci-layout", `{"imageLayoutVersion":"1.0.0"}`)
	writeFile(t, "layout/index.json", `{"schemaVersion":2,"manifests":[]}`)
	var data bytes.Buffer
	tw := tar.NewWriter(&data)
	if err := tw.AddFS(os.DirFS("layout")); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("site images.tar", data.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func TestArchiveDigestPin(t *testing.T) {
	t.Chdir(t.TempDir())
	data := writeEmptyArchive(t)
	pin := fmt.Sprintf("sha256:%x", sha256.Sum256(data))
	wrong := "sha256:" + strings.Repeat("0", 64)
	check := func(code int, want string, args ...string) {
		t.Helper()
		got, stdout, stderr := execute(t, args...)
		if got != code || !strings.Contains(stdout+stderr, want) {
			t.Fatalf("%v: exit %d, stdout %q, stderr %q", args, got, stdout, stderr)
		}
	}
	check(0, "Wrote", "init", "--chart", "./web", "--oci-archive", "site images.tar", "--archive-digest", pin, "-o", "pinned.yaml")
	d, err := spec.Load("pinned.yaml")
	if err != nil || d.Bundle.ArchiveDigest != pin {
		t.Fatalf("written digest: %+v, %v", d, err)
	}
	check(0, "is valid", "validate", "-f", "pinned.yaml")
	check(0, "is valid", "validate", "-f", "pinned.yaml", "--archive-digest", pin)
	check(3, "drill requires", "validate", "-f", "pinned.yaml", "--archive-digest", wrong)
	check(3, "drill requires", "run", "-f", "pinned.yaml", "--archive-digest", wrong)
	check(3, "nonempty", "validate", "-f", "pinned.yaml", "--archive-digest", "")
	check(3, "64 lowercase", "init", "--chart", "./web", "--oci-archive", "site images.tar", "--archive-digest", "sha256:abcd")
	check(3, "requires bundle.ociArchive", "init", "--chart", "./web", "--image", "busybox:1", "--archive-digest", pin)

	check(0, "Wrote", "init", "--chart", "./web", "--oci-archive", "site images.tar", "-o", "unpinned.yaml")
	check(0, "is valid", "validate", "-f", "unpinned.yaml", "--archive-digest", pin)
	// Extra tar padding changes the delivery identity, preserving every image.
	repacked := append(data, make([]byte, 512)...)
	if err := os.WriteFile("site images.tar", repacked, 0o600); err != nil {
		t.Fatal(err)
	}
	check(0, "is valid", "validate", "-f", "unpinned.yaml")
	mismatch := fmt.Sprintf("expected %s, got sha256:%x", pin, sha256.Sum256(repacked))
	check(3, mismatch, "validate", "-f", "pinned.yaml")
	check(3, mismatch, "validate", "-f", "unpinned.yaml", "--archive-digest", pin)
	check(3, mismatch, "run", "-f", "unpinned.yaml", "--archive-digest", pin, "--report-dir", "rejected")
	check(3, mismatch, "run", "--chart", "./web", "--oci-archive", "site images.tar", "--archive-digest", pin, "--report-dir", "rejected")
	if _, err := os.Stat("rejected"); !os.IsNotExist(err) {
		t.Fatalf("a digest mismatch should stop before report creation, stat returned %v", err)
	}
}

func TestZarfPackageFromCLIToReport(t *testing.T) {
	t.Chdir(t.TempDir())
	// A Zarf package with no images: zarf.yaml and an empty images/ layout.
	var data bytes.Buffer
	tw := tar.NewWriter(&data)
	for _, f := range []struct{ name, content string }{
		{"zarf.yaml", "kind: ZarfPackageConfig\nmetadata: {name: web}\n"},
		{"images/oci-layout", `{"imageLayoutVersion":"1.0.0"}`},
		{"images/index.json", `{"schemaVersion":2,"manifests":[]}`},
	} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o644, Size: int64(len(f.content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(f.content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("zarf-package-web-amd64.tar", data.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	pin := fmt.Sprintf("sha256:%x", sha256.Sum256(data.Bytes()))

	if err := os.Mkdir("drills", 0o700); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := execute(t, "init", "--chart", "./web", "--zarf-package", "zarf-package-web-amd64.tar", "--archive-digest", pin, "-o", "drills/gapdrill.yaml")
	if code != runner.ExitPassed {
		t.Fatalf("init exit %d: %s", code, stderr)
	}
	d, err := spec.Load("drills/gapdrill.yaml")
	if err != nil || d.Bundle.ZarfPackage != "../zarf-package-web-amd64.tar" || d.Bundle.ArchiveDigest != pin {
		t.Fatalf("init wrote %+v, %v", d.Bundle, err)
	}
	if code, _, stderr := execute(t, "validate", "-f", "drills/gapdrill.yaml"); code != runner.ExitPassed {
		t.Fatalf("validate exit %d: %s", code, stderr)
	}
	other := "sha256:" + strings.Repeat("0", 64)
	if code, _, stderr := execute(t, "validate", "-f", "drills/gapdrill.yaml", "--archive-digest", other); code != runner.ExitUsage || !strings.Contains(stderr, "drill requires") {
		t.Fatalf("a conflicting pin: exit %d: %s", code, stderr)
	}

	// A setup failure is enough to inspect the report without a Docker daemon.
	writeFile(t, "drills/check.yaml", `apiVersion: gapdrill/v1alpha1
kind: Drill
metadata: {name: delivery}
bundle: {zarfPackage: ../zarf-package-web-amd64.tar}
release: {name: delivery, chart: ./web}
operations:
  - name: verify
    exec: {command: ["true"]}
`)
	t.Setenv("PATH", t.TempDir())
	if code, _, stderr := execute(t, "run", "-f", "drills/check.yaml", "--archive-digest", pin, "--report-dir", "report"); code != runner.ExitError {
		t.Fatalf("expected setup failure, got exit %d: %s", code, stderr)
	}
	var r report.Report
	js, err := os.ReadFile(filepath.Join("report", "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(js, &r); err != nil {
		t.Fatal(err)
	}
	if r.Bundle.ArchiveDigest != pin || r.Bundle.ArchiveFormat != "Zarf package" {
		t.Fatalf("unexpected archive evidence: %s", js)
	}
	md, err := os.ReadFile(filepath.Join("report", "report.md"))
	if err != nil || !strings.Contains(string(md), "Zarf package `"+pin+"`") {
		t.Fatalf("Markdown archive evidence: %s, %v", md, err)
	}
}
