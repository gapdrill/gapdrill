// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

// Package attest turns a drill report into the predicate of an in-toto
// attestation, so a release workflow can sign the claim "this delivery
// passed an offline drill" and a disconnected site can verify it.
package attest

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gapdrill/gapdrill/internal/report"
)

const (
	// StatementType is the in-toto Statement version this package writes.
	StatementType = "https://in-toto.io/Statement/v1"
	// PredicateType identifies gapdrill's offline drill predicate. It names
	// the document that specifies it.
	PredicateType = "https://github.com/gapdrill/gapdrill/blob/main/docs/attestation/offline-drill-v1.md"
)

// Subject is an artifact the attestation is about, matched by digest.
type Subject struct {
	Name   string            `json:"name"`
	Digest map[string]string `json:"digest"`
}

// Statement is an unsigned in-toto Statement.
type Statement struct {
	Type          string    `json:"_type"`
	Subject       []Subject `json:"subject"`
	PredicateType string    `json:"predicateType"`
	Predicate     Predicate `json:"predicate"`
}

// Predicate is the evidence of one offline drill (offline-drill/v1).
type Predicate struct {
	Drill           string             `json:"drill"`
	GapdrillVersion string             `json:"gapdrillVersion"`
	Verdict         string             `json:"verdict"`
	StartedAt       time.Time          `json:"startedAt"`
	FinishedAt      time.Time          `json:"finishedAt"`
	Environment     report.Environment `json:"environment"`
	Isolation       Isolation          `json:"isolation"`
	Bundle          Bundle             `json:"bundle"`
	Operations      []Operation        `json:"operations"`
	// Findings counts the report's findings by kind; findings on passed
	// operations are warnings.
	Findings        map[string]int `json:"findings"`
	ChartImages     *ChartImages   `json:"chartImages,omitempty"`
	OfflineLifetime *Lifetime      `json:"offlineLifetime,omitempty"`
	// Report identifies the complete report.json the predicate summarizes.
	Report ReportRef `json:"report"`
}

// Isolation is the evidence that the cluster was offline.
type Isolation struct {
	ProbeURL            string `json:"probeURL"`
	NodeReachableBefore bool   `json:"nodeReachableBefore"`
	NodeVerified        bool   `json:"nodeVerified"`
	PodReachableBefore  bool   `json:"podReachableBefore"`
	PodVerified         bool   `json:"podVerified"`
	// RegistryOverride is set when the drill had no registry mirrors and
	// served the bundle only under a site registry's name.
	RegistryOverride *report.RegistryOverride `json:"registryOverride,omitempty"`
	// AllowedHosts is set when the drill let a site's allow-list through:
	// the cluster could reach these and nothing else outside.
	AllowedHosts []AllowedHost `json:"allowedHosts,omitempty"`
}

// AllowedHost is one entry of an allow-list drill's allow-list, with the
// addresses the drill let through for it.
type AllowedHost struct {
	Host      string   `json:"host"`
	Port      int      `json:"port,omitempty"`
	Addresses []string `json:"addresses"`
}

// Bundle is what the site had.
type Bundle struct {
	// Format is "image list", "OCI archive" or "Zarf package".
	Format        string   `json:"format"`
	ArchiveDigest string   `json:"archiveDigest,omitempty"`
	Images        []string `json:"images"`
}

// Operation is one operation's outcome.
type Operation struct {
	Name   string `json:"name"`
	Type   string `json:"type"`
	Status string `json:"status"`
}

// ChartImages summarizes the chart image annotation check.
type ChartImages struct {
	Annotated  bool     `json:"annotated"`
	Undeclared []string `json:"undeclared"`
}

// Lifetime summarizes the offline lifetime: when nothing limits it, Days and
// LimitedBy are empty.
type Lifetime struct {
	Days      *int       `json:"days,omitempty"`
	LimitedBy string     `json:"limitedBy,omitempty"`
	NotAfter  *time.Time `json:"notAfter,omitempty"`
	Renewal   string     `json:"renewal,omitempty"`
}

// ReportRef identifies a report.json by digest.
type ReportRef struct {
	SHA256 string `json:"sha256"`
}

// ErrEvidence means the report can't support an attestation at all: the
// drill couldn't run, was a learn run, or didn't verify isolation.
var ErrEvidence = errors.New("the report can't establish a strict offline run")

// Check reports why a report can't be attested. An error wrapping
// ErrEvidence means the evidence is incomplete; any other non-empty result
// lists release requirements the drill didn't meet. Only a passed strict
// drill with verified node and pod isolation is attested.
func Check(r *report.Report) ([]string, error) {
	failures, err := r.VerifyOffline(nil, "")
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrEvidence, err)
	}
	return failures, nil
}

// NewPredicate summarizes a report; raw is the report.json it was read from.
func NewPredicate(r *report.Report, raw []byte) Predicate {
	sum := sha256.Sum256(raw)
	p := Predicate{
		Drill: r.Drill, GapdrillVersion: r.GapdrillVersion, Verdict: string(r.Verdict),
		StartedAt: r.StartedAt, FinishedAt: r.FinishedAt, Environment: r.Environment,
		Isolation: Isolation{
			ProbeURL:            r.Isolation.ProbeURL,
			NodeReachableBefore: r.Isolation.ReachableBefore, NodeVerified: r.Isolation.Verified,
			PodReachableBefore: r.Isolation.PodReachableBefore, PodVerified: r.Isolation.PodVerified,
			RegistryOverride: r.Isolation.RegistryOverride,
			AllowedHosts:     allowedHosts(r.Isolation.AllowedHosts),
		},
		Bundle:     Bundle{Format: "image list", ArchiveDigest: r.Bundle.ArchiveDigest, Images: r.Bundle.Images},
		Operations: []Operation{},
		Findings:   map[string]int{},
		Report:     ReportRef{SHA256: hex.EncodeToString(sum[:])},
	}
	if r.Bundle.ArchiveDigest != "" {
		p.Bundle.Format = r.Bundle.ArchiveFormat
		if p.Bundle.Format == "" {
			p.Bundle.Format = "OCI archive" // reports from before the field
		}
	}
	if p.Bundle.Images == nil {
		p.Bundle.Images = []string{}
	}
	count := func(fs []report.Finding) {
		for _, f := range fs {
			p.Findings[string(f.Kind)]++
		}
	}
	for _, op := range r.Operations {
		p.Operations = append(p.Operations, Operation{Name: op.Name, Type: op.Type, Status: string(op.Status)})
		count(op.Findings)
	}
	count(r.Unattributed)
	if c := r.ChartImages; c != nil {
		ci := &ChartImages{Annotated: c.Annotated, Undeclared: []string{}}
		for _, u := range c.Undeclared {
			ci.Undeclared = append(ci.Undeclared, u.Image)
		}
		p.ChartImages = ci
	}
	if l := r.OfflineLifetime; l != nil {
		lt := &Lifetime{}
		if c := l.LimitedBy; c != nil {
			days, notAfter := l.Days, c.NotAfter
			lt.Days, lt.LimitedBy, lt.NotAfter, lt.Renewal = &days, c.Source, &notAfter, string(c.Renewal)
		}
		p.OfflineLifetime = lt
	}
	return p
}

// FileSubject is a file named by its base name and its SHA-256.
func FileSubject(path string) (Subject, error) {
	f, err := os.Open(path)
	if err != nil {
		return Subject{}, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return Subject{}, err
	}
	return Subject{Name: filepath.Base(path), Digest: map[string]string{"sha256": hex.EncodeToString(h.Sum(nil))}}, nil
}

// Subjects decides what the attestation is about. A drill of an OCI archive
// or Zarf package is about that file: the subjects default to its digest,
// and given subjects must include it, so a different file can't be attested
// by mistake. A drill of an image list needs the subjects named, such as the
// list or the bundle that ships.
func Subjects(r *report.Report, given []Subject) ([]Subject, error) {
	archive := strings.TrimPrefix(r.Bundle.ArchiveDigest, "sha256:")
	switch {
	case archive != "" && len(given) == 0:
		name := "oci-archive"
		if r.Bundle.ArchiveFormat == "Zarf package" {
			name = "zarf-package"
		}
		return []Subject{{Name: name, Digest: map[string]string{"sha256": archive}}}, nil
	case archive != "":
		for _, s := range given {
			if s.Digest["sha256"] == archive {
				return sortSubjects(given), nil
			}
		}
		return nil, fmt.Errorf("the drill tested %s sha256:%s, and none of the subjects is that file", strings.ToLower(formatOf(r)), archive)
	case len(given) == 0:
		return nil, errors.New("the drill used an image list, so name what the attestation is about with --subject, such as the image list or the bundle you ship")
	}
	return sortSubjects(given), nil
}

func formatOf(r *report.Report) string {
	if r.Bundle.ArchiveFormat != "" {
		return r.Bundle.ArchiveFormat
	}
	return "OCI archive"
}

func sortSubjects(s []Subject) []Subject {
	out := append([]Subject(nil), s...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func allowedHosts(hosts []report.AllowedHost) []AllowedHost {
	var out []AllowedHost
	for _, h := range hosts {
		out = append(out, AllowedHost{Host: h.Host, Port: h.Port, Addresses: h.Addresses})
	}
	return out
}
