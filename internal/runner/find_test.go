// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gapdrill/gapdrill/internal/allowlist"
	"github.com/gapdrill/gapdrill/internal/report"
)

// fakeDrills replaces executeDrill for a test. The drill passes when every
// name in needs is allowed, and otherwise fails the install, which looks up
// each needed name that isn't allowed. A CronJob looks up telemetry.example
// and passes anyway.
func fakeDrills(t *testing.T, needs ...string) *[]Options {
	t.Helper()
	var runs []Options
	old := executeDrill
	t.Cleanup(func() { executeDrill = old })
	executeDrill = func(_ context.Context, o Options) (*report.Report, int, error) {
		runs = append(runs, o)
		fmt.Fprintf(o.Stderr, "drill %d\n", len(runs))
		rep := &report.Report{Drill: "web", Verdict: report.Passed}
		op := report.Operation{Name: "install", Status: report.StatusPassed}
		for _, h := range needs {
			if !slices.Contains(o.AllowHosts, h) {
				op.Findings = append(op.Findings, report.Finding{Kind: report.NetworkLookup, Host: h})
				op.Status, op.Summary, rep.Verdict = report.StatusFailed, "can't reach "+h, report.Failed
			}
		}
		cron := report.Operation{Name: "cronjobs/report", Status: report.StatusPassed}
		if !slices.Contains(o.AllowHosts, "telemetry.example") {
			cron.Findings = []report.Finding{{Kind: report.NetworkLookup, Host: "telemetry.example"}}
		}
		rep.Operations = []report.Operation{op, cron}
		return rep, map[report.Verdict]int{report.Passed: ExitPassed, report.Failed: ExitFailed}[rep.Verdict], nil
	}
	return &runs
}

func findOptions(t *testing.T) (Options, *bytes.Buffer, *bytes.Buffer) {
	var stdout, stderr bytes.Buffer
	return Options{ReportDir: t.TempDir(), ProbeURL: "https://probe.example", Stdout: &stdout, Stderr: &stderr}, &stdout, &stderr
}

func TestFindAllowList(t *testing.T) {
	fakeDNS(t, map[string][]string{"mirror.example": {"192.0.2.1"}, "cdn.example": {"192.0.2.2"}, "telemetry.example": {"192.0.2.3"}, "probe.example": {"203.0.113.9"}})
	runs := fakeDrills(t, "mirror.example", "cdn.example")
	o, stdout, stderr := findOptions(t)
	o.AllowHosts = []string{"10.20.0.0/16"}
	o.Control, o.Keep, o.Learn = true, true, true
	if code := FindAllowList(t.Context(), o, 25); code != ExitPassed {
		t.Fatalf("exit %d: %s%s", code, stdout, stderr)
	}
	for i, so := range *runs {
		if so.Control || so.Keep || so.Learn || so.Stdout != io.Discard {
			t.Errorf("drill %d ran with %+v", i+1, so)
		}
		if so.AllowHosts[0] != "10.20.0.0/16" {
			t.Errorf("drill %d allowed %v, without the given entry first", i+1, so.AllowHosts)
		}
		dir := filepath.Join(o.ReportDir, "steps", fmt.Sprintf("%02d", i+1))
		if so.ReportDir != dir {
			t.Errorf("drill %d reports to %s, want %s", i+1, so.ReportDir, dir)
		}
		if log, err := os.ReadFile(filepath.Join(dir, "drill.log")); err != nil || string(log) != fmt.Sprintf("drill %d\n", i+1) {
			t.Errorf("drill %d log %q, %v", i+1, log, err)
		}
	}
	// Grow, grow, then shrink: each half fails.
	if len(*runs) != 4 {
		t.Errorf("%d drills", len(*runs))
	}

	txt := filepath.Join(o.ReportDir, "allow-list.txt")
	got, _ := os.ReadFile(txt)
	want := "# A minimal allow-list gapdrill found for web.\n" +
		"# Drill with it: gapdrill run --allow-host @" + txt + "\n" +
		"10.20.0.0/16    # given with --allow-host\n" +
		"cdn.example     # without it, drill 4 failed: install (can't reach cdn.example)\n" +
		"mirror.example  # without it, drill 3 failed: install (can't reach mirror.example)\n"
	if string(got) != want {
		t.Errorf("allow-list.txt:\n%s\nwant:\n%s", got, want)
	}
	var rep allowlist.Report
	js, _ := os.ReadFile(filepath.Join(o.ReportDir, "allow-list.json"))
	if err := json.Unmarshal(js, &rep); err != nil || !rep.Found || !rep.Minimal || rep.Drill != "web" || rep.MaxDrills != 25 || len(rep.Steps) != 4 || !slices.Equal(rep.AlwaysAllowed, o.AllowHosts) {
		t.Errorf("allow-list.json %s, %v", js, err)
	}
	if md, _ := os.ReadFile(filepath.Join(o.ReportDir, "allow-list.md")); !strings.HasPrefix(string(md), "# Allow-list search: web\n\n**Found a minimal allow-list: 2 hosts.**") {
		t.Errorf("allow-list.md:\n%s", md)
	}

	for _, line := range []string{
		"Finding a minimal allow-list in at most 25 drills.",
		"  drill 1 · grow · nothing allowed · ✗ failed: install\n",
		"  drill 2 · grow · 2 hosts allowed · ✓ passed\n",
		"  drill 3 · shrink · 1 host allowed · ✗ failed: install\n",
	} {
		if !strings.Contains(stderr.String(), line) {
			t.Errorf("progress lacks %q:\n%s", line, stderr)
		}
	}
	for _, line := range []string{
		"Minimal allow-list, found in 4 drills:\n  cdn.example     drill 4 failed without it\n  mirror.example  drill 3 failed without it\n",
		"Drill with it: gapdrill run --allow-host @" + txt + "\n",
	} {
		if !strings.Contains(stdout.String(), line) {
			t.Errorf("summary lacks %q:\n%s", line, stdout)
		}
	}
}

func TestFindAllowListNotFound(t *testing.T) {
	// The release needs a host that doesn't resolve, and one that would let
	// the probe through.
	fakeDNS(t, map[string][]string{"probe.example": {"203.0.113.9"}, "shared.example": {"203.0.113.9"}, "telemetry.example": {"192.0.2.3"}})
	fakeDrills(t, "license.example", "shared.example")
	o, stdout, _ := findOptions(t)
	stale := filepath.Join(o.ReportDir, "allow-list.txt")
	if err := os.WriteFile(stale, []byte("old.example\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := FindAllowList(t.Context(), o, 25); code != ExitFailed {
		t.Fatalf("exit %d", code)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an earlier search's allow-list.txt is still there: %v", err)
	}
	for _, line := range []string{
		"No allow-list found. The drill fails with every host it looked up allowed",
		"Couldn't allow license.example: it doesn't resolve from this machine.\n",
		"Couldn't allow shared.example: allowing it would let the probe https://probe.example through",
	} {
		if !strings.Contains(stdout.String(), line) {
			t.Errorf("summary lacks %q:\n%s", line, stdout)
		}
	}
	if strings.Contains(stdout.String(), "Drill with it") {
		t.Errorf("summary offers an allow-list:\n%s", stdout)
	}
	if _, err := os.Stat(filepath.Join(o.ReportDir, "allow-list.md")); err != nil {
		t.Error(err)
	}
}

func TestFindAllowListErrors(t *testing.T) {
	fakeDNS(t, map[string][]string{"mirror.example": {"192.0.2.1"}, "probe.example": {"203.0.113.9"}})
	fakeDrills(t, "mirror.example")
	pass := executeDrill

	// A first drill that can't be loaded is invalid input.
	executeDrill = func(context.Context, Options) (*report.Report, int, error) {
		return nil, ExitUsage, errors.New("drill file: no such file")
	}
	o, stdout, stderr := findOptions(t)
	if code := FindAllowList(t.Context(), o, 25); code != ExitUsage {
		t.Errorf("exit %d", code)
	}
	if !strings.Contains(stderr.String(), "gapdrill: drill 1 couldn't run: drill file: no such file") || !strings.Contains(stdout.String(), "The search stopped: drill 1 couldn't run. Its log is in "+filepath.Join(o.ReportDir, "steps", "01", "drill.log")) {
		t.Errorf("stdout %s, stderr %s", stdout, stderr)
	}
	var rep allowlist.Report
	js, _ := os.ReadFile(filepath.Join(o.ReportDir, "allow-list.json"))
	if err := json.Unmarshal(js, &rep); err != nil || rep.Error != "drill 1 couldn't run: drill file: no such file" {
		t.Errorf("allow-list.json %s, %v", js, err)
	}

	// A later drill that can't be loaded, or one that errored, means a drill
	// couldn't run.
	n := 0
	executeDrill = func(ctx context.Context, o Options) (*report.Report, int, error) {
		if n++; n == 2 {
			return nil, ExitUsage, errors.New("mirror.example no longer resolves")
		}
		return pass(ctx, o)
	}
	o, _, _ = findOptions(t)
	if code := FindAllowList(t.Context(), o, 25); code != ExitError {
		t.Errorf("exit %d", code)
	}
	executeDrill = func(context.Context, Options) (*report.Report, int, error) {
		return &report.Report{Verdict: report.Errored, Error: "isolation failed"}, ExitError, nil
	}
	o, _, _ = findOptions(t)
	if code := FindAllowList(t.Context(), o, 25); code != ExitError {
		t.Errorf("exit %d", code)
	}

	// An invalid probe URL runs no drill.
	executeDrill = func(context.Context, Options) (*report.Report, int, error) {
		t.Error("a drill ran")
		return nil, ExitError, errors.New("ran")
	}
	o, _, stderr = findOptions(t)
	o.ProbeURL = "probe"
	if code := FindAllowList(t.Context(), o, 25); code != ExitUsage || !strings.Contains(stderr.String(), `invalid --probe-url "probe"`) {
		t.Errorf("exit %d, %s", code, stderr)
	}
}

// A search that found a list but can't write it didn't do its job.
func TestFindAllowListCantWriteTheList(t *testing.T) {
	fakeDNS(t, map[string][]string{"probe.example": {"203.0.113.9"}})
	old := executeDrill
	t.Cleanup(func() { executeDrill = old })
	executeDrill = func(context.Context, Options) (*report.Report, int, error) {
		return &report.Report{Verdict: report.Passed}, ExitPassed, nil
	}
	o, _, stderr := findOptions(t)
	if err := os.Mkdir(filepath.Join(o.ReportDir, "allow-list.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if code := FindAllowList(t.Context(), o, 25); code != ExitError || !strings.Contains(stderr.String(), "gapdrill: write the allow-list: ") {
		t.Errorf("exit %d, %s", code, stderr)
	}
}

// When the report directory can't be written, the search says so.
func TestFindAllowListWriteError(t *testing.T) {
	fakeDNS(t, map[string][]string{"probe.example": {"203.0.113.9"}})
	old := executeDrill
	t.Cleanup(func() { executeDrill = old })
	executeDrill = func(context.Context, Options) (*report.Report, int, error) {
		return &report.Report{Verdict: report.Passed}, ExitPassed, nil
	}
	o, _, stderr := findOptions(t)
	file := filepath.Join(o.ReportDir, "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	o.ReportDir = file
	if code := FindAllowList(t.Context(), o, 25); code != ExitError || !strings.Contains(stderr.String(), "gapdrill: ") {
		t.Errorf("exit %d, %s", code, stderr)
	}
}

func TestSummarizeAllowList(t *testing.T) {
	var b bytes.Buffer
	rep := &allowlist.Report{Result: allowlist.Result{Found: true, Passing: 3, Unused: []string{"a.example", "b.example"},
		AllowList: []allowlist.Entry{{Host: "mirror.example"}}, Steps: make([]allowlist.Step, 3)}}
	summarizeAllowList(&b, "out", rep, nil)
	want := "\nAllow-list (may not be minimal: the drill budget ran out), found in 3 drills:\n  mirror.example  not tried without\nLeft out, since nothing looked them up when a drill passed: a.example, b.example.\n"
	if b.String() != want {
		t.Errorf("got:\n%q\nwant:\n%q", b.String(), want)
	}
	b.Reset()
	summarizeAllowList(&b, "out", &allowlist.Report{Result: allowlist.Result{Found: true, Minimal: true, Passing: 1, Steps: make([]allowlist.Step, 1)}}, []string{filepath.Join("out", "allow-list.txt")})
	if want := "\nThe release needs nothing more allowed: drill 1 passed.\n\nWrote " + filepath.Join("out", "allow-list.txt") + "\nDrill with it: gapdrill run --allow-host @" + filepath.Join("out", "allow-list.txt") + "\n"; b.String() != want {
		t.Errorf("got:\n%q\nwant:\n%q", b.String(), want)
	}
}
