// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gapdrill/gapdrill/internal/attest"
	"github.com/gapdrill/gapdrill/internal/report"
	"github.com/gapdrill/gapdrill/internal/runner"
)

// passedDrill is a strict drill that passed with verified isolation.
func passedDrill() *report.Report {
	cert := report.Certificate{Source: "Secret web/web-tls (tls.crt)", NotAfter: time.Date(2027, 12, 9, 0, 0, 0, 0, time.UTC), Renewal: report.UpgradeOnly}
	return &report.Report{
		Drill: "web", GapdrillVersion: "v0.5.0", Verdict: report.Passed,
		Isolation: report.Isolation{
			Verified: true, ReachableBefore: true, ProbeURL: "https://1.1.1.1",
			PodVerified: true, PodReachableBefore: true, ProbePods: []string{"kube-system/coredns-1"},
		},
		Bundle: report.Bundle{Images: []string{"ghcr.io/acme/web:1"}},
		Operations: []report.Operation{
			{Name: "install", Type: "helmInstall", Status: report.StatusPassed,
				Findings: []report.Finding{{Kind: report.NetworkLookup, Host: "telemetry.example"}}},
			{Name: "chart-tests", Type: "helmTest", Status: report.StatusSkipped},
		},
		ChartImages:     &report.ChartImages{Annotated: true, Undeclared: []report.UsedImage{{Image: "ghcr.io/acme/helper:1"}}},
		OfflineLifetime: &report.OfflineLifetime{LimitedBy: &cert, Days: 364, Certificates: []report.Certificate{cert}},
	}
}

func TestAttest(t *testing.T) {
	t.Chdir(t.TempDir())
	writeFile(t, "images.txt", "ghcr.io/acme/web:1\n")
	writeFile(t, "package.tar.zst", "the shipped package")
	pkg := sha256.Sum256([]byte("the shipped package"))
	pkgDigest := hex.EncodeToString(pkg[:])

	// An image list drill must name its subjects.
	writeReport(t, "list.json", passedDrill())
	if code, _, stderr := execute(t, "attest", "list.json"); code != runner.ExitUsage || !strings.Contains(stderr, "--subject") {
		t.Errorf("an image list without --subject: exit %d, %s", code, stderr)
	}
	code, out, stderr := execute(t, "attest", "list.json", "--subject", "images.txt", "-o", "pred.json", "--statement", "stmt.json")
	if code != runner.ExitPassed || !strings.Contains(out, "images.txt sha256:") {
		t.Fatalf("exit %d\n%s%s", code, out, stderr)
	}
	raw, err := os.ReadFile("list.json")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	var st attest.Statement
	b, err := os.ReadFile("stmt.json")
	if err != nil || json.Unmarshal(b, &st) != nil {
		t.Fatalf("statement: %v\n%s", err, b)
	}
	p := st.Predicate
	switch {
	case st.Type != attest.StatementType || st.PredicateType != attest.PredicateType:
		t.Errorf("statement type %q, predicate type %q", st.Type, st.PredicateType)
	case p.Report.SHA256 != hex.EncodeToString(sum[:]):
		t.Errorf("the predicate names report %s, not the report it read", p.Report.SHA256)
	case !p.Isolation.NodeVerified || !p.Isolation.PodVerified || p.Bundle.Format != "image list":
		t.Errorf("predicate isolation or bundle: %+v %+v", p.Isolation, p.Bundle)
	case p.Findings["network-lookup"] != 1 || len(p.Operations) != 2:
		t.Errorf("findings %v, operations %v", p.Findings, p.Operations)
	case p.OfflineLifetime == nil || p.OfflineLifetime.Days == nil || *p.OfflineLifetime.Days != 364 || p.OfflineLifetime.Renewal != "upgrade-only":
		t.Errorf("offline lifetime %+v", p.OfflineLifetime)
	case p.ChartImages == nil || len(p.ChartImages.Undeclared) != 1:
		t.Errorf("chart images %+v", p.ChartImages)
	}
	if p.Isolation.RegistryOverride != nil || p.Isolation.AllowedHosts != nil {
		t.Errorf("an offline drill with mirrors has a registry override or an allow-list: %+v", p.Isolation)
	}
	// A registry override drill's attestation says so.
	override := passedDrill()
	override.Isolation.RegistryOverride = &report.RegistryOverride{Registry: "registry.gapdrill.invalid", Set: []string{"global.imageRegistry=registry.gapdrill.invalid"}}
	writeReport(t, "override.json", override)
	if code, _, stderr := execute(t, "attest", "override.json", "--subject", "images.txt", "--statement", "override-stmt.json"); code != runner.ExitPassed {
		t.Fatalf("a registry override drill: exit %d, %s", code, stderr)
	}
	var ost attest.Statement
	if b, err := os.ReadFile("override-stmt.json"); err != nil || json.Unmarshal(b, &ost) != nil ||
		!reflect.DeepEqual(ost.Predicate.Isolation.RegistryOverride, override.Isolation.RegistryOverride) {
		t.Errorf("the override drill's predicate: %v\n%s", err, b)
	}
	// An allow-list drill's attestation names what the drill let through,
	// without the lookups.
	allowed := passedDrill()
	allowed.Isolation.AllowedHosts = []report.AllowedHost{
		{Host: "pypi.org", Port: 443, Addresses: []string{"151.101.0.223"}, LookedUpBy: []report.AllowedLookup{{Workload: "Job migrate", Count: 2}}},
		{Host: "10.20.0.0/16", Addresses: []string{"10.20.0.0/16"}},
	}
	writeReport(t, "allowed.json", allowed)
	if code, _, stderr := execute(t, "attest", "allowed.json", "--subject", "images.txt", "--statement", "allowed-stmt.json"); code != runner.ExitPassed {
		t.Fatalf("an allow-list drill: exit %d, %s", code, stderr)
	}
	var ast attest.Statement
	want := []attest.AllowedHost{{Host: "pypi.org", Port: 443, Addresses: []string{"151.101.0.223"}}, {Host: "10.20.0.0/16", Addresses: []string{"10.20.0.0/16"}}}
	if b, err := os.ReadFile("allowed-stmt.json"); err != nil || json.Unmarshal(b, &ast) != nil ||
		!reflect.DeepEqual(ast.Predicate.Isolation.AllowedHosts, want) || strings.Contains(string(b), "lookedUpBy") {
		t.Errorf("the allow-list drill's predicate: %v\n%s", err, b)
	}
	// The predicate file is the predicate alone, for actions/attest.
	if b, err := os.ReadFile("pred.json"); err != nil || strings.Contains(string(b), "_type") || !strings.Contains(string(b), `"drill": "web"`) {
		t.Errorf("predicate file: %v\n%s", err, b)
	}

	// A package drill is about that package, by default and when named.
	pkgReport := passedDrill()
	pkgReport.Bundle.ArchiveDigest, pkgReport.Bundle.ArchiveFormat = "sha256:"+pkgDigest, "Zarf package"
	writeReport(t, "pkg.json", pkgReport)
	if code, out, _ := execute(t, "attest", "pkg.json"); code != runner.ExitPassed || !strings.Contains(out, "zarf-package sha256:"+pkgDigest) {
		t.Errorf("default package subject: exit %d\n%s", code, out)
	}
	if code, out, _ := execute(t, "attest", "pkg.json", "--subject", "package.tar.zst", "--subject", "images.txt"); code != runner.ExitPassed || !strings.Contains(out, "package.tar.zst sha256:"+pkgDigest) {
		t.Errorf("named package subject: exit %d\n%s", code, out)
	}
	// Another file can't stand in for the package the drill tested.
	if code, _, stderr := execute(t, "attest", "pkg.json", "--subject", "images.txt"); code != runner.ExitUsage || !strings.Contains(stderr, "none of the subjects") {
		t.Errorf("a different file: exit %d, %s", code, stderr)
	}
}

func TestAttestOnlyPassedStrictDrills(t *testing.T) {
	t.Chdir(t.TempDir())
	writeFile(t, "images.txt", "ghcr.io/acme/web:1\n")
	for _, tc := range []struct {
		name   string
		change func(*report.Report)
		code   int
		want   string
	}{
		{"failed", func(r *report.Report) { r.Verdict = report.Failed; r.Operations[0].Status = report.StatusFailed }, runner.ExitFailed, "didn't pass"},
		{"learn run", func(r *report.Report) { r.Isolation.Learn = true }, runner.ExitError, "learn run"},
		{"pod egress unverified", func(r *report.Report) { r.Isolation.PodVerified = false }, runner.ExitError, "pod network"},
		{"nothing ran", func(r *report.Report) { r.Operations = r.Operations[1:] }, runner.ExitFailed, "skipped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := passedDrill()
			tc.change(r)
			path := fmt.Sprintf("%s.json", strings.ReplaceAll(tc.name, " ", "-"))
			writeReport(t, path, r)
			code, out, _ := execute(t, "attest", path, "--subject", "images.txt")
			if code != tc.code || !strings.Contains(out, tc.want) {
				t.Errorf("exit %d, want %d and %q:\n%s", code, tc.code, tc.want, out)
			}
			if _, err := os.Stat("offline-drill.predicate.json"); err == nil {
				t.Errorf("a predicate was written for a drill that can't be attested")
				os.Remove("offline-drill.predicate.json")
			}
		})
	}
}
