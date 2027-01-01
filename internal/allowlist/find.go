// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

// Package allowlist finds a minimal allow-list for a release: outside hosts
// a site must let through for every operation of a drill to pass, none of
// which it can do without.
//
// The search runs drills. It first grows an allow-list from the hosts that
// failing operations looked up, as lineage-driven fault injection narrows
// its search to what the failures depended on (P. Alvaro, J. Rosen and
// J. M. Hellerstein, Lineage-driven Fault Injection, SIGMOD 2015). Once a
// drill passes, it shrinks the list with QuickXplain (see isolate.Minimal)
// to one that is 1-minimal: without any one of its hosts, a drill fails.
package allowlist

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/gapdrill/gapdrill/internal/isolate"
	"github.com/gapdrill/gapdrill/internal/lockdown"
	"github.com/gapdrill/gapdrill/internal/report"
)

// Drill runs the drill with the given host names allowed and returns its
// report.
type Drill func(ctx context.Context, allowed []string) (*report.Report, error)

// Check returns an error, saying why, when a drill can't allow a host name:
// for example, when it doesn't resolve from the machine the drills run on.
type Check func(ctx context.Context, name string) error

// Phases of the search.
const (
	Grow   = "grow"
	Shrink = "shrink"
)

// Step is one drill of the search.
type Step struct {
	Number  int      `json:"number"`
	Phase   string   `json:"phase"`
	Allowed []string `json:"allowed"`
	Passed  bool     `json:"passed"`
	// Failed lists the operations that failed.
	Failed []Failure `json:"failed,omitempty"`
}

// Failure is an operation that failed in a step, and why.
type Failure struct {
	Operation string `json:"operation"`
	Why       string `json:"why,omitempty"`
}

// Entry is one host of the allow-list found, with the evidence that the
// release needs it: a step that allowed every other host of the list, but
// not this one, and failed.
type Entry struct {
	Host string `json:"host"`
	// Without is the number of that step.
	Without int       `json:"without,omitempty"`
	Failed  []Failure `json:"failed,omitempty"`
}

// Unallowable is a host the release looked up that the search couldn't
// allow.
type Unallowable struct {
	Host string `json:"host"`
	Why  string `json:"why"`
}

// Result is what the search found.
type Result struct {
	// Found is true when a drill passed with AllowList allowed.
	Found bool `json:"found"`
	// Minimal is true when removing any one entry of AllowList made a drill
	// fail. It's false when the drill budget ran out while shrinking.
	Minimal   bool    `json:"minimal"`
	AllowList []Entry `json:"allowList"`
	// Unused lists the hosts the first passing drill allowed that nothing
	// looked up in it. The search dropped them without a drill.
	Unused []string `json:"unused,omitempty"`
	// Passing is the number of the step that passed with AllowList.
	Passing     int           `json:"passing,omitempty"`
	Unallowable []Unallowable `json:"unallowable,omitempty"`
	// Reason says why no allow-list was found, or why it may not be
	// minimal.
	Reason string `json:"reason,omitempty"`
	Steps  []Step `json:"steps"`
}

// ErrBudget means the search ran out of drills.
var ErrBudget = errors.New("the drill budget ran out")

// errInconsistent means a drill failed that, by what earlier drills showed,
// should have passed.
var errInconsistent = errors.New("inconsistent drills")

type search struct {
	drill  Drill
	check  Check
	budget int
	onStep func(Step)
	steps  []Step
	// tested maps a set of hosts, joined, to the step that ran it.
	tested map[string]int
}

// Find searches for a minimal allow-list with at most budget drills.
// onStep, if set, is called after each drill. An error means a drill
// couldn't run, so the search can't go on.
func Find(ctx context.Context, drill Drill, check Check, budget int, onStep func(Step)) (Result, error) {
	s := &search{drill: drill, check: check, budget: budget, onStep: onStep, tested: map[string]int{}}
	res, err := s.find(ctx)
	res.Steps = s.steps
	return res, err
}

func (s *search) find(ctx context.Context) (Result, error) {
	var res Result
	var allowed []string
	var rep *report.Report
	seen := map[string]bool{}
	for {
		var st Step
		var err error
		st, rep, err = s.test(ctx, Grow, allowed)
		if errors.Is(err, ErrBudget) {
			res.Reason = fmt.Sprintf("The drill budget ran out after %s before a drill passed.", drills(len(s.steps)))
			return res, nil
		}
		if err != nil {
			return res, err
		}
		if st.Passed {
			break
		}
		// Lineage: the hosts the failing operations looked up first, then,
		// in case an earlier operation's failed lookup broke a later one,
		// every host the drill looked up.
		add := s.allowable(ctx, lookups(rep, true), seen, &res)
		if len(add) == 0 {
			add = s.allowable(ctx, lookups(rep, false), seen, &res)
		}
		if len(add) == 0 {
			res.Reason = "The drill fails with every host it looked up allowed, so no allow-list of host names makes it pass."
			return res, nil
		}
		allowed = sorted(append(allowed, add...))
	}

	// Lineage again: a host nothing looked up in the drill that passed goes
	// without a drill.
	candidates := allowed
	if res.Unused = unused(rep, allowed); len(res.Unused) > 0 {
		candidates = minus(allowed, res.Unused)
	}
	// The drill failed with nothing allowed, and passes with the candidates,
	// as Minimal assumes. It infers the list it returns without always
	// running it, so a drill checks the list if none has.
	minimal, err := isolate.Minimal(candidates, func(hosts []string) (bool, error) { return s.passes(ctx, hosts) })
	if err == nil {
		var ok bool
		if ok, err = s.passes(ctx, minimal); err == nil && !ok {
			err = errInconsistent
		}
	}
	res.Found, res.Minimal = true, err == nil
	switch {
	case errors.Is(err, ErrBudget):
		res.Reason = fmt.Sprintf("The drill budget ran out after %s, so the allow-list passes but may not be minimal.", drills(len(s.steps)))
		minimal = s.smallestPassing()
	case errors.Is(err, errInconsistent):
		res.Reason = fmt.Sprintf("Drill %d, with the hosts the search narrowed the list to, failed where the drills before it showed it should pass: the release may not pass or fail the same way every time, or allowing one host changed what it did without another. The allow-list is the smallest a drill passed with.", s.tested[key(minimal)])
		minimal = s.smallestPassing()
	case err != nil:
		return res, err
	}
	res.Passing = s.tested[key(minimal)]
	for _, h := range minimal {
		e := Entry{Host: h}
		if st, ok := s.without(minimal, h); ok {
			e.Without, e.Failed = st.Number, st.Failed
		}
		res.AllowList = append(res.AllowList, e)
	}
	return res, nil
}

// smallestPassing returns the fewest hosts a step passed with, the first
// such step's.
func (s *search) smallestPassing() []string {
	var best *Step
	for i, st := range s.steps {
		if st.Passed && (best == nil || len(st.Allowed) < len(best.Allowed)) {
			best = &s.steps[i]
		}
	}
	return best.Allowed
}

// without returns the step that shows the release needs host h of list: it
// allowed every other host of list, but not h, and failed. Of such steps,
// it's the one that allowed the fewest hosts, and the first of those.
func (s *search) without(list []string, h string) (Step, bool) {
	var best *Step
	for i, st := range s.steps {
		if st.Passed || slices.Contains(st.Allowed, h) || len(minus(list, st.Allowed)) > 1 {
			continue
		}
		if best == nil || len(st.Allowed) < len(best.Allowed) {
			best = &s.steps[i]
		}
	}
	if best == nil {
		return Step{}, false
	}
	return *best, true
}

// passes reports whether the drill passes with hosts allowed, running it
// only if no step has.
func (s *search) passes(ctx context.Context, hosts []string) (bool, error) {
	if n, ok := s.tested[key(hosts)]; ok {
		return s.steps[n-1].Passed, nil
	}
	st, _, err := s.test(ctx, Shrink, hosts)
	return st.Passed, err
}

func (s *search) test(ctx context.Context, phase string, hosts []string) (Step, *report.Report, error) {
	if len(s.steps) >= s.budget {
		return Step{}, nil, ErrBudget
	}
	hosts = sorted(hosts)
	rep, err := s.drill(ctx, hosts)
	if err != nil {
		return Step{}, nil, fmt.Errorf("drill %d couldn't run: %w", len(s.steps)+1, err)
	}
	if rep.Verdict == report.Errored {
		return Step{}, nil, fmt.Errorf("drill %d couldn't run: %s", len(s.steps)+1, rep.Error)
	}
	st := Step{Number: len(s.steps) + 1, Phase: phase, Allowed: hosts, Passed: rep.Verdict == report.Passed}
	if st.Allowed == nil {
		st.Allowed = []string{}
	}
	for _, op := range rep.Operations {
		if op.Status == report.StatusFailed {
			st.Failed = append(st.Failed, Failure{Operation: op.Name, Why: op.Summary})
		}
	}
	s.steps = append(s.steps, st)
	s.tested[key(hosts)] = st.Number
	if s.onStep != nil {
		s.onStep(st)
	}
	return st, rep, nil
}

// allowable returns the hosts not seen before that can be allowed by name,
// and records the ones that can't.
func (s *search) allowable(ctx context.Context, hosts []string, seen map[string]bool, res *Result) []string {
	var out []string
	for _, h := range hosts {
		if seen[h] {
			continue
		}
		seen[h] = true
		a, err := lockdown.ParseAllowance(h)
		switch {
		case err != nil:
			res.Unallowable = append(res.Unallowable, Unallowable{Host: h, Why: strings.TrimPrefix(err.Error(), fmt.Sprintf("allow-list entry %q: ", h))})
		case a.Name == "" || a.Port != 0:
			res.Unallowable = append(res.Unallowable, Unallowable{Host: h, Why: "it isn't a host name"})
		default:
			if err := s.check(ctx, a.Name); err != nil {
				res.Unallowable = append(res.Unallowable, Unallowable{Host: h, Why: err.Error()})
				continue
			}
			out = append(out, a.Name)
		}
	}
	return out
}

// unused returns the hosts of allowed that nothing looked up in rep's drill.
// A host the report doesn't list isn't known to be unused.
func unused(rep *report.Report, allowed []string) []string {
	var out []string
	for _, h := range rep.Isolation.AllowedHosts {
		if h.IsName() && h.Port == 0 && len(h.LookedUpBy) == 0 && slices.Contains(allowed, h.Host) {
			out = append(out, h.Host)
		}
	}
	return sorted(out)
}

// lookups returns the hosts a drill was blocked from looking up: by the
// operations that failed, or with all, by anything.
func lookups(rep *report.Report, failedOnly bool) []string {
	var out []string
	add := func(fs []report.Finding) {
		for _, f := range fs {
			if f.Kind == report.NetworkLookup && f.Host != "" {
				out = append(out, strings.ToLower(f.Host))
			}
		}
	}
	for _, op := range rep.Operations {
		if !failedOnly || op.Status == report.StatusFailed {
			add(op.Findings)
		}
	}
	if !failedOnly {
		add(rep.Unattributed)
	}
	return sorted(out)
}

func drills(n int) string {
	if n == 1 {
		return "1 drill"
	}
	return fmt.Sprintf("%d drills", n)
}

func sorted(hosts []string) []string {
	out := slices.Clone(hosts)
	slices.Sort(out)
	return slices.Compact(out)
}

func key(hosts []string) string { return strings.Join(sorted(hosts), ",") }

func minus(c, sub []string) []string {
	var out []string
	for _, h := range c {
		if !slices.Contains(sub, h) {
			out = append(out, h)
		}
	}
	return out
}
