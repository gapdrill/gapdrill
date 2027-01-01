// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package allowlist

import (
	"context"
	"errors"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gapdrill/gapdrill/internal/report"
)

// op is an operation of a fake drill: it looks up hosts, and fails unless
// every host in needs is allowed.
type op struct {
	name    string
	lookups []string
	needs   []string
}

// fakeDrill runs ops in order. An operation looks up only the hosts it
// reaches: it stops at its first needed host that isn't allowed, the way a
// component stops at its first failed download.
func fakeDrill(ops ...op) (Drill, *[][]string) {
	var calls [][]string
	return func(_ context.Context, allowed []string) (*report.Report, error) {
		calls = append(calls, allowed)
		rep := &report.Report{Verdict: report.Passed}
		// A chart without tests skips them: that isn't a failure.
		defer func() {
			rep.Operations = append(rep.Operations, report.Operation{Name: "tests", Status: report.StatusSkipped})
		}()
		for _, o := range ops {
			ro := report.Operation{Name: o.name, Status: report.StatusPassed}
			for _, h := range o.lookups {
				if !slices.Contains(allowed, h) {
					ro.Findings = append(ro.Findings, report.Finding{Kind: report.NetworkLookup, Host: h})
				}
				if slices.Contains(o.needs, h) && !slices.Contains(allowed, h) {
					ro.Status, ro.Summary, rep.Verdict = report.StatusFailed, "needs "+h, report.Failed
					break
				}
			}
			rep.Operations = append(rep.Operations, ro)
		}
		return rep, nil
	}, &calls
}

func resolvesExcept(bad ...string) Check {
	return func(_ context.Context, name string) error {
		if slices.Contains(bad, name) {
			return errors.New("it doesn't resolve from this machine")
		}
		return nil
	}
}

func hosts(es []Entry) []string {
	var out []string
	for _, e := range es {
		out = append(out, e.Host)
	}
	return out
}

// The search grows the list from the failing operations' lookups, finds a
// host that appears only once another is allowed, then drops a host that
// was looked up but isn't needed.
func TestFind(t *testing.T) {
	drill, calls := fakeDrill(
		// The installer downloads from a mirror, then from its CDN.
		op{name: "install", lookups: []string{"mirror.example", "cdn.example"}, needs: []string{"mirror.example", "cdn.example"}},
		// The backup job phones home (tolerated) before it uploads.
		op{name: "cronjobs/backup", lookups: []string{"telemetry.example", "backup.example"}, needs: []string{"backup.example"}},
	)
	var seen []int
	res, err := Find(t.Context(), drill, resolvesExcept(), 25, func(s Step) { seen = append(seen, s.Number) })
	if err != nil {
		t.Fatal(err)
	}
	if !res.Found || !res.Minimal || res.Reason != "" {
		t.Fatalf("result %+v", res)
	}
	if got, want := hosts(res.AllowList), []string{"backup.example", "cdn.example", "mirror.example"}; !reflect.DeepEqual(got, want) {
		t.Errorf("allow-list %v, want %v", got, want)
	}
	// Grow: nothing, then the failing operations' lookups, then the CDN.
	wantGrow := [][]string{{}, {"backup.example", "mirror.example", "telemetry.example"}, {"backup.example", "cdn.example", "mirror.example", "telemetry.example"}}
	for i, want := range wantGrow {
		if st := res.Steps[i]; st.Phase != Grow || !reflect.DeepEqual(st.Allowed, want) {
			t.Errorf("step %d: %+v, want grow with %v", i+1, st, want)
		}
	}
	if res.Steps[2].Passed != true || res.Steps[0].Passed {
		t.Errorf("steps 1 and 3: %+v %+v", res.Steps[0], res.Steps[2])
	}
	if want := []Failure{{Operation: "install", Why: "needs mirror.example"}, {Operation: "cronjobs/backup", Why: "needs backup.example"}}; !reflect.DeepEqual(res.Steps[0].Failed, want) {
		t.Errorf("step 1 failed %+v, want %+v", res.Steps[0].Failed, want)
	}
	for _, st := range res.Steps[3:] {
		if st.Phase != Shrink {
			t.Errorf("step %d after a passing drill is %s", st.Number, st.Phase)
		}
	}
	// Each entry names a failing drill that allowed every other entry but
	// not it, and every set ran once.
	for _, e := range res.AllowList {
		st := res.Steps[e.Without-1]
		if st.Passed || slices.Contains(st.Allowed, e.Host) || !reflect.DeepEqual(e.Failed, st.Failed) || len(e.Failed) == 0 {
			t.Errorf("%s: without it, step %d %+v", e.Host, e.Without, st)
		}
		for _, other := range res.AllowList {
			if other.Host != e.Host && !slices.Contains(st.Allowed, other.Host) {
				t.Errorf("%s: step %d allowed %v, without %s", e.Host, e.Without, st.Allowed, other.Host)
			}
		}
	}
	// QuickXplain: [backup cdn] fails, [backup cdn mirror] passes, so mirror
	// is needed; then [mirror] fails, and [backup mirror] and [cdn mirror].
	if got, want := []int{res.AllowList[0].Without, res.AllowList[1].Without, res.AllowList[2].Without}, []int{8, 7, 4}; len(res.Steps) != 8 || !reflect.DeepEqual(got, want) {
		t.Errorf("%d steps, evidence %v, want 8 and %v: %+v", len(res.Steps), got, want, res.Steps)
	}
	if p := res.Steps[res.Passing-1]; !p.Passed || !reflect.DeepEqual(p.Allowed, hosts(res.AllowList)) {
		t.Errorf("passing step %+v", p)
	}
	keys := map[string]bool{}
	for _, c := range *calls {
		if keys[key(c)] {
			t.Errorf("drilled %v twice", c)
		}
		keys[key(c)] = true
	}
	if len(seen) != len(res.Steps) || len(*calls) != len(res.Steps) {
		t.Errorf("%d callbacks, %d drills, %d steps", len(seen), len(*calls), len(res.Steps))
	}
}

// A release that passes with nothing allowed needs an empty allow-list.
func TestFindNothingNeeded(t *testing.T) {
	drill, _ := fakeDrill(op{name: "install", lookups: []string{"telemetry.example"}})
	res, err := Find(t.Context(), drill, resolvesExcept(), 25, nil)
	if err != nil || !res.Found || !res.Minimal || len(res.AllowList) != 0 || len(res.Steps) != 1 || res.Passing != 1 {
		t.Errorf("%+v, %v", res, err)
	}
}

// A host that can't be allowed by name is recorded, and a drill that fails
// anyway finds no allow-list.
func TestFindUnallowable(t *testing.T) {
	drill, _ := fakeDrill(op{name: "install", lookups: []string{"metadata", "license.corp.example", "pypi.org"}, needs: []string{"license.corp.example"}})
	res, err := Find(t.Context(), drill, resolvesExcept("license.corp.example"), 25, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []Unallowable{
		{Host: "license.corp.example", Why: "it doesn't resolve from this machine"},
		{Host: "metadata", Why: "a host name needs a domain, such as pypi.org"},
	}
	if res.Found || !reflect.DeepEqual(res.Unallowable, want) || !strings.Contains(res.Reason, "no allow-list of host names makes it pass") {
		t.Errorf("%+v", res)
	}
	// The drill that stops at the license server never reaches pypi.org.
	if len(res.Steps) != 1 {
		t.Errorf("steps %+v", res.Steps)
	}
	// Lookups differ in case only; other findings name hosts too, but only
	// lookups are allowed.
	drill = func(context.Context, []string) (*report.Report, error) {
		return &report.Report{Verdict: report.Failed, Operations: []report.Operation{{Name: "install", Status: report.StatusFailed, Findings: []report.Finding{
			{Kind: report.NetworkLookup, Host: "METADATA"}, {Kind: report.NetworkLookup, Host: "metadata"},
			{Kind: report.MissingImage, Host: "registry.example"},
		}}}}, nil
	}
	res, _ = Find(t.Context(), drill, resolvesExcept(), 25, nil)
	if !reflect.DeepEqual(res.Unallowable, []Unallowable{{Host: "metadata", Why: "a host name needs a domain, such as pypi.org"}}) || len(res.Steps) != 1 {
		t.Errorf("%+v", res)
	}
	// Addresses and ports aren't names.
	drill, _ = fakeDrill(op{name: "install", lookups: []string{"pypi.org:443", "10.0.0.1"}, needs: []string{"10.0.0.1"}})
	res, _ = Find(t.Context(), drill, resolvesExcept(), 25, nil)
	if len(res.Unallowable) != 2 || res.Unallowable[0].Why != "it isn't a host name" || res.Unallowable[1].Why != "it isn't a host name" {
		t.Errorf("unallowable %+v", res.Unallowable)
	}
}

// When a failing operation looked nothing up, an earlier operation's
// tolerated lookup may be why: the search allows every lookup next.
func TestFindFallsBackToEveryLookup(t *testing.T) {
	var calls int
	drill := func(_ context.Context, allowed []string) (*report.Report, error) {
		calls++
		rep := &report.Report{Verdict: report.Passed, Operations: []report.Operation{{Name: "install", Status: report.StatusPassed}, {Name: "cronjobs/report", Status: report.StatusPassed}}}
		if !slices.Contains(allowed, "data.example") {
			// The install tolerated its failed download; the report job
			// then has no data.
			rep.Operations[0].Findings = []report.Finding{{Kind: report.NetworkLookup, Host: "data.example"}}
			rep.Operations[1].Status, rep.Verdict = report.StatusFailed, report.Failed
		}
		rep.Unattributed = []report.Finding{{Kind: report.NetworkLookup, Host: "ntp.example"}}
		return rep, nil
	}
	res, err := Find(t.Context(), drill, resolvesExcept(), 25, nil)
	if err != nil || !res.Found || !reflect.DeepEqual(hosts(res.AllowList), []string{"data.example"}) {
		t.Errorf("%+v, %v", res, err)
	}
	if !reflect.DeepEqual(res.Steps[1].Allowed, []string{"data.example", "ntp.example"}) {
		t.Errorf("step 2 allowed %v, want every lookup", res.Steps[1].Allowed)
	}
}

// A host that nothing looked up in the drill that passed is left out
// without a drill, and a drill checks the list the search narrows to.
func TestFindLeavesOutUnusedHosts(t *testing.T) {
	// The installer tries its mirror, then a fallback.
	drill := func(_ context.Context, allowed []string) (*report.Report, error) {
		rep := &report.Report{Verdict: report.Passed, Operations: []report.Operation{{Name: "install", Status: report.StatusPassed}}}
		looked := map[string]bool{}
		for _, h := range []string{"mirror.example", "fallback.example"} {
			looked[h] = true
			if slices.Contains(allowed, h) {
				break
			}
			rep.Operations[0].Findings = append(rep.Operations[0].Findings, report.Finding{Kind: report.NetworkLookup, Host: h})
		}
		if len(rep.Operations[0].Findings) == 2 {
			rep.Operations[0].Status, rep.Verdict = report.StatusFailed, report.Failed
		}
		// An entry given with --allow-host, which nothing looks up.
		rep.Isolation.AllowedHosts = []report.AllowedHost{{Host: "given.example"}}
		for _, h := range allowed {
			a := report.AllowedHost{Host: h}
			if looked[h] {
				a.LookedUpBy = []report.AllowedLookup{{Workload: "Job fetch", Count: 1}}
			}
			rep.Isolation.AllowedHosts = append(rep.Isolation.AllowedHosts, a)
		}
		return rep, nil
	}
	res, err := Find(t.Context(), drill, resolvesExcept(), 25, nil)
	if err != nil || !res.Found || !res.Minimal || !reflect.DeepEqual(hosts(res.AllowList), []string{"mirror.example"}) || !reflect.DeepEqual(res.Unused, []string{"fallback.example"}) {
		t.Fatalf("%+v, %v", res, err)
	}
	// Nothing, both, then the mirror alone: QuickXplain returns one
	// candidate without a drill, so a drill checks it.
	if len(res.Steps) != 3 || res.Passing != 3 || !reflect.DeepEqual(res.Steps[2].Allowed, []string{"mirror.example"}) || res.Steps[2].Phase != Shrink {
		t.Errorf("steps %+v", res.Steps)
	}
	if res.AllowList[0].Without != 1 {
		t.Errorf("evidence %+v", res.AllowList[0])
	}
}

// A drill that fails where earlier drills showed it should pass leaves the
// smallest list a drill passed with, not known to be minimal.
func TestFindInconsistentDrills(t *testing.T) {
	n := 0
	drill := func(_ context.Context, allowed []string) (*report.Report, error) {
		n++
		rep := &report.Report{Verdict: report.Passed, Operations: []report.Operation{{Name: "install", Status: report.StatusPassed}}}
		if n == 1 { // a flaky failure, with a lookup that didn't cause it
			rep.Verdict, rep.Operations[0].Status = report.Failed, report.StatusFailed
			rep.Operations[0].Findings = []report.Finding{{Kind: report.NetworkLookup, Host: "x.example"}}
		}
		for _, h := range allowed {
			rep.Isolation.AllowedHosts = append(rep.Isolation.AllowedHosts, report.AllowedHost{Host: h})
		}
		return rep, nil
	}
	res, err := Find(t.Context(), drill, resolvesExcept(), 25, nil)
	if err != nil || !res.Found || res.Minimal || res.Passing != 2 || !reflect.DeepEqual(hosts(res.AllowList), []string{"x.example"}) || !strings.HasPrefix(res.Reason, "Drill 1, with the hosts the search narrowed the list to, failed") {
		t.Errorf("%+v, %v", res, err)
	}
	if len(res.Steps) != 2 {
		t.Errorf("steps %+v", res.Steps)
	}
}

func TestFindBudget(t *testing.T) {
	drill, _ := fakeDrill(
		op{name: "install", lookups: []string{"a.example", "b.example", "c.example", "d.example"}, needs: []string{"d.example"}},
	)
	// Out of drills while growing: nothing found.
	res, err := Find(t.Context(), drill, resolvesExcept(), 1, nil)
	if err != nil || res.Found || !strings.Contains(res.Reason, "ran out after 1 drill before a drill passed") || len(res.Steps) != 1 {
		t.Errorf("%+v, %v", res, err)
	}
	// Out of drills while shrinking: a passing list, maybe not the smallest.
	res, err = Find(t.Context(), drill, resolvesExcept(), 4, nil)
	if err != nil || !res.Found || res.Minimal || !strings.Contains(res.Reason, "may not be minimal") || len(res.Steps) != 4 {
		t.Errorf("%+v, %v", res, err)
	}
	if p := res.Steps[res.Passing-1]; !p.Passed || !reflect.DeepEqual(p.Allowed, hosts(res.AllowList)) {
		t.Errorf("the allow-list %v didn't pass: %+v", hosts(res.AllowList), p)
	}
	// With one more, the smallest list that passed: only d is shown needed,
	// by [a b], the fewest hosts allowed without it.
	res, err = Find(t.Context(), drill, resolvesExcept(), 5, nil)
	if err != nil || !res.Found || res.Minimal || res.Passing != 5 || !reflect.DeepEqual(hosts(res.AllowList), []string{"a.example", "b.example", "d.example"}) {
		t.Errorf("%+v, %v", res, err)
	}
	if e := res.AllowList; e[0].Without != 0 || e[1].Without != 0 || e[2].Without != 3 {
		t.Errorf("evidence %+v", e)
	}
}

func TestFindStopsWhenADrillCantRun(t *testing.T) {
	boom := func(context.Context, []string) (*report.Report, error) { return nil, errors.New("docker is down") }
	if _, err := Find(t.Context(), boom, resolvesExcept(), 25, nil); err == nil || err.Error() != "drill 1 couldn't run: docker is down" {
		t.Errorf("got %v", err)
	}
	errored := func(context.Context, []string) (*report.Report, error) {
		return &report.Report{Verdict: report.Errored, Error: "isolation failed"}, nil
	}
	res, err := Find(t.Context(), errored, resolvesExcept(), 25, nil)
	if err == nil || err.Error() != "drill 1 couldn't run: isolation failed" || len(res.Steps) != 0 {
		t.Errorf("got %+v, %v", res, err)
	}
	// A drill that can't run while shrinking stops the search too.
	n := 0
	late := func(_ context.Context, allowed []string) (*report.Report, error) {
		n++
		if n == 3 {
			return nil, errors.New("disk full")
		}
		return fakeReport(allowed, "a.example", "b.example"), nil
	}
	if _, err := Find(t.Context(), late, resolvesExcept(), 25, nil); err == nil || err.Error() != "drill 3 couldn't run: disk full" {
		t.Errorf("got %v", err)
	}
}

// fakeReport passes when every needed host is allowed, and otherwise looks
// up all of them in one failing operation.
func fakeReport(allowed []string, needed ...string) *report.Report {
	rep := &report.Report{Verdict: report.Passed, Operations: []report.Operation{{Name: "install", Status: report.StatusPassed}}}
	for _, h := range needed {
		if !slices.Contains(allowed, h) {
			rep.Verdict, rep.Operations[0].Status = report.Failed, report.StatusFailed
		}
		rep.Operations[0].Findings = append(rep.Operations[0].Findings, report.Finding{Kind: report.NetworkLookup, Host: h})
	}
	return rep
}

// When the drill passes exactly when a set of hosts is allowed, the search
// finds that set among every host looked up, whatever it is.
func TestFindRecoversTheNeededSet(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for range 300 {
		var all []string
		for i := range 1 + rng.IntN(9) {
			all = append(all, string(rune('a'+i))+".example")
		}
		var needed []string
		for _, h := range all {
			if rng.IntN(3) == 0 {
				needed = append(needed, h)
			}
		}
		drill := func(_ context.Context, allowed []string) (*report.Report, error) {
			rep := fakeReport(allowed, needed...)
			for _, h := range all { // every host is looked up
				rep.Operations[0].Findings = append(rep.Operations[0].Findings, report.Finding{Kind: report.NetworkLookup, Host: h})
			}
			return rep, nil
		}
		res, err := Find(t.Context(), drill, resolvesExcept(), 200, nil)
		if err != nil || !res.Found || !res.Minimal {
			t.Fatalf("all %v, needed %v: %+v, %v", all, needed, res, err)
		}
		if got := hosts(res.AllowList); !slices.Equal(got, needed) {
			t.Fatalf("all %v, needed %v: found %v", all, needed, got)
		}
		if max := 2 + 3*len(all); len(res.Steps) > max {
			t.Errorf("all %v, needed %v: %d drills, more than %d", all, needed, len(res.Steps), max)
		}
	}
}

func TestSmallestPassing(t *testing.T) {
	s := &search{steps: []Step{
		{Number: 1, Allowed: []string{}},
		{Number: 2, Allowed: []string{"a", "b", "c"}, Passed: true},
		{Number: 3, Allowed: []string{"a"}},
		{Number: 4, Allowed: []string{"a", "b"}, Passed: true},
		{Number: 5, Allowed: []string{"b", "c"}, Passed: true},
	}}
	if got := s.smallestPassing(); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("got %v, want the first of the smallest", got)
	}
}

func TestWithout(t *testing.T) {
	s := &search{steps: []Step{
		{Number: 1, Allowed: []string{}},                       // lacks b
		{Number: 2, Allowed: []string{"a", "b", "x"}},          // has a
		{Number: 3, Allowed: []string{"b", "x", "y"}},          // evidence
		{Number: 4, Allowed: []string{"b", "c"}, Passed: true}, // passed
		{Number: 5, Allowed: []string{"b", "x"}},               // the fewest
		{Number: 6, Allowed: []string{"b", "y"}},               // as few, later
	}}
	if st, ok := s.without([]string{"a", "b"}, "a"); !ok || st.Number != 5 {
		t.Errorf("got step %d, %v; want 5", st.Number, ok)
	}
	if st, ok := s.without([]string{"a", "b"}, "b"); ok {
		t.Errorf("got step %d for b", st.Number)
	}
	// A list of one: any failing step without it.
	if st, ok := s.without([]string{"c"}, "c"); !ok || st.Number != 1 {
		t.Errorf("got step %d, %v; want 1", st.Number, ok)
	}
}
