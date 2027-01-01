// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gapdrill/gapdrill/internal/report"
)

// allowChart's post-install hook fetches a page from the one host the site
// allows, and its CronJob from a host the site doesn't.
var allowChart = map[string]string{
	"Chart.yaml": "apiVersion: v2\nname: allow\nversion: 1.0.0\n",
	"templates/fetch.yaml": `apiVersion: batch/v1
kind: Job
metadata:
  name: fetch
  annotations:
    helm.sh/hook: post-install
spec:
  backoffLimit: 0
  template:
    spec:
      restartPolicy: Never
      containers:
        - name: fetch
          image: busybox:1.37.0
          command: [wget, "-q", "-T", "20", "-O", /dev/null, "http://example.com/"]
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
              image: busybox:1.37.0
              command: [wget, "-q", "-T", "10", "-O", /dev/null, "http://example.org/"]
`,
}

// An allow-list drill lets exactly the allowed host through: the hook that
// fetches from it passes, the CronJob that looks up another host fails,
// and the probe proves everything else is still cut off.
func TestAllowListDrill(t *testing.T) {
	dir := t.TempDir()
	for name, content := range allowChart {
		path := filepath.Join(dir, "allow", name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r, code, reportDir := gapdrill(t, "--chart", filepath.Join(dir, "allow"), "--name", "allow",
		"--image", "docker.io/library/busybox:1.37.0", "--allow-host", "example.com:80")
	if code != 1 {
		t.Fatalf("exit code %d, want 1 (operations failed); verdict %s %s", code, r.Verdict, r.Error)
	}
	if !r.Isolation.Verified || !r.Isolation.PodVerified {
		t.Errorf("the probe must still be cut off from the nodes and the pods: %+v", r.Isolation)
	}
	if len(r.Isolation.AllowedHosts) != 1 {
		t.Fatalf("allow-list %+v, want one entry", r.Isolation.AllowedHosts)
	}
	allowed := r.Isolation.AllowedHosts[0]
	if allowed.Host != "example.com" || allowed.Port != 80 || len(allowed.Addresses) == 0 ||
		!slices.ContainsFunc(allowed.LookedUpBy, func(l report.AllowedLookup) bool { return strings.HasPrefix(l.Workload, "Job fetch") && l.Count > 0 }) {
		t.Errorf("allowed host %+v, want example.com:80 looked up by Job fetch", allowed)
	}
	if install := operation(t, r, "install"); install.Status != report.StatusPassed {
		t.Errorf("the hook fetches from the allowed host, so the install should pass: %+v", install)
	}
	job := operation(t, r, "cronjobs/report")
	if job.Status != report.StatusFailed || !hasFinding(job, report.NetworkLookup, func(f report.Finding) bool { return f.Host == "example.org" }) {
		t.Errorf("the CronJob should fail on its lookup of a host the site doesn't allow: %+v", job)
	}
	for _, op := range r.Operations {
		if hasFinding(op, report.NetworkLookup, func(f report.Finding) bool { return f.Host == "example.com" }) {
			t.Errorf("%s has a finding for the allowed host", op.Name)
		}
	}
	md, err := os.ReadFile(filepath.Join(reportDir, "report.md"))
	if err != nil || !strings.Contains(string(md), "## Allowed hosts") || !strings.Contains(string(md), "| `example.com:80` |") {
		t.Errorf("report.md: %v\n%s", err, md)
	}
	bom, err := os.ReadFile(filepath.Join(reportDir, "egress.cdx.json"))
	if err != nil || !strings.Contains(string(bom), `"gapdrill:allowed"`) {
		t.Errorf("egress.cdx.json doesn't mark the allowed host: %v\n%s", err, bom)
	}
}
