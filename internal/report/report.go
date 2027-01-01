// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

// Package report turns a drill's evidence into findings per operation and
// renders them as Markdown and JSON.
package report

import (
	"encoding/json"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/gapdrill/gapdrill/internal/evidence"
)

// SchemaVersion identifies the JSON report format.
const SchemaVersion = "gapdrill/report/v1alpha1"

// Verdict is the drill's overall result.
type Verdict string

// Verdicts.
const (
	Passed Verdict = "passed"
	Failed Verdict = "failed"
	// Errored means the drill itself couldn't run, so nothing is known about
	// the release.
	Errored Verdict = "error"
)

// Status is one operation's result.
type Status string

// Operation statuses.
const (
	StatusPassed Status = "passed"
	StatusFailed Status = "failed"
	// StatusSkipped means there was nothing to run, such as tests for a chart
	// that has none.
	StatusSkipped Status = "skipped"
)

// Report is the result of a drill.
type Report struct {
	SchemaVersion   string      `json:"schemaVersion"`
	Drill           string      `json:"drill"`
	GapdrillVersion string      `json:"gapdrillVersion"`
	StartedAt       time.Time   `json:"startedAt"`
	FinishedAt      time.Time   `json:"finishedAt"`
	Verdict         Verdict     `json:"verdict"`
	Error           string      `json:"error,omitempty"`
	Environment     Environment `json:"environment"`
	Bundle          Bundle      `json:"bundle"`
	Isolation       Isolation   `json:"isolation"`
	Operations      []Operation `json:"operations"`
	// Unattributed holds findings outside every operation's window.
	Unattributed []Finding `json:"unattributedFindings,omitempty"`
	// Learned lists every image the release pulled, in a learn run.
	Learned []LearnedImage `json:"learnedImages,omitempty"`
	// ChartImages checks the charts' helm.sh/images annotation against the
	// images the workloads used, when the drill ran.
	ChartImages *ChartImages `json:"chartImages,omitempty"`
	// OfflineLifetime is how long the release can run offline before a
	// certificate it created expires and nothing can renew it, when the drill
	// ran.
	OfflineLifetime *OfflineLifetime `json:"offlineLifetime,omitempty"`
	// Control is what an online control run showed about the operations
	// that failed, with --control.
	Control *Control `json:"control,omitempty"`
}

// Environment describes where the drill ran.
type Environment struct {
	NodeImage string `json:"nodeImage"`
	Platform  string `json:"platform"`
	Helm      string `json:"helm,omitempty"`
}

// Bundle lists the images the offline site had.
type Bundle struct {
	// ArchiveDigest identifies the exact OCI tar supplied to an archive-backed drill.
	ArchiveDigest string `json:"archiveDigest,omitempty"`
	// ArchiveFormat is "OCI archive" or "Zarf package" for an archive-backed
	// drill.
	ArchiveFormat string   `json:"archiveFormat,omitempty"`
	Images        []string `json:"images"`
	// NotPulled lists the bundle images no node pulled during the drill.
	// Operations the drill didn't run may still need them.
	NotPulled []string `json:"notPulled,omitempty"`
}

// Isolation records how the cluster was cut off and whether that was
// verified.
type Isolation struct {
	// Verified is true when the probe URL was unreachable from every node
	// after isolation.
	Verified bool   `json:"verified"`
	ProbeURL string `json:"probeURL"`
	// ReachableBefore is true when the probe URL answered before isolation,
	// which proves the probe could have succeeded.
	ReachableBefore bool `json:"reachableBefore"`
	// PodVerified is true when the probe URL was unreachable from a pod's
	// network namespace on every node after isolation: the path workload
	// traffic takes.
	PodVerified bool `json:"podVerified"`
	// PodReachableBefore is true when the probe URL answered from a pod's
	// network namespace before isolation.
	PodReachableBefore bool `json:"podReachableBefore"`
	// ProbePods are the pods (namespace/name) whose networks the probe used
	// after isolation.
	ProbePods       []string `json:"probePods,omitempty"`
	RejectedPackets int64    `json:"rejectedPackets"`
	Warnings        []string `json:"warnings,omitempty"`
	// Learn is true for a learn run: the pods were offline, but the nodes
	// could pull images the bundle lacked from their registries.
	Learn bool `json:"learn,omitempty"`
	// Online is true for an online control run: nothing was cut off.
	Online bool `json:"online,omitempty"`
	// RegistryOverride is set for a registry override drill.
	RegistryOverride *RegistryOverride `json:"registryOverride,omitempty"`
	// AllowedHosts is the allow-list of an allow-list drill: what the
	// cluster could still reach, the way a site's firewall lets a few hosts
	// through.
	AllowedHosts []AllowedHost `json:"allowedHosts,omitempty"`
}

// AllowedHost is one entry of an allow-list drill's allow-list.
type AllowedHost struct {
	// Host is a host name, an address or an address range.
	Host string `json:"host"`
	// Port limits the entry to one TCP and UDP port. Zero allows every port.
	Port int `json:"port,omitempty"`
	// Addresses are what the egress rules let through. For a name, they're
	// the addresses it resolved to as the drill began, and CoreDNS answered
	// the name with exactly these.
	Addresses []string `json:"addresses"`
	// LookedUpBy lists the workloads that looked the name up during the
	// drill. Address entries need no lookup, so it stays empty for them.
	LookedUpBy []AllowedLookup `json:"lookedUpBy,omitempty"`
}

// AllowedLookup counts one workload's lookups of an allowed name.
type AllowedLookup struct {
	Workload string `json:"workload"`
	Count    int    `json:"count"`
}

// Entry returns the allow-list entry as gapdrill run --allow-host reads it.
func (a AllowedHost) Entry() string {
	if a.Port == 0 {
		return a.Host
	}
	if strings.Contains(a.Host, ":") {
		return "[" + a.Host + "]:" + strconv.Itoa(a.Port)
	}
	return a.Host + ":" + strconv.Itoa(a.Port)
}

// IsName reports whether the entry is a host name rather than addresses.
func (a AllowedHost) IsName() bool {
	_, addrErr := netip.ParseAddr(a.Host)
	_, prefixErr := netip.ParsePrefix(a.Host)
	return addrErr != nil && prefixErr != nil
}

// RegistryOverride describes a registry override drill: the nodes had no
// registry mirrors, and the bundle's images were served only under the site
// registry's name, the way a site that can't configure mirrors installs
// with its charts' registry values.
type RegistryOverride struct {
	// Registry is the site registry's name.
	Registry string `json:"registry"`
	// Set lists the chart values the drill set, as key=value.
	Set []string `json:"set"`
	// Joined lists the repository values left out of Set because the charts
	// join them to a registry value (see gapdrill check).
	Joined []string `json:"joined,omitempty"`
}

// Operation is one operation's result.
type Operation struct {
	Name            string    `json:"name"`
	Type            string    `json:"type"`
	Status          Status    `json:"status"`
	StartedAt       time.Time `json:"startedAt"`
	DurationSeconds float64   `json:"durationSeconds"`
	// Summary is a one-line diagnosis for failures, or a note about warnings.
	Summary  string    `json:"summary,omitempty"`
	Error    string    `json:"error,omitempty"`
	Output   string    `json:"output,omitempty"`
	Findings []Finding `json:"findings,omitempty"`
}

// FindingKind classifies a finding.
type FindingKind string

// Finding kinds, strongest cause first.
const (
	MissingImage FindingKind = "missing-image"
	// NotOverridden: in a registry override drill, a pod pulled an image by
	// another registry's name than the site registry's.
	NotOverridden   FindingKind = "not-overridden"
	NetworkLookup   FindingKind = "network-lookup"
	ImagePullFailed FindingKind = "image-pull-failed"
	ContainerFailed FindingKind = "container-failed"
)

var precedence = map[FindingKind]int{MissingImage: 0, NotOverridden: 0, NetworkLookup: 1, ImagePullFailed: 2, ContainerFailed: 3}

// Finding is something the drill saw that explains, or may explain, a
// failure.
type Finding struct {
	Kind      FindingKind   `json:"kind"`
	Message   string        `json:"message"`
	Image     string        `json:"image,omitempty"`
	Host      string        `json:"host,omitempty"`
	Container string        `json:"container,omitempty"`
	ExitCode  int32         `json:"exitCode,omitempty"`
	Pod       *evidence.Pod `json:"pod,omitempty"`
	FirstSeen time.Time     `json:"firstSeen"`
	// Count is how many times the evidence was seen (for lookups, the number
	// of queries).
	Count int      `json:"count"`
	Logs  []string `json:"logs,omitempty"`
	// Fix is the likely fix, when there's a useful one to suggest.
	Fix string `json:"fix,omitempty"`
	// ID identifies the finding across runs (see gapdrill compare): it
	// depends on what the finding is about and the workload behind it, not on
	// pod names or times.
	ID string `json:"id"`
}

// JSON renders the report as indented JSON.
func (r *Report) JSON() ([]byte, error) {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// RanCount returns the number of operations that ran, that is, weren't
// skipped.
func (r *Report) RanCount() int {
	n := 0
	for _, op := range r.Operations {
		if op.Status != StatusSkipped {
			n++
		}
	}
	return n
}

// FailedCount returns the number of failed operations.
func (r *Report) FailedCount() int {
	n := 0
	for _, op := range r.Operations {
		if op.Status == StatusFailed {
			n++
		}
	}
	return n
}
