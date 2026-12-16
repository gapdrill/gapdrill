// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"reflect"
	"strings"
	"testing"
)

func ops(statuses ...string) []Operation {
	var out []Operation
	for i := 0; i < len(statuses); i += 2 {
		out = append(out, Operation{Name: statuses[i], Type: "exec", Status: Status(statuses[i+1])})
	}
	return out
}

func TestCompareControl(t *testing.T) {
	offline := &Report{Verdict: Failed, Operations: ops(
		"install", "failed",
		"cleanup", "failed", // a declared operation and
		"cleanup", "failed", // an expanded CronJob with the same name
		"chart-tests", "passed",
		"migrate", "failed",
		"upgrade", "failed",
	)}
	online := &Report{Verdict: Failed, Operations: ops(
		"install", "passed",
		"cleanup", "failed",
		"cleanup", "passed",
		"chart-tests", "passed",
		"migrate", "skipped",
	)}
	c := CompareControl(offline, online, "control/report.json")
	want := []ControlOperation{
		{Name: "install", Online: StatusPassed, Cause: CauseOffline},
		{Name: "cleanup", Online: StatusFailed, Cause: CauseNotOffline},
		{Name: "cleanup", Online: StatusPassed, Cause: CauseOffline},
		{Name: "migrate", Online: StatusSkipped, Cause: CauseUnknown},
		{Name: "upgrade", Cause: CauseUnknown},
	}
	if !reflect.DeepEqual(c.Operations, want) || c.Report != "control/report.json" || c.Verdict != Failed {
		t.Fatalf("got %+v", c)
	}
	if c.Count(CauseOffline) != 2 || c.Count(CauseNotOffline) != 1 || c.Count(CauseUnknown) != 2 {
		t.Errorf("counts: %d %d %d", c.Count(CauseOffline), c.Count(CauseNotOffline), c.Count(CauseUnknown))
	}
	if got, want := c.Summary(), "Online control run: install and cleanup fail only offline; cleanup fails online too, so the network isn't the cause; the control didn't run migrate and upgrade."; got != want {
		t.Errorf("summary:\n%s\nwant\n%s", got, want)
	}

	offline.Control = c
	md := offline.Markdown()
	for _, s := range []string{
		"## Online control run\n",
		"([report](control/report.json))",
		"| install | ✓ passed | Fails only offline |",
		"| cleanup | ✗ failed | Fails online too: not an offline problem |",
		"| upgrade | didn't run | Unknown |",
	} {
		if !strings.Contains(md, s) {
			t.Errorf("markdown lacks %q:\n%s", s, md)
		}
	}
}

func TestCompareControlErrored(t *testing.T) {
	offline := &Report{Verdict: Failed, Operations: ops("install", "failed")}
	online := &Report{Verdict: Errored, Error: "create cluster: no space left on device"}
	c := CompareControl(offline, online, "control/report.json")
	if len(c.Operations) != 1 || c.Operations[0].Cause != CauseUnknown {
		t.Errorf("operations: %+v", c.Operations)
	}
	if s := c.Summary(); !strings.Contains(s, "couldn't run (create cluster: no space left on device)") {
		t.Errorf("summary: %s", s)
	}
}

func TestOnlineReportIsNotOfflineEvidence(t *testing.T) {
	r := &Report{Verdict: Passed, Operations: ops("install", "passed"), Isolation: Isolation{
		Online: true, ProbeURL: "https://example.com", ReachableBefore: true, Verified: true, PodReachableBefore: true, PodVerified: true,
	}}
	if _, err := r.VerifyOffline(nil, ""); err == nil || !strings.Contains(err.Error(), "online control run") {
		t.Errorf("VerifyOffline accepted an online report: %v", err)
	}
	label, detail := r.Outcome()
	if !strings.HasPrefix(label, "Online control run · ") || !strings.Contains(detail, "could reach the internet") {
		t.Errorf("outcome: %s: %s", label, detail)
	}
	if md := r.Markdown(); strings.Contains(md, "How the cluster was isolated") || !strings.Contains(md, "Nothing was cut off") {
		t.Errorf("markdown describes isolation:\n%s", md)
	}
}
