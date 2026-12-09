// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gapdrill/gapdrill/internal/check"
	"github.com/gapdrill/gapdrill/internal/runner"
	"github.com/gapdrill/gapdrill/internal/spec"
)

const checkManifests = `apiVersion: apps/v1
kind: Deployment
metadata: {name: web}
spec:
  template:
    spec:
      initContainers: [{name: migrate, image: ghcr.io/acme/migrate:1}]
      containers: [{name: web, image: ghcr.io/acme/web:1}]
---
apiVersion: batch/v1
kind: CronJob
metadata: {name: cleanup}
spec: {jobTemplate: {spec: {template: {spec: {containers: [{name: c, image: busybox:1.37.0}]}}}}}
`

// fakeHelm puts a helm on PATH that records its arguments and prints
// checkManifests for `helm template`, or fails when HELM_FAIL is set.
func fakeHelm(t *testing.T) (argsFile string) {
	t.Helper()
	bin := t.TempDir()
	argsFile = filepath.Join(t.TempDir(), "args")
	manifests := filepath.Join(t.TempDir(), "manifests.yaml")
	if err := os.WriteFile(manifests, []byte(checkManifests), 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\necho \"$@\" >>\"$HELM_ARGS\"\n" +
		"if [ \"$1\" = template ]; then\n  if [ -n \"$HELM_FAIL\" ]; then echo 'Error: values don'\\''t meet the specifications' >&2; exit 1; fi\n  cat \"$HELM_MANIFESTS\"\nfi\n"
	if err := os.WriteFile(filepath.Join(bin, "helm"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HELM_ARGS", argsFile)
	t.Setenv("HELM_MANIFESTS", manifests)
	return argsFile
}

func TestCheck(t *testing.T) {
	t.Chdir(t.TempDir())
	args := fakeHelm(t)
	writeFile(t, "web/Chart.yaml", "apiVersion: v2\nname: web\nversion: 1.0.0\nannotations:\n  helm.sh/images: |\n"+
		"    - {name: web, image: ghcr.io/acme/web:1}\n    - {name: retired, image: ghcr.io/acme/retired:1}\n")
	writeFile(t, "images.txt", "ghcr.io/acme/migrate:1\nghcr.io/acme/web:1\n")
	writeFile(t, "all.txt", "ghcr.io/acme/migrate:1\nghcr.io/acme/web:1\nbusybox:1.37.0\n")

	code, out, stderr := execute(t, "check", "--chart", "./web", "--images", "images.txt", "--set", "replicas=2")
	if code != runner.ExitFailed {
		t.Fatalf("a rendered image missing from the bundle: exit %d, %s%s", code, out, stderr)
	}
	for _, want := range []string{
		"1 chart rendered · 2 workloads · 3 images · 2 bundle images",
		"✗ 1 rendered image isn't in the bundle:\n  - docker.io/library/busybox:1.37.0 · CronJob cleanup",
		"The image annotation (helm.sh/images):",
		"misses docker.io/library/busybox:1.37.0 · CronJob cleanup",
		"misses ghcr.io/acme/migrate:1 · Deployment web",
		"lists ghcr.io/acme/retired:1, which no rendered workload names",
		"need a drill: gapdrill run",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	recorded, err := os.ReadFile(args)
	if err != nil {
		t.Fatal(err)
	}
	// It renders for the drill cluster's Kubernetes version and the release's
	// namespace, with the drill's values.
	if want := "template web " + filepath.Join(mustGetwd(t), "web") + " --namespace web --kube-version " + runner.KubeVersion(&spec.Drill{}) + " --set replicas=2"; !strings.Contains(string(recorded), want) {
		t.Errorf("helm ran with\n%s\nwant %q", recorded, want)
	}

	if code, out, _ := execute(t, "check", "--chart", "./web", "--images", "all.txt"); code != runner.ExitPassed || !strings.Contains(out, "✓ Every image the chart renders is in the bundle.") {
		t.Errorf("a complete bundle: exit %d\n%s", code, out)
	}
	if code, _, _ := execute(t, "check", "--chart", "./web", "--images", "all.txt", "--require-declared-images"); code != runner.ExitFailed {
		t.Errorf("an incomplete annotation with --require-declared-images: exit %d", code)
	}

	code, out, _ = execute(t, "check", "--chart", "./web", "--images", "images.txt", "--json")
	var res check.Result
	if err := json.Unmarshal([]byte(out), &res); err != nil || code != runner.ExitFailed || len(res.Missing) != 1 || res.Missing[0].Image != "docker.io/library/busybox:1.37.0" {
		t.Errorf("--json: exit %d, %+v, %v\n%s", code, res, err, out)
	}

	t.Setenv("HELM_FAIL", "1")
	if code, out, _ := execute(t, "check", "--chart", "./web", "--images", "images.txt"); code != runner.ExitError || !strings.Contains(out, "values don't meet the specifications") {
		t.Errorf("a chart that doesn't render: exit %d\n%s", code, out)
	}
}

func TestCheckRendersEveryChartTheDrillInstalls(t *testing.T) {
	t.Chdir(t.TempDir())
	args := fakeHelm(t)
	writeFile(t, "v1/Chart.yaml", "apiVersion: v2\nname: web\nversion: 1.0.0\n")
	writeFile(t, "v2/Chart.yaml", "apiVersion: v2\nname: web\nversion: 2.0.0\n")
	writeFile(t, "images.txt", "busybox:1.37.0\n")
	writeFile(t, "gapdrill.yaml", `apiVersion: gapdrill/v1alpha1
kind: Drill
metadata: {name: upgrade}
bundle: {imagesFile: images.txt}
cluster: {nodeImage: "kindest/node:v1.35.2"}
release: {chart: ./v1, name: web, namespace: site}
operations:
  - {name: install, helmInstall: {}}
  - {name: upgrade, helmUpgrade: {chart: ./v2, set: {migrate: "true"}}}
`)
	if code, out, stderr := execute(t, "check"); code != runner.ExitFailed || !strings.Contains(out, "2 charts rendered") {
		t.Fatalf("exit %d\n%s%s", code, out, stderr)
	}
	recorded, err := os.ReadFile(args)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(recorded)), "\n")
	if len(lines) != 2 || !strings.HasSuffix(lines[0], "/v1 --namespace site --kube-version v1.35.2") ||
		!strings.HasSuffix(lines[1], "/v2 --namespace site --kube-version v1.35.2 --set migrate=true") {
		t.Errorf("helm ran with\n%s", recorded)
	}
}

func TestCheckNeedsHelm(t *testing.T) {
	t.Chdir(t.TempDir())
	writeFile(t, "web/Chart.yaml", "apiVersion: v2\nname: web\nversion: 1.0.0\n")
	writeFile(t, "images.txt", "busybox:1\n")
	t.Setenv("PATH", t.TempDir())
	if code, _, stderr := execute(t, "check", "--chart", "./web", "--images", "images.txt"); code != runner.ExitUsage || !strings.Contains(stderr, "helm isn't on PATH") {
		t.Errorf("exit %d, %s", code, stderr)
	}
}

func mustGetwd(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return dir
}
