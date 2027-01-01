// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gapdrill/gapdrill/internal/allowlist"
	"github.com/gapdrill/gapdrill/internal/dnsmon"
	"github.com/gapdrill/gapdrill/internal/lockdown"
	"github.com/gapdrill/gapdrill/internal/report"
)

// executeDrill runs one drill of an allow-list search. Tests replace it.
var executeDrill = execute

// Files an allow-list search writes to the report directory.
const (
	allowListText     = "allow-list.txt"
	allowListMarkdown = "allow-list.md"
	allowListJSON     = "allow-list.json"
)

// loadError is a drill of the search that couldn't be loaded.
type loadError struct {
	code int
	err  error
}

func (e loadError) Error() string { return e.err.Error() }

// FindAllowList runs drills to find a minimal allow-list the release needs
// on top of o.AllowHosts, with at most maxDrills drills. It writes
// allow-list.txt, allow-list.md and allow-list.json to the report
// directory, and each drill's report to steps/NN inside it, and returns the
// process exit code: 0 an allow-list was found, 1 none was, 2 a drill
// couldn't run, 3 invalid input.
func FindAllowList(ctx context.Context, o Options, maxDrills int) int {
	p := newProgress(o.Stderr, o.Verbose)
	if o.ProbeURL == "" {
		o.ProbeURL = DefaultProbeURL
	}
	if u, err := url.Parse(o.ProbeURL); err != nil || u.Hostname() == "" {
		p.errorf("invalid --probe-url %q", o.ProbeURL)
		return ExitUsage
	}
	o.Control, o.Keep, o.Learn = false, false, false
	rep := &allowlist.Report{MaxDrills: maxDrills, AlwaysAllowed: o.AllowHosts}
	p.printf("Finding a minimal allow-list in at most %d drills. Each drill runs on a fresh cluster, so this takes a while.\n", maxDrills)

	n := 0
	drill := func(ctx context.Context, allowed []string) (*report.Report, error) {
		n++
		so := o
		so.AllowHosts = append(slices.Clone(o.AllowHosts), allowed...)
		so.ReportDir = filepath.Join(o.ReportDir, filepath.FromSlash(allowlist.StepDir(n)))
		so.Stdout = io.Discard
		if err := os.MkdirAll(so.ReportDir, 0o755); err != nil {
			return nil, err
		}
		log, err := os.Create(filepath.Join(so.ReportDir, "drill.log"))
		if err != nil {
			return nil, err
		}
		defer log.Close()
		so.Stderr = log
		r, code, err := executeDrill(ctx, so)
		if r == nil {
			return nil, loadError{code, err}
		}
		if rep.Drill == "" {
			rep.Drill = r.Drill
		}
		return r, nil
	}
	check := func(ctx context.Context, name string) error { return checkAllowable(ctx, o, name) }
	res, err := allowlist.Find(ctx, drill, check, maxDrills, func(s allowlist.Step) { p.printf("%s\n", stepLine(s)) })
	rep.Result = res
	code := ExitPassed
	switch {
	case err != nil:
		rep.Error = err.Error()
		code = ExitError
		if le := (loadError{}); errors.As(err, &le) && n == 1 {
			code = le.code
		}
		p.errorf("%v", err)
	case !res.Found:
		code = ExitFailed
	}
	paths, writeErr := writeAllowList(o.ReportDir, rep)
	summarizeAllowList(o.Stdout, o.ReportDir, rep, paths)
	if writeErr != nil {
		p.errorf("write the allow-list: %v", writeErr)
		return ExitError
	}
	return code
}

// checkAllowable says why a drill can't allow a name: it doesn't resolve,
// or allowing it would let the probe through.
func checkAllowable(ctx context.Context, o Options, name string) error {
	addrs, err := resolve(ctx, name)
	if err != nil {
		return errors.New("it doesn't resolve from this machine")
	}
	r := &run{o: o, pins: []dnsmon.Pin{{Name: name, Addrs: addrs}}}
	for _, a := range addrs {
		r.allowed = append(r.allowed, lockdown.Destination{Prefix: netip.PrefixFrom(a, a.BitLen())})
	}
	if r.checkProbeCutOff(ctx) != nil {
		return fmt.Errorf("allowing it would let the probe %s through, so the drill couldn't show that everything else is cut off", o.ProbeURL)
	}
	return nil
}

// stepLine is the progress line for one drill of the search.
func stepLine(s allowlist.Step) string {
	allowed := "nothing allowed"
	switch len(s.Allowed) {
	case 0:
	case 1:
		allowed = "1 host allowed"
	default:
		allowed = fmt.Sprintf("%d hosts allowed", len(s.Allowed))
	}
	result := "✓ passed"
	if !s.Passed {
		var ops []string
		for _, f := range s.Failed {
			ops = append(ops, f.Operation)
		}
		result = "✗ failed: " + strings.Join(ops, ", ")
	}
	return fmt.Sprintf("  drill %d · %s · %s · %s", s.Number, s.Phase, allowed, result)
}

// writeAllowList writes the search's files and returns their paths. The
// allow-list itself is written only when the search found one.
func writeAllowList(dir string, rep *allowlist.Report) ([]string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	js, err := rep.JSON()
	if err != nil {
		return nil, err
	}
	files := []struct {
		name string
		data string
	}{{allowListMarkdown, rep.Markdown()}, {allowListJSON, string(js)}}
	txt := filepath.Join(dir, allowListText)
	if rep.Found {
		files = append([]struct {
			name string
			data string
		}{{allowListText, rep.Text(txt)}}, files...)
	} else if err := os.Remove(txt); err != nil && !errors.Is(err, os.ErrNotExist) {
		// An allow-list left by an earlier search isn't this one's.
		return nil, err
	}
	var paths []string
	for _, f := range files {
		path := filepath.Join(dir, f.name)
		if err := os.WriteFile(path, []byte(f.data), 0o644); err != nil {
			return paths, err
		}
		paths = append(paths, path)
	}
	return paths, nil
}

// summarizeAllowList prints what the search found.
func summarizeAllowList(w io.Writer, dir string, rep *allowlist.Report, paths []string) {
	var b strings.Builder
	b.WriteString("\n")
	switch {
	case rep.Error != "":
		// A drill that couldn't run records no step.
		n := len(rep.Steps) + 1
		fmt.Fprintf(&b, "The search stopped: drill %d couldn't run. Its log is in %s.\n", n, filepath.Join(dir, filepath.FromSlash(allowlist.StepDir(n)), "drill.log"))
	case !rep.Found:
		fmt.Fprintf(&b, "No allow-list found. %s\n", rep.Reason)
	case len(rep.AllowList) == 0:
		fmt.Fprintf(&b, "The release needs nothing more allowed: drill %d passed.\n", rep.Passing)
	default:
		what := "Minimal allow-list"
		if !rep.Minimal {
			what = "Allow-list (may not be minimal: the drill budget ran out)"
		}
		fmt.Fprintf(&b, "%s, found in %d drills:\n", what, len(rep.Steps))
		width := 0
		for _, e := range rep.AllowList {
			width = max(width, len(e.Host))
		}
		for _, e := range rep.AllowList {
			why := "not tried without"
			if e.Without > 0 {
				why = fmt.Sprintf("drill %d failed without it", e.Without)
			}
			fmt.Fprintf(&b, "  %-*s  %s\n", width, e.Host, why)
		}
	}
	if len(rep.Unused) > 0 {
		fmt.Fprintf(&b, "Left out, since nothing looked them up when a drill passed: %s.\n", strings.Join(rep.Unused, ", "))
	}
	for _, u := range rep.Unallowable {
		fmt.Fprintf(&b, "Couldn't allow %s: %s.\n", u.Host, u.Why)
	}
	if len(paths) > 0 {
		fmt.Fprintf(&b, "\nWrote %s\n", strings.Join(paths, ", "))
	}
	if rep.Found && len(paths) > 0 && filepath.Base(paths[0]) == allowListText {
		fmt.Fprintf(&b, "Drill with it: gapdrill run --allow-host @%s\n", paths[0])
	}
	_, _ = io.WriteString(w, b.String())
}
