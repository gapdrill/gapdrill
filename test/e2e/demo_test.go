// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

// Package e2e runs the demo drills against real kind clusters. It needs
// Docker and Helm:
//
//	go test -tags e2e -count=1 -timeout 30m ./test/e2e/...
package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gapdrill/gapdrill/internal/report"
)

var bin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "gapdrill-e2e-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	bin = filepath.Join(dir, "gapdrill")
	build := exec.Command("go", "build", "-o", bin, "../../cmd/gapdrill")
	build.Stdout, build.Stderr = os.Stdout, os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "build gapdrill:", err)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

var demoDir = filepath.Join("..", "..", "examples", "demo")

// drill runs a demo drill file and returns its report and exit code.
func drill(t *testing.T, file string) (*report.Report, int, string) {
	t.Helper()
	return gapdrill(t, "-f", filepath.Join(demoDir, file))
}

// gapdrill runs `gapdrill run` with args and returns its report, exit code
// and report directory.
func gapdrill(t *testing.T, args ...string) (*report.Report, int, string) {
	t.Helper()
	dir := t.TempDir()
	cmd := exec.Command(bin, append([]string{"run", "--verbose", "--report-dir", dir}, args...)...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	code := 0
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("run gapdrill: %v", err)
		}
		code = ee.ExitCode()
	}
	b, err := os.ReadFile(filepath.Join(dir, "report.json"))
	if err != nil {
		t.Fatalf("no report.json (exit code %d): %v", code, err)
	}
	var r report.Report
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatalf("parse report.json: %v", err)
	}
	return &r, code, dir
}

func operation(t *testing.T, r *report.Report, name string) report.Operation {
	t.Helper()
	for _, op := range r.Operations {
		if op.Name == name {
			return op
		}
	}
	t.Fatalf("no operation %q in the report", name)
	return report.Operation{}
}

func hasFinding(op report.Operation, kind report.FindingKind, match func(report.Finding) bool) bool {
	for _, f := range op.Findings {
		if f.Kind == kind && match(f) {
			return true
		}
	}
	return false
}

func TestDemoDrillCatchesBothOfflineBugs(t *testing.T) {
	r, code, dir := drill(t, "gapdrill.yaml")
	if code != 1 {
		t.Fatalf("exit code %d, want 1 (operations failed); verdict %s %s", code, r.Verdict, r.Error)
	}
	if !r.Isolation.Verified {
		t.Error("isolation wasn't verified")
	}
	// The probe from a pod's network must connect before isolation and fail
	// after it: workload traffic takes that path, not the node's.
	if !r.Isolation.PodReachableBefore || !r.Isolation.PodVerified || len(r.Isolation.ProbePods) == 0 {
		t.Errorf("pod egress wasn't verified: %+v", r.Isolation)
	}

	install := operation(t, r, "install")
	if install.Status != report.StatusFailed || !hasFinding(install, report.NetworkLookup, func(f report.Finding) bool { return f.Host == "pypi.org" }) {
		t.Errorf("install should fail on the hook's lookup of pypi.org: %+v", install)
	}

	cleanup := operation(t, r, "scheduled-cleanup")
	if cleanup.Status != report.StatusFailed || !hasFinding(cleanup, report.MissingImage, func(f report.Finding) bool {
		return f.Image == "docker.io/library/busybox:1.37.0" && f.Pod != nil && f.Pod.Owner == "CronJob demo-cleanup"
	}) {
		t.Errorf("scheduled-cleanup should fail on the missing cleanup image: %+v", cleanup)
	}

	if tests := operation(t, r, "chart-tests"); tests.Status != report.StatusPassed {
		t.Errorf("chart-tests should pass: %+v", tests)
	}
	if len(r.Bundle.NotPulled) != 0 {
		t.Errorf("the release uses every bundle image, but these are listed as not pulled: %v", r.Bundle.NotPulled)
	}

	// The chart's helm.sh/images annotation (HIP-0015) misses the image only
	// the CronJob uses, and the report says which workload used it.
	cleanupImage := report.UsedImage{Image: "docker.io/library/busybox:1.37.0", Workloads: []string{"CronJob demo-cleanup"}}
	if c := r.ChartImages; c == nil || !c.Annotated || len(c.Used) != 3 || len(c.NotUsed) != 0 ||
		len(c.Undeclared) != 1 || !reflect.DeepEqual(c.Undeclared[0], cleanupImage) {
		t.Errorf("want busybox:1.37.0 undeclared, used by the CronJob: %+v", r.ChartImages)
	}
	// The chart renders a one-year certificate that only an upgrade renews,
	// so the release can run offline for about a year.
	if l := r.OfflineLifetime; l == nil || l.LimitedBy == nil || !strings.HasPrefix(l.LimitedBy.Source, "Secret demo/demo-web-tls") ||
		l.LimitedBy.Renewal != report.UpgradeOnly || l.Days < 363 || l.Days > 365 {
		t.Errorf("want a one-year offline lifetime from the web certificate: %+v", r.OfflineLifetime)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "chart-images.yaml")); err != nil || !strings.Contains(string(b), "image: docker.io/library/busybox:1.37.0") {
		t.Errorf("chart-images.yaml should hold the annotation for every image used (%v):\n%s", err, b)
	}

	bom, err := os.ReadFile(filepath.Join(dir, "egress.cdx.json"))
	if err != nil || !strings.Contains(string(bom), `"dns:pypi.org"`) || !strings.Contains(string(bom), "demo-post-install") {
		t.Errorf("the egress inventory should list pypi.org, looked up by the hook (%v):\n%s", err, bom)
	}
}

// With no drill file, gapdrill must find the CronJob itself. The extra
// bundle image is one nothing uses, which the report must list.
func TestZeroConfigDrillFindsTheCronJobItself(t *testing.T) {
	r, code, _ := gapdrill(t, "--chart", filepath.Join(demoDir, "chart"), "--images", filepath.Join(demoDir, "images.txt"),
		"--image", "docker.io/library/alpine:3.20.3", "--name", "demo")
	if code != 1 {
		t.Fatalf("exit code %d, want 1 (operations failed); verdict %s %s", code, r.Verdict, r.Error)
	}

	install := operation(t, r, "install")
	if install.Status != report.StatusFailed || !hasFinding(install, report.NetworkLookup, func(f report.Finding) bool { return f.Host == "pypi.org" }) {
		t.Errorf("install should fail on the hook's lookup of pypi.org: %+v", install)
	}

	cleanup := operation(t, r, "cronjobs/demo-cleanup")
	if cleanup.Status != report.StatusFailed || cleanup.Type != "runCronJob" || !hasFinding(cleanup, report.MissingImage, func(f report.Finding) bool {
		return f.Image == "docker.io/library/busybox:1.37.0"
	}) {
		t.Errorf("the discovered CronJob should fail on its missing image: %+v", cleanup)
	}
	if cleanup.DurationSeconds > 60 {
		t.Errorf("a Job that can't pull its image should fail fast, not after %.0fs", cleanup.DurationSeconds)
	}

	if tests := operation(t, r, "chart-tests"); tests.Status != report.StatusPassed {
		t.Errorf("chart-tests should pass: %+v", tests)
	}
	if got := r.Bundle.NotPulled; len(got) != 1 || got[0] != "docker.io/library/alpine:3.20.3" {
		t.Errorf("only the unused alpine image should be listed as not pulled, got %v", got)
	}
}

// An install whose Deployment needs an image missing from the bundle must stop
// soon after the pull fails, not after Helm's five-minute timeout.
func TestInstallStopsOnAnImageItCantPull(t *testing.T) {
	r, code, _ := gapdrill(t, "--chart", filepath.Join(demoDir, "chart"), "--images", filepath.Join(demoDir, "images.txt"),
		"--name", "demo", "--set", "image=docker.io/library/busybox:9.9.9")
	if code != 1 {
		t.Fatalf("exit code %d, want 1 (operations failed); verdict %s %s", code, r.Verdict, r.Error)
	}
	install := operation(t, r, "install")
	if install.Status != report.StatusFailed || !hasFinding(install, report.MissingImage, func(f report.Finding) bool {
		return f.Image == "docker.io/library/busybox:9.9.9"
	}) {
		t.Errorf("install should fail on the web server's missing image: %+v", install)
	}
	if install.DurationSeconds > 90 {
		t.Errorf("install should stop soon after the pull fails, not after %.0fs", install.DurationSeconds)
	}
	// The chart's test pod uses the same missing image.
	if tests := operation(t, r, "chart-tests"); tests.Status != report.StatusFailed || tests.DurationSeconds > 90 {
		t.Errorf("the tests should stop soon after their pod's pull fails: %s after %.0fs", tests.Status, tests.DurationSeconds)
	}
}

// A learn run lets the nodes fetch what the bundle lacks, so the CronJob
// works, and it lists every image the release pulled.
func TestLearnRunListsEveryImageTheReleasePulled(t *testing.T) {
	r, code, dir := gapdrill(t, "--chart", filepath.Join(demoDir, "chart"), "--images", filepath.Join(demoDir, "images.txt"),
		"--name", "demo", "--learn")
	if code != 1 {
		t.Fatalf("exit code %d, want 1: learn mode doesn't open PyPI, so the install still fails; verdict %s %s", code, r.Verdict, r.Error)
	}
	if !r.Isolation.Learn {
		t.Error("the report must say this was a learn run")
	}
	// The nodes are online in a learn run, but the pods must not be, and the
	// pod probe proves it.
	if r.Isolation.Verified || !r.Isolation.PodReachableBefore || !r.Isolation.PodVerified {
		t.Errorf("a learn run verifies the pods, not the nodes: %+v", r.Isolation)
	}
	if cleanup := operation(t, r, "cronjobs/demo-cleanup"); cleanup.Status != report.StatusPassed {
		t.Errorf("in a learn run the CronJob's image comes from its registry, so the job should pass: %+v", cleanup)
	}

	inBundle := map[string]bool{}
	for _, img := range r.Learned {
		inBundle[img.Image] = img.InBundle
	}
	for image, want := range map[string]bool{
		"docker.io/library/busybox:1.36.1":     true,
		"docker.io/library/python:3.12-alpine": true,
		"docker.io/library/busybox:1.37.0":     false,
	} {
		if got, ok := inBundle[image]; !ok || got != want {
			t.Errorf("learned images %+v: want %s with inBundle=%v", r.Learned, image, want)
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "images.learned.txt"))
	if err != nil || !strings.Contains(string(b), "docker.io/library/busybox:1.37.0 # new\n") {
		t.Errorf("images.learned.txt should mark busybox:1.37.0 as new (%v):\n%s", err, b)
	}
}

func TestFixedDemoDrillPasses(t *testing.T) {
	r, code, dir := drill(t, "gapdrill-fixed.yaml")
	if code != 0 || r.Verdict != report.Passed {
		t.Fatalf("exit code %d, verdict %s; want 0 and passed: %+v", code, r.Verdict, r.Operations)
	}
	// Shipping the image fixes the drill, not the chart's image list: a release
	// gate that requires the list to be complete still fails.
	gate := []string{"verify-report", filepath.Join(dir, "report.json"), "--require-operation", "scheduled-cleanup"}
	if code, out := cli(t, gate...); code != 0 {
		t.Errorf("the offline gate should pass: exit %d\n%s", code, out)
	}
	// The chart's one-year certificate fails a gate that wants two years.
	if code, out := cli(t, append(gate, "--min-offline-lifetime", "730d")...); code != 1 || !strings.Contains(out, "Secret demo/demo-web-tls") {
		t.Errorf("the offline lifetime gate should fail on the web certificate: exit %d\n%s", code, out)
	}
	if code, out := cli(t, append(gate, "--require-declared-images")...); code != 1 || !strings.Contains(out, "doesn't list docker.io/library/busybox:1.37.0, used by CronJob demo-cleanup") {
		t.Errorf("the declared-images gate should fail on the CronJob's image: exit %d\n%s", code, out)
	}
}

func TestOfflineUpgradeAndRollback(t *testing.T) {
	const image = "docker.io/library/busybox:1.37.0"
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(filepath.Join("..", "..", "examples", "upgrade"))); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "gapdrill.yaml")

	run := func(t *testing.T, wantCode int) report.Operation {
		t.Helper()
		r, code, _ := gapdrill(t, "-f", file)
		if code != wantCode || !r.Isolation.Verified || r.Isolation.Learn {
			t.Fatalf("exit %d, want %d with verified strict isolation: %+v", code, wantCode, r)
		}
		for _, name := range []string{"install-v1", "rollback-to-v1", "read-restored-state"} {
			if op := operation(t, r, name); op.Status != report.StatusPassed {
				t.Fatalf("%s should pass: %+v", name, op)
			}
		}
		return operation(t, r, "upgrade-v2")
	}

	broken := run(t, 1)
	if broken.Status != report.StatusFailed || !hasFinding(broken, report.MissingImage, func(f report.Finding) bool { return f.Image == image }) {
		t.Fatalf("the upgrade should report the missing migration image: %+v", broken)
	}

	imagesFile := filepath.Join(dir, "images.txt")
	images, err := os.ReadFile(imagesFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(imagesFile, append(images, image+"\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	if fixed := run(t, 0); fixed.Status != report.StatusPassed {
		t.Fatalf("the upgrade should pass with the migration image shipped: %+v", fixed)
	}
}

// The static check needs only Helm: it finds the demo's missing CronJob image
// in seconds, before any cluster exists.
func TestCheckFindsTheDemosMissingImageWithoutACluster(t *testing.T) {
	code, out := cli(t, "check", "-f", filepath.Join(demoDir, "gapdrill.yaml"))
	if code != 1 || !strings.Contains(out, "docker.io/library/busybox:1.37.0 · CronJob demo-cleanup") {
		t.Fatalf("exit %d, want 1 and the CronJob's image:\n%s", code, out)
	}
	if code, out := cli(t, "check", "-f", filepath.Join(demoDir, "gapdrill-fixed.yaml")); code != 0 {
		t.Fatalf("the fixed drill's bundle has every rendered image: exit %d\n%s", code, out)
	}
}
