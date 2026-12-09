// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"fmt"
	"strings"
	"time"
)

// Renewal is how a certificate gets renewed at a disconnected site.
type Renewal string

// Renewals.
const (
	// RenewsOffline: something in the cluster renews it without the internet,
	// such as cert-manager with a self-signed or CA issuer.
	RenewsOffline Renewal = "offline"
	// NeedsInternet: its renewal needs a service outside the site, such as
	// an ACME server.
	NeedsInternet Renewal = "needs-internet"
	// UpgradeOnly: Helm rendered it, so only an upgrade of the release
	// replaces it.
	UpgradeOnly Renewal = "upgrade-only"
	// RenewalUnknown: a workload created it at runtime; gapdrill can't tell
	// whether that workload renews it.
	RenewalUnknown Renewal = "unknown"
)

// Certificate is a certificate the release created.
type Certificate struct {
	// Source names where it is, such as "Secret demo/web-tls (tls.crt)".
	Source   string    `json:"source"`
	Subject  string    `json:"subject"`
	NotAfter time.Time `json:"notAfter"`
	Renewal  Renewal   `json:"renewal"`
	// Detail says why, such as the issuer that renews it.
	Detail string `json:"detail,omitempty"`
}

// OfflineLifetime is how long the release can run offline before a
// certificate expires that nothing at the site can renew.
type OfflineLifetime struct {
	// LimitedBy is the first certificate to expire among those that need the
	// internet or an upgrade to renew; nil when none does.
	LimitedBy *Certificate `json:"limitedBy,omitempty"`
	// Days is the whole days from the end of the drill until LimitedBy
	// expires.
	Days int `json:"days,omitempty"`
	// Certificates lists every certificate found, the first to expire first.
	Certificates []Certificate `json:"certificates"`
	// Problems are certificates or issuers that couldn't be read.
	Problems []string `json:"problems,omitempty"`
}

// LimitsLifetime reports whether nothing at the site can renew the
// certificate.
func (c Certificate) LimitsLifetime() bool {
	return c.Renewal == NeedsInternet || c.Renewal == UpgradeOnly
}

func (l *OfflineLifetime) markdown(b *strings.Builder) {
	p := func(format string, args ...any) { fmt.Fprintf(b, format, args...) }
	p("## Offline lifetime\n\n")
	switch {
	case l.LimitedBy != nil:
		p("**This release can run offline for %d day%s.** %s expires on %s, and %s.\n\n",
			l.Days, plural(l.Days), l.LimitedBy.Source, l.LimitedBy.NotAfter.UTC().Format("2006-01-02"), why(*l.LimitedBy))
	case len(l.Certificates) == 0:
		p("The release created no certificates.\n\n")
	default:
		p("No certificate the release created limits how long it can run offline.\n\n")
	}
	if len(l.Certificates) > 0 {
		p("| Certificate | Expires | Renewal |\n|---|---|---|\n")
		for _, c := range l.Certificates {
			p("| %s | %s | %s |\n", cell(c.Source), c.NotAfter.UTC().Format("2006-01-02"), cell(why(c)))
		}
		p("\n")
	}
	if n := l.unknown(); n > 0 {
		p("%d certificate%s %s created at runtime by a workload. Check that the workload renews %s without the internet.\n\n",
			n, plural(n), map[bool]string{true: "was", false: "were"}[n == 1], map[bool]string{true: "it", false: "them"}[n == 1])
	}
	for _, problem := range l.Problems {
		p("- Warning: %s\n", problem)
	}
	if len(l.Problems) > 0 {
		p("\n")
	}
}

func (l *OfflineLifetime) unknown() int {
	n := 0
	for _, c := range l.Certificates {
		if c.Renewal == RenewalUnknown {
			n++
		}
	}
	return n
}

// why says how a certificate is renewed, as a sentence fragment.
func why(c Certificate) string {
	var s string
	switch c.Renewal {
	case RenewsOffline:
		s = "renews offline"
	case NeedsInternet:
		s = "its renewal needs the internet"
	case UpgradeOnly:
		s = "it's rendered by Helm, so only an upgrade replaces it"
	default:
		s = "renewal unknown"
	}
	if c.Detail != "" {
		s += " (" + c.Detail + ")"
	}
	return s
}

// Summary is one line for the end of a run.
func (l *OfflineLifetime) Summary() string {
	if l.LimitedBy == nil {
		return ""
	}
	return fmt.Sprintf("Offline lifetime: %d day%s, until %s expires; %s.", l.Days, plural(l.Days), l.LimitedBy.Source, why(*l.LimitedBy))
}

// CheckOfflineLifetime returns the ways the report fails a release that must
// run offline for at least min.
func (r *Report) CheckOfflineLifetime(min time.Duration) []string {
	l := r.OfflineLifetime
	if l == nil {
		return []string{"The report has no offline lifetime check. gapdrill v0.4.0 and later record one."}
	}
	var failures []string
	if l.LimitedBy != nil {
		if left := l.LimitedBy.NotAfter.Sub(r.FinishedAt); left < min {
			failures = append(failures, fmt.Sprintf("The release can run offline for %d days, until %s expires (%s), less than the %d required.",
				l.Days, l.LimitedBy.Source, why(*l.LimitedBy), int(min.Hours()/24)))
		}
	}
	for _, problem := range l.Problems {
		failures = append(failures, "The offline lifetime check is incomplete: "+problem)
	}
	return failures
}
