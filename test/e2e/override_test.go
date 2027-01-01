// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gapdrill/gapdrill/internal/report"
)

// overrideChart joins the registry to the repository, as Bitnami's charts
// do, for its Deployment, but its CronJob names its image outright, so no
// value moves it.
var overrideChart = map[string]string{
	"Chart.yaml":  "apiVersion: v2\nname: site\nversion: 1.0.0\n",
	"values.yaml": "global:\n  imageRegistry: \"\"\nimage:\n  registry: docker.io\n  repository: library/busybox\n  tag: 1.37.0\n",
	"templates/web.yaml": `apiVersion: apps/v1
kind: Deployment
metadata: {name: web}
spec:
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
      containers:
        - name: web
          image: "{{ .Values.global.imageRegistry | default .Values.image.registry }}/{{ .Values.image.repository }}:{{ .Values.image.tag }}"
          command: [sleep, "3600"]
`,
	"templates/report.yaml": `apiVersion: batch/v1
kind: CronJob
metadata: {name: report}
spec:
  schedule: "0 3 * * *"
  jobTemplate:
    spec:
      backoffLimit: 0
      template:
        spec:
          restartPolicy: Never
          containers:
            - name: report
              image: busybox:1.36.1
              command: ["true"]
`,
}

// A registry override drill serves the bundle only under the site
// registry's name: the Deployment, moved by the chart's registry values,
// runs, and the CronJob, whose image no value moves, fails though its image
// is in the bundle.
func TestRegistryOverrideDrill(t *testing.T) {
	dir := t.TempDir()
	for name, content := range overrideChart {
		path := filepath.Join(dir, "site", name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r, code, reportDir := gapdrill(t, "--chart", filepath.Join(dir, "site"), "--name", "site",
		"--image", "docker.io/library/busybox:1.37.0", "--image", "docker.io/library/busybox:1.36.1", "--registry-override", "auto")
	if code != 1 {
		t.Fatalf("exit code %d, want 1 (operations failed); verdict %s %s", code, r.Verdict, r.Error)
	}

	const site = "registry.gapdrill.invalid"
	o := r.Isolation.RegistryOverride
	if o == nil || o.Registry != site || !reflect.DeepEqual(o.Set, []string{"global.imageRegistry=" + site, "image.registry=" + site}) ||
		!reflect.DeepEqual(o.Joined, []string{"image.repository"}) {
		t.Errorf("registry override: %+v", o)
	}
	if install := operation(t, r, "install"); install.Status != report.StatusPassed {
		t.Errorf("the Deployment's image moves to the site registry, so the install should pass: %+v", install)
	}
	job := operation(t, r, "cronjobs/report")
	if job.Status != report.StatusFailed || !hasFinding(job, report.NotOverridden, func(f report.Finding) bool {
		return f.Image == "docker.io/library/busybox:1.36.1" && f.Pod != nil && f.Pod.Owner == "CronJob report" && !strings.Contains(f.Message, "isn't in the bundle")
	}) {
		t.Errorf("the CronJob should fail on its image, which no value moves: %+v", job)
	}
	// The Deployment pulled its image by the site registry's name, which the
	// report counts as the bundle image.
	if slices.Contains(r.Bundle.NotPulled, "docker.io/library/busybox:1.37.0") {
		t.Errorf("the Deployment's image counts as not pulled: %v", r.Bundle.NotPulled)
	}
	// The chart image comparison uses the bundle's names too.
	if c := r.ChartImages; c == nil || !slices.ContainsFunc(c.Used, func(u report.UsedImage) bool { return u.Image == "docker.io/library/busybox:1.37.0" }) ||
		slices.ContainsFunc(c.Used, func(u report.UsedImage) bool { return strings.HasPrefix(u.Image, site+"/") }) {
		t.Errorf("chart images: %+v", r.ChartImages)
	}
	for _, op := range r.Operations {
		for _, f := range op.Findings {
			if strings.Contains(f.Image, "1.37.0") {
				t.Errorf("a finding for the moved image: %s %s", f.Kind, f.Message)
			}
		}
	}
	md, err := os.ReadFile(filepath.Join(reportDir, "report.md"))
	if err != nil || !strings.Contains(string(md), "- Registry override: no registry mirrors.") {
		t.Errorf("report.md: %v\n%s", err, md)
	}
}
