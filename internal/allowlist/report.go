// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package allowlist

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Report is what `gapdrill run --find-allow-list` writes: the search's
// result and what it ran with.
type Report struct {
	Drill     string `json:"drill,omitempty"`
	MaxDrills int    `json:"maxDrills"`
	// AlwaysAllowed is the allow-list given with --allow-host, which every
	// drill of the search allowed and the search doesn't shrink.
	AlwaysAllowed []string `json:"alwaysAllowed,omitempty"`
	// Error says why the search stopped: a drill couldn't run.
	Error string `json:"error,omitempty"`
	Result
}

// JSON returns the report as indented JSON.
func (r *Report) JSON() ([]byte, error) {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// Text returns the allow-list in the form --allow-host @FILE reads: the
// entries given with --allow-host, then the hosts found, each with why.
// path is where the file is written, for the comment that says how to use
// it.
func (r *Report) Text(path string) string {
	var b strings.Builder
	what := "A minimal allow-list gapdrill found"
	if !r.Minimal {
		what = "An allow-list gapdrill found (the drill budget ran out, so it may not be minimal)"
	}
	if r.Drill != "" {
		what += " for " + r.Drill
	}
	fmt.Fprintf(&b, "# %s.\n# Drill with it: gapdrill run --allow-host @%s\n", what, path)
	width := 0
	for _, h := range r.AlwaysAllowed {
		width = max(width, len(h))
	}
	for _, e := range r.AllowList {
		width = max(width, len(e.Host))
	}
	for _, h := range r.AlwaysAllowed {
		fmt.Fprintf(&b, "%-*s  # given with --allow-host\n", width, h)
	}
	for _, e := range r.AllowList {
		fmt.Fprintf(&b, "%-*s  # %s\n", width, e.Host, strings.Join(strings.Fields(e.evidence()), " "))
	}
	return b.String()
}

// evidence says why an entry is on the allow-list.
func (e Entry) evidence() string {
	if e.Without == 0 {
		return "not tried without: the drill budget ran out"
	}
	return fmt.Sprintf("without it, drill %d failed: %s", e.Without, failures(e.Failed))
}

func failures(fs []Failure) string {
	var parts []string
	for _, f := range fs {
		if f.Why != "" {
			parts = append(parts, f.Operation+" ("+f.Why+")")
		} else {
			parts = append(parts, f.Operation)
		}
	}
	return strings.Join(parts, ", ")
}

// Markdown renders the report for people: the allow-list with the evidence
// for each host, the hosts that couldn't be allowed, and every drill.
func (r *Report) Markdown() string {
	var b strings.Builder
	title := "Allow-list search"
	if r.Drill != "" {
		title += ": " + r.Drill
	}
	fmt.Fprintf(&b, "# %s\n\n%s\n", title, r.outcome())

	if len(r.AllowList) > 0 {
		b.WriteString("\n| Host | Why it's needed |\n|---|---|\n")
		for _, e := range r.AllowList {
			fmt.Fprintf(&b, "| `%s` | %s |\n", e.Host, cell(upper(e.evidence())))
		}
	}
	if len(r.Unused) > 0 {
		fmt.Fprintf(&b, "\nNothing looked up `%s` in the first drill that passed, so the search left %s out without a drill.\n", strings.Join(r.Unused, "`, `"), pronoun(len(r.Unused)))
	}
	if len(r.AlwaysAllowed) > 0 {
		fmt.Fprintf(&b, "\nEvery drill also allowed the entries given with `--allow-host`, which the search doesn't shrink: `%s`.\n", strings.Join(r.AlwaysAllowed, "`, `"))
	}
	if len(r.Unallowable) > 0 {
		b.WriteString("\n## Hosts the search couldn't allow\n\nThe release looked these up, but a drill can't let them through by name.\n\n| Host | Why |\n|---|---|\n")
		for _, u := range r.Unallowable {
			fmt.Fprintf(&b, "| `%s` | %s |\n", cell(u.Host), cell(upper(u.Why)))
		}
	}
	if len(r.Steps) > 0 {
		b.WriteString("\n## Drills\n\nThe search grows the allow-list from the hosts the failing operations looked up until a drill passes, then shrinks it with QuickXplain until every host left is needed.\n\n| Drill | Phase | Allowed | Result |\n|---|---|---|---|\n")
		for _, s := range r.Steps {
			allowed := "nothing"
			if len(s.Allowed) > 0 {
				allowed = "`" + strings.Join(s.Allowed, "`, `") + "`"
			}
			result := "passed"
			if !s.Passed {
				result = "failed: " + failures(s.Failed)
			}
			fmt.Fprintf(&b, "| %d | %s | %s | %s |\n", s.Number, s.Phase, allowed, cell(result))
		}
		b.WriteString("\nEach drill's report and log are in `steps/NN/`.\n")
	}
	return b.String()
}

func (r *Report) outcome() string {
	drills := drills(len(r.Steps))
	switch {
	case r.Error != "":
		return fmt.Sprintf("**The search stopped** after %s: %s.", drills, strings.TrimSuffix(r.Error, "."))
	case !r.Found:
		return "**No allow-list found.** " + r.Reason
	case len(r.AllowList) == 0:
		if len(r.AlwaysAllowed) > 0 {
			return fmt.Sprintf("**The release needs nothing more allowed:** drill %d passed with only the entries given with `--allow-host`.", r.Passing)
		}
		return fmt.Sprintf("**The release needs no allow-list:** drill %d passed with nothing allowed.", r.Passing)
	case !r.Minimal:
		return fmt.Sprintf("**Found an allow-list of %s** that passes (drill %d). %s Run again with a larger `--max-drills` to shrink it.", hostCount(len(r.AllowList)), r.Passing, r.Reason)
	case len(r.AllowList) == 1:
		return fmt.Sprintf("**Found a minimal allow-list: 1 host.** Drill %d passed with it allowed, and the drill without it failed. The search ran %s.", r.Passing, drills)
	default:
		return fmt.Sprintf("**Found a minimal allow-list: %d hosts.** Drill %d passed with them allowed, and without any one of them a drill failed. The search ran %s.", len(r.AllowList), r.Passing, drills)
	}
}

// StepDir is where the search writes drill n's report, inside the report
// directory.
func StepDir(n int) string { return fmt.Sprintf("steps/%02d", n) }

func hostCount(n int) string {
	if n == 1 {
		return "1 host"
	}
	return fmt.Sprintf("%d hosts", n)
}

func pronoun(n int) string {
	if n == 1 {
		return "it"
	}
	return "them"
}

func upper(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func cell(s string) string {
	return strings.ReplaceAll(strings.Join(strings.Fields(s), " "), "|", `\|`)
}
