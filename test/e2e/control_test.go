// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gapdrill/gapdrill/internal/report"
)

// With --control, a drill that fails runs again on a cluster that can reach
// the internet. The demo's two offline bugs pass there, and an operation that
// fails anywhere fails there too.
func TestControlRunTellsOfflineFailuresFromOthers(t *testing.T) {
	demo, err := filepath.Abs(demoDir)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "gapdrill.yaml")
	if err := os.WriteFile(file, fmt.Appendf(nil, `apiVersion: gapdrill/v1alpha1
kind: Drill
metadata: {name: demo-control}
bundle: {imagesFile: %s}
release: {chart: %s, name: demo}
operations:
  - {name: install, helmInstall: {timeout: 3m}}
  - {name: scheduled-cleanup, runCronJob: {name: demo-cleanup, timeout: 1m}}
  - {name: broken-script, exec: {command: ["sh", "-c", "echo this fails on any network >&2; exit 3"]}}
`, filepath.Join(demo, "images.txt"), filepath.Join(demo, "chart")), 0o644); err != nil {
		t.Fatal(err)
	}

	r, code, dir := gapdrill(t, "-f", file, "--control")
	if code != 1 {
		t.Fatalf("exit code %d, want the offline drill's 1; verdict %s %s", code, r.Verdict, r.Error)
	}
	if !r.Isolation.Verified || r.Isolation.Online {
		t.Errorf("the drill itself must be the strict one: %+v", r.Isolation)
	}
	c := r.Control
	if c == nil {
		t.Fatal("the report has no control section")
	}
	causes := map[string]report.Cause{}
	for _, op := range c.Operations {
		causes[op.Name] = op.Cause
	}
	for name, want := range map[string]report.Cause{
		"install":           report.CauseOffline,    // the hook's lookup of pypi.org resolves online
		"scheduled-cleanup": report.CauseOffline,    // busybox:1.37.0 comes from Docker Hub online
		"broken-script":     report.CauseNotOffline, // exits 3 on any network
	} {
		if causes[name] != want {
			t.Errorf("%s: cause %q, want %q (control %+v)", name, causes[name], want, c)
		}
	}

	b, err := os.ReadFile(filepath.Join(dir, "control", "report.json"))
	if err != nil {
		t.Fatalf("no control report: %v", err)
	}
	var online report.Report
	if err := json.Unmarshal(b, &online); err != nil {
		t.Fatal(err)
	}
	if !online.Isolation.Online || online.Control != nil {
		t.Errorf("the control report must be an online run without a control of its own: %+v", online.Isolation)
	}
	if _, err := online.VerifyOffline(nil, ""); err == nil {
		t.Error("an online control report must not pass as offline evidence")
	}
	if md, err := os.ReadFile(filepath.Join(dir, "report.md")); err != nil || !strings.Contains(string(md), "## Online control run") {
		t.Errorf("report.md lacks the control section (%v)", err)
	}
}
