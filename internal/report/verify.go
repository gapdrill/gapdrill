// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"errors"
	"fmt"
	"strings"
)

// VerifyOffline checks a decoded report with a validated verdict and statuses.
// An error means the report cannot establish strict isolation. Otherwise each
// returned failure is a release requirement the recorded run did not meet.
func (r *Report) VerifyOffline(required []string, archiveDigest string) ([]string, error) {
	switch {
	case r.Verdict == Errored:
		return nil, fmt.Errorf("the drill could not run: %s", r.Error)
	case r.Isolation.Learn:
		return nil, errors.New("this was a learn run with upstream image pulls enabled")
	case r.Isolation.Online:
		return nil, errors.New("this was an online control run")
	case strings.TrimSpace(r.Isolation.ProbeURL) == "":
		return nil, errors.New("the report has no isolation probe URL")
	case !r.Isolation.ReachableBefore:
		return nil, fmt.Errorf("the probe %s was not reachable before isolation", r.Isolation.ProbeURL)
	case !r.Isolation.Verified:
		return nil, fmt.Errorf("the report does not confirm that %s was unreachable after isolation", r.Isolation.ProbeURL)
	case !r.Isolation.PodReachableBefore:
		return nil, fmt.Errorf("the probe %s was not reachable from a pod before isolation", r.Isolation.ProbeURL)
	case !r.Isolation.PodVerified:
		return nil, fmt.Errorf("the report does not confirm that %s was unreachable from the pod network after isolation", r.Isolation.ProbeURL)
	}

	var failures []string
	if archiveDigest != "" && r.Bundle.ArchiveDigest != archiveDigest {
		if r.Bundle.ArchiveDigest == "" {
			failures = append(failures, fmt.Sprintf("The report has no archive digest for the required delivery %s.", archiveDigest))
		} else {
			failures = append(failures, fmt.Sprintf("Expected archive %s. The drill used %s.", archiveDigest, r.Bundle.ArchiveDigest))
		}
	}
	if r.RanCount() == 0 {
		failures = append(failures, "Every operation was skipped.")
	}

	// A declared operation and an expanded CronJob can share a name. A
	// passing occurrence must never hide a skipped or failed one.
	seen := make(map[string]bool)
	skipped := make(map[string]bool)
	for _, op := range r.Operations {
		seen[op.Name] = true
		switch op.Status {
		case StatusFailed:
			failures = append(failures, fmt.Sprintf("Operation %q failed.", op.Name))
		case StatusSkipped:
			skipped[op.Name] = true
		}
	}
	for _, name := range required {
		switch {
		case !seen[name]:
			failures = append(failures, fmt.Sprintf("Required operation %q is missing from the report.", name))
		case skipped[name]:
			failures = append(failures, fmt.Sprintf("Required operation %q was skipped.", name))
		}
	}
	return failures, nil
}

// CheckAllowedHosts returns a failure for each allow-list entry the drill
// let through that permitted doesn't list, so a report from an allow-list
// drill can't pass a gate for a site that allows less. Entries match in the
// form AllowedHost.Entry returns.
func (r *Report) CheckAllowedHosts(permitted []string) []string {
	ok := make(map[string]bool, len(permitted))
	for _, p := range permitted {
		ok[p] = true
	}
	var failures []string
	for _, h := range r.Isolation.AllowedHosts {
		if !ok[h.Entry()] {
			failures = append(failures, fmt.Sprintf("The drill let %s through, and --allow-host doesn't list it. A site that blocks it may fail where the drill passed.", h.Entry()))
		}
	}
	return failures
}
