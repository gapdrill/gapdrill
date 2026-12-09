// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"strings"
	"testing"
	"time"
)

var finished = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

func cert(source string, days int, renewal Renewal, detail string) Certificate {
	return Certificate{Source: source, NotAfter: finished.Add(time.Duration(days) * 24 * time.Hour), Renewal: renewal, Detail: detail}
}

func TestOfflineLifetimeMarkdown(t *testing.T) {
	web := cert("Secret demo/demo-web-tls (tls.crt)", 365, UpgradeOnly, "")
	for _, tc := range []struct {
		name string
		l    OfflineLifetime
		want []string
	}{
		{"limited", OfflineLifetime{LimitedBy: &web, Days: 365, Certificates: []Certificate{
			cert("Secret demo/api-tls (tls.crt)", 90, RenewsOffline, "cert-manager, self-signed Issuer self"), web,
		}}, []string{
			"**This release can run offline for 365 days.** Secret demo/demo-web-tls (tls.crt) expires on 2027-12-09, and it's rendered by Helm, so only an upgrade replaces it.",
			"| Secret demo/api-tls (tls.crt) | 2027-03-09 | renews offline (cert-manager, self-signed Issuer self) |",
		}},
		{"none", OfflineLifetime{Certificates: []Certificate{}}, []string{"The release created no certificates."}},
		{"only renewable or unknown", OfflineLifetime{Certificates: []Certificate{
			cert("Secret demo/a (tls.crt)", 30, RenewalUnknown, "created at runtime"),
			cert("Secret demo/b (tls.crt)", 40, RenewalUnknown, "created at runtime"),
		}}, []string{
			"No certificate the release created limits how long it can run offline.",
			"2 certificates were created at runtime by a workload. Check that the workload renews them without the internet.",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			md := (&Report{Drill: "demo", Verdict: Passed, OfflineLifetime: &tc.l}).Markdown()
			for _, want := range append(tc.want, "## Offline lifetime") {
				if !strings.Contains(md, want) {
					t.Errorf("Markdown lacks %q:\n%s", want, md)
				}
			}
		})
	}
}

func TestCheckOfflineLifetime(t *testing.T) {
	acme := cert("Secret demo/public-tls (tls.crt)", 89, NeedsInternet, "cert-manager, ACME ClusterIssuer letsencrypt at acme-v02.api.letsencrypt.org")
	r := &Report{FinishedAt: finished, OfflineLifetime: &OfflineLifetime{LimitedBy: &acme, Days: 89, Certificates: []Certificate{acme}}}
	if f := r.CheckOfflineLifetime(30 * 24 * time.Hour); len(f) != 0 {
		t.Errorf("89 days meets 30: %v", f)
	}
	f := r.CheckOfflineLifetime(730 * 24 * time.Hour)
	if len(f) != 1 || !strings.Contains(f[0], "can run offline for 89 days") || !strings.Contains(f[0], "less than the 730 required") {
		t.Errorf("89 days misses 730: %v", f)
	}
	if f := (&Report{FinishedAt: finished, OfflineLifetime: &OfflineLifetime{}}).CheckOfflineLifetime(730 * 24 * time.Hour); len(f) != 0 {
		t.Errorf("nothing limits the release: %v", f)
	}
	if f := (&Report{}).CheckOfflineLifetime(time.Hour); len(f) != 1 || !strings.Contains(f[0], "no offline lifetime check") {
		t.Errorf("an older report: %v", f)
	}
	r.OfflineLifetime.Problems = []string{"list Secrets: forbidden"}
	if f := r.CheckOfflineLifetime(time.Hour); len(f) != 1 || !strings.Contains(f[0], "incomplete: list Secrets: forbidden") {
		t.Errorf("an incomplete check: %v", f)
	}
}
