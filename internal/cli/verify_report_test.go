// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gapdrill/gapdrill/internal/report"
)

var (
	reportTime = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	webCert    = report.Certificate{Source: "Secret delivery/web-tls (tls.crt)", NotAfter: reportTime.Add(364 * 24 * time.Hour), Renewal: report.UpgradeOnly}
)

func TestVerifyReport(t *testing.T) {
	pin := "sha256:" + strings.Repeat("a", 64)
	other := "sha256:" + strings.Repeat("b", 64)
	cases := []struct {
		name   string
		change func(*report.Report)
		args   []string
		code   int
		want   string
	}{
		{name: "strict image-list report", want: "Offline release gate passed"},
		{name: "tolerated lookup", change: func(r *report.Report) {
			r.Operations[0].Findings = []report.Finding{{Kind: report.NetworkLookup, Host: "telemetry.example"}}
		}, want: "gate passed"},
		{name: "unrequired skip", args: []string{"--require-operation", "install"}, want: "Operations exercised: 2"},
		{name: "two required operations", args: []string{"--require-operation", "cronjobs/site/backup", "--require-operation", "install"}, want: "gate passed"},
		{name: "no partial name matching", args: []string{"--require-operation", "cronjobs"}, code: 1, want: `"cronjobs" is missing`},
		{name: "required skip", args: []string{"--require-operation", "chart-tests"}, code: 1, want: `"chart-tests" was skipped`},
		{name: "all skipped", change: func(r *report.Report) { r.Operations = r.Operations[2:] }, code: 1, want: "Every operation was skipped"},
		{name: "named skip and pass", change: func(r *report.Report) {
			r.Operations[0].Name = "chart-tests"
		}, args: []string{"--require-operation", "chart-tests"}, code: 1, want: "was skipped"},
		{name: "failure outside required set", change: func(r *report.Report) {
			r.Verdict = report.Failed
			r.Operations[1].Status = report.StatusFailed
		}, args: []string{"--require-operation", "install"}, code: 1, want: `"cronjobs/site/backup" failed`},
		{name: "recorded archive matches", change: func(r *report.Report) { r.Bundle.ArchiveDigest = pin }, args: []string{"--archive-digest", pin}, want: "gate passed"},
		{name: "recorded archive differs", change: func(r *report.Report) { r.Bundle.ArchiveDigest = other }, args: []string{"--archive-digest", pin}, code: 1, want: other},
		{name: "an older report has no digest", args: []string{"--archive-digest", pin}, code: 1, want: "no archive digest"},
		{name: "learn run", change: func(r *report.Report) { r.Isolation.Learn = true }, code: 2, want: "learn run"},
		{name: "no positive control", change: func(r *report.Report) { r.Isolation.ReachableBefore = false }, code: 2, want: "before isolation"},
		{name: "unverified after isolation", change: func(r *report.Report) { r.Isolation.Verified = false }, code: 2, want: "after isolation"},
		{name: "no probe", change: func(r *report.Report) { r.Isolation.ProbeURL = "" }, code: 2, want: "no isolation probe URL"},
		{name: "no pod positive control", change: func(r *report.Report) { r.Isolation.PodReachableBefore = false }, code: 2, want: "from a pod before isolation"},
		{name: "pod egress unverified", change: func(r *report.Report) { r.Isolation.PodVerified = false }, code: 2, want: "pod network after isolation"},
		{name: "an older report has no pod probe", change: func(r *report.Report) {
			r.Isolation.PodVerified, r.Isolation.PodReachableBefore, r.Isolation.ProbePods = false, false, nil
		}, code: 2, want: "from a pod before isolation"},
		{name: "setup failed", change: func(r *report.Report) {
			r.Verdict, r.Error, r.Operations = report.Errored, "Docker unavailable", nil
		}, code: 2, want: "Docker unavailable"},
		{name: "invalid flag digest", args: []string{"--archive-digest", "sha256:bad"}, code: 3, want: "64 lowercase"},
		{name: "empty digest variable", args: []string{"--archive-digest", ""}, code: 3, want: "nonempty"},
		{name: "empty operation variable", args: []string{"--require-operation", ""}, code: 3, want: "nonempty"},
		{name: "invalid report digest", change: func(r *report.Report) { r.Bundle.ArchiveDigest = "bad" }, code: 3, want: "bundle.archiveDigest"},
		{name: "invalid verdict", change: func(r *report.Report) { r.Verdict = report.Failed }, code: 3, want: "disagrees"},
		{name: "missing operation identity", change: func(r *report.Report) { r.Operations[0].Name = "" }, code: 3, want: "operations[0]"},
		{name: "unnamed drill", change: func(r *report.Report) { r.Drill = "" }, code: 3, want: "drill name"},
		{name: "declared images not required", change: func(r *report.Report) { r.ChartImages = nil }, want: "gate passed"},
		{name: "offline lifetime not required", change: func(r *report.Report) { r.OfflineLifetime = nil }, want: "gate passed"},
		{name: "long enough offline", args: []string{"--min-offline-lifetime", "30d"}, want: "gate passed"},
		{name: "not long enough offline", args: []string{"--min-offline-lifetime", "730d"}, code: 1, want: "can run offline for 364 days"},
		{name: "an older report has no lifetime check", change: func(r *report.Report) { r.OfflineLifetime = nil },
			args: []string{"--min-offline-lifetime", "8760h"}, code: 1, want: "no offline lifetime check"},
		{name: "an unreadable lifetime", args: []string{"--min-offline-lifetime", "two years"}, code: 3, want: "730d"},
		{name: "every image declared", args: []string{"--require-declared-images"}, want: "gate passed"},
		{name: "an allow-list drill without --allow-host", change: withAllowList, code: 1, want: "The drill let pypi.org:443 through, and --allow-host doesn't list it."},
		{name: "an allow-list drill the gate allows", change: withAllowList, args: []string{"--allow-host", " PyPI.org:443,10.20.0.0/16 ", "--allow-host", "10.20.0.0/16"}, want: "gate passed"},
		{name: "an allow-list drill the gate allows less of", change: withAllowList, args: []string{"--allow-host", "pypi.org:443"}, code: 1, want: "The drill let 10.20.0.0/16 through"},
		{name: "a port the gate doesn't allow", change: withAllowList, args: []string{"--allow-host", "pypi.org,10.20.0.0/16"}, code: 1, want: "The drill let pypi.org:443 through"},
		{name: "an allow-list gate for an offline drill", args: []string{"--allow-host", "pypi.org"}, want: "gate passed"},
		{name: "an older report has no image check", change: func(r *report.Report) { r.ChartImages = nil },
			args: []string{"--require-declared-images"}, code: 1, want: "no chart image check"},
		{name: "an image the annotation misses", change: func(r *report.Report) {
			r.ChartImages.Undeclared = []report.UsedImage{{Image: "docker.io/library/busybox:1.37.0", Workloads: []string{"CronJob cleanup"}}}
		}, args: []string{"--require-declared-images"}, code: 1, want: "doesn't list docker.io/library/busybox:1.37.0, used by CronJob cleanup"},
		{name: "no annotation", change: func(r *report.Report) { r.ChartImages.Annotated = false },
			args: []string{"--require-declared-images"}, code: 1, want: "doesn't declare its images"},
		{name: "an unreadable annotation", change: func(r *report.Report) { r.ChartImages.Problems = []string{"chart web: bad list"} },
			args: []string{"--require-declared-images"}, code: 1, want: "incomplete: chart web: bad list"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &report.Report{
				Drill: "delivery", Verdict: report.Passed,
				Isolation: report.Isolation{
					Verified: true, ReachableBefore: true, ProbeURL: "https://probe.example",
					PodVerified: true, PodReachableBefore: true, ProbePods: []string{"kube-system/coredns-1"},
				},
				FinishedAt:      reportTime,
				OfflineLifetime: &report.OfflineLifetime{LimitedBy: &webCert, Days: 364, Certificates: []report.Certificate{webCert}},
				ChartImages: &report.ChartImages{
					Annotated: true, Declared: []string{"ghcr.io/acme/web:1"},
					Used: []report.UsedImage{{Image: "ghcr.io/acme/web:1", Workloads: []string{"Deployment web"}}},
				},
				Operations: []report.Operation{
					{Name: "install", Type: "helmInstall", Status: report.StatusPassed},
					{Name: "cronjobs/site/backup", Type: "runCronJob", Status: report.StatusPassed},
					{Name: "chart-tests", Type: "helmTest", Status: report.StatusSkipped},
				},
			}
			if tc.change != nil {
				tc.change(r)
			}
			path := filepath.Join(t.TempDir(), "report.json")
			writeReport(t, path, r)
			args := append([]string{"verify-report", path}, tc.args...)
			code, stdout, stderr := execute(t, args...)
			if code != tc.code || !strings.Contains(stdout+stderr, tc.want) {
				t.Fatalf("exit %d, stdout %q, stderr %q; want %d and %q", code, stdout, stderr, tc.code, tc.want)
			}
		})
	}
}

func withAllowList(r *report.Report) {
	r.Isolation.AllowedHosts = []report.AllowedHost{
		{Host: "pypi.org", Port: 443, Addresses: []string{"151.101.0.223"}},
		{Host: "10.20.0.0/16", Addresses: []string{"10.20.0.0/16"}},
	}
}
