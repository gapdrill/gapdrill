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
	want := fmt.Sprintf("sha256:%x", sha256.Sum256(data.Bytes()))
	if r.Verdict != report.Errored || r.Bundle.ArchiveDigest != want {
		t.Fatalf("unexpected archive evidence: %s", js)
	}
	md, err := os.ReadFile(filepath.Join("report", "report.md"))
	if err != nil || !strings.Contains(string(md), want) {
		t.Fatalf("Markdown archive evidence: %s, %v", md, err)
	}
}
