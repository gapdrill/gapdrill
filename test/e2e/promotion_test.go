// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gapdrill/gapdrill/internal/report"
)

// TestPromotionGateOnShippedArchive runs the release-promotion story end to
// end: a digest-pinned archive, a native upgrade whose migration Job needs an
// image the archive left out, a rollback, and the verify-report gate that
// blocks promotion until the archive ships the image.
func TestPromotionGateOnShippedArchive(t *testing.T) {
	const (
		app     = "archive.invalid/ledger/app:1"
		migrate = "archive.invalid/ledger/migrate:2"
	)
	img := busybox(t)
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
	appPod := `apiVersion: v1
kind: Pod
metadata:
  name: ledger-app
spec:
  containers:
    - name: app
      image: ` + app + `
      command: [sleep, "3600"]
`
	testPod := `apiVersion: v1
kind: Pod
metadata:
  name: ledger-test
  annotations:
    helm.sh/hook: test
    helm.sh/hook-delete-policy: before-hook-creation
spec:
  restartPolicy: Never
  containers:
    - name: test
      image: ` + app + `
      command: [echo, ok]
`
	migrateJob := `apiVersion: batch/v1
kind: Job
metadata:
  name: ledger-migrate
  annotations:
    helm.sh/hook: pre-upgrade
    helm.sh/hook-delete-policy: before-hook-creation,hook-succeeded
spec:
  backoffLimit: 0
  template:
    spec:
      restartPolicy: Never
      containers:
        - name: migrate
          image: ` + migrate + `
          command: [echo, migrated]
`
	for _, v := range []string{"v1", "v2"} {
		write(v+"/Chart.yaml", "apiVersion: v2\nname: ledger\nversion: "+strings.TrimPrefix(v, "v")+".0.0\n")
		write(v+"/templates/app.yaml", appPod)
		write(v+"/templates/test.yaml", testPod)
	}
	write("v2/templates/migrate.yaml", migrateJob)
	write("gapdrill.yaml", `apiVersion: gapdrill/v1alpha1
kind: Drill
metadata:
  name: ledger-promotion
bundle:
  ociArchive: site.tar
release:
  chart: ./v1
  name: ledger
operations:
  - name: install
    helmInstall: {}
  - name: upgrade
    helmUpgrade: {chart: ./v2, timeout: 1m}
  - name: rollback
    helmRollback: {revision: 1}
  - name: restored-tests
    helmTest: {}
`)
	drillFile := filepath.Join(dir, "gapdrill.yaml")
	archive := filepath.Join(dir, "site.tar")

	// The delivery as first assembled: the migration image is missing.
	broken := writeArchive(t, archive, img, app)
	r, code, brokenDir := gapdrill(t, "-f", drillFile, "--archive-digest", broken)
	if code != 1 || r.Verdict != report.Failed || !r.Isolation.Verified || !r.Isolation.PodVerified {
		t.Fatalf("want a failed strict drill, got exit %d, report %+v", code, r)
	}
	if r.Bundle.ArchiveDigest != broken {
		t.Errorf("report records archive %s, want %s", r.Bundle.ArchiveDigest, broken)
	}
	up := operation(t, r, "upgrade")
	if up.Type != "helmUpgrade" || up.Status != report.StatusFailed ||
		!hasFinding(up, report.MissingImage, func(f report.Finding) bool { return f.Image == migrate }) {
		t.Errorf("want the missing migration image on the upgrade: %+v", up)
	}
	for _, name := range []string{"install", "rollback", "restored-tests"} {
		if op := operation(t, r, name); op.Status != report.StatusPassed {
			t.Errorf("%s should pass: %+v", name, op)
		}
	}
	brokenReport := filepath.Join(brokenDir, "report.json")
	if code, out := cli(t, "verify-report", brokenReport, "--archive-digest", broken, "--require-operation", "upgrade"); code != 1 || !strings.Contains(out, `"upgrade" failed`) {
		t.Errorf("the gate must block this delivery: exit %d\n%s", code, out)
	}

	// The fixed delivery ships the migration image, with a new digest.
	fixed := writeArchive(t, archive, img, app, migrate)
	if fixed == broken {
		t.Fatal("the fixed archive should have a different digest")
	}
	r, code, fixedDir := gapdrill(t, "-f", drillFile, "--archive-digest", fixed)
	if code != 0 || r.Verdict != report.Passed || r.Bundle.ArchiveDigest != fixed {
		t.Fatalf("want a passing drill of the fixed archive, got exit %d, report %+v", code, r)
	}
	fixedReport := filepath.Join(fixedDir, "report.json")
	gate := []string{"verify-report", fixedReport, "--require-operation", "install", "--require-operation", "upgrade", "--require-operation", "rollback"}
	if code, out := cli(t, append(gate, "--archive-digest", fixed)...); code != 0 || !strings.Contains(out, "gate passed") {
		t.Errorf("the gate must pass the fixed delivery: exit %d\n%s", code, out)
	}
	// A passing report doesn't approve a different delivery.
	if code, out := cli(t, append(gate, "--archive-digest", broken)...); code != 1 || !strings.Contains(out, fixed) {
		t.Errorf("the gate must reject a report of another archive: exit %d\n%s", code, out)
	}

	// The pull request gate sees the fix, and the regression the other way.
	if code, out := cli(t, "compare", "--check-operations", brokenReport, fixedReport); code != 0 || !strings.Contains(out, "No new offline problems") {
		t.Errorf("broken to fixed: exit %d\n%s", code, out)
	}
	if code, out := cli(t, "compare", "--check-operations", fixedReport, brokenReport); code != 1 || !strings.Contains(out, "upgrade (helmUpgrade)") {
		t.Errorf("fixed to broken must flag the upgrade: exit %d\n%s", code, out)
	}
}

// cli runs gapdrill with args and returns its exit code and combined output.
func cli(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	cmd := exec.Command(bin, args...)
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("run gapdrill %v: %v", args, err)
		}
		return ee.ExitCode(), out.String()
	}
	return 0, out.String()
}
