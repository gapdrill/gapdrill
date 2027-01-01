// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package check

import (
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPairwiseCoversEveryPair(t *testing.T) {
	for _, n := range append([]int{1, 2, 3, 4, 5, 8, 13, 21, 34, 40}, 100) {
		rows := Pairwise(n)
		for i := 0; i < n; i++ {
			for j := i + 1; j < n; j++ {
				seen := map[[2]bool]bool{}
				for _, r := range rows {
					seen[[2]bool{r[i], r[j]}] = true
				}
				if len(seen) != 4 {
					t.Fatalf("n=%d: switches %d and %d take only %v in %d rows", n, i, j, seen, len(rows))
				}
			}
		}
		// A covering array of binary switches needs about log2(n) rows, plus
		// a few; exhaustive testing would need 2^n.
		if limit := 6 + 2*bitsLen(n); n > 1 && len(rows) > limit {
			t.Errorf("n=%d: %d rows, want at most %d", n, len(rows), limit)
		}
		if !reflect.DeepEqual(rows, Pairwise(n)) {
			t.Errorf("n=%d: the rows aren't reproducible", n)
		}
	}
	if rows := Pairwise(1); len(rows) != 2 {
		t.Errorf("one switch needs both values: %v", rows)
	}
}

func bitsLen(n int) int {
	b := 0
	for ; n > 0; n >>= 1 {
		b++
	}
	return b
}

func TestSwitches(t *testing.T) {
	values := []byte(`
replicaCount: 2
metrics:
  enabled: false
  serviceMonitor:
    enabled: true
ingress:
  enabled: false
  tls: true
tracingEnabled: true
debug: false
"dotted.key":
  enabled: true
sidecars:
  - name: a
    enabled: true
redis:
  auth:
    enabled: true
postgresql:
  enabled: false
`)
	got, err := Switches(values, []string{"redis.enabled", "postgresql.enabled,global.postgresql.enabled", "bad[0].enabled"})
	// A condition with no value defaults to true: Helm enables the dependency.
	want := []Switch{
		{"global.postgresql.enabled", true}, {"ingress.enabled", false}, {"metrics.enabled", false},
		{"metrics.serviceMonitor.enabled", true}, {"postgresql.enabled", false}, {"redis.auth.enabled", true},
		{"redis.enabled", true}, {"tracingEnabled", true},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, %v\nwant %v", got, err, want)
	}
}

// fakeRender renders a fake chart: base always; x with a.enabled and
// b.enabled together; y with d.enabled=false. c.enabled=true doesn't render
// at all, a.enabled=true doesn't with d.enabled=false, and b.enabled=true
// doesn't with both d.enabled=false and e.enabled=false.
func fakeRender(calls *atomic.Int32) func(map[string]string) (*rendering, error) {
	return func(o map[string]string) (*rendering, error) {
		calls.Add(1)
		switch {
		case o["c.enabled"] == "true":
			return nil, errors.New("c needs a host")
		case o["a.enabled"] == "true" && o["d.enabled"] == "false":
			return nil, errors.New("a needs d")
		case o["b.enabled"] == "true" && o["d.enabled"] == "false" && o["e.enabled"] == "false":
			return nil, errors.New("b needs d or e")
		}
		r := &rendering{images: map[string][]string{"base": {"Deployment base"}}, workloads: []string{"base"}}
		if o["a.enabled"] == "true" && o["b.enabled"] == "true" {
			r.images["x"] = []string{"Deployment x"}
		}
		if o["d.enabled"] == "false" {
			r.images["y"] = []string{"Deployment y"}
		}
		return r, nil
	}
}

func TestCoverage(t *testing.T) {
	switches := []Switch{{"a.enabled", false}, {"b.enabled", false}, {"c.enabled", false}, {"d.enabled", true}, {"e.enabled", true}}
	var calls atomic.Int32
	render := fakeRender(&calls)
	defaults, _ := render(nil)
	kept := 0
	cov := coverage(switches, defaults, render, func(*rendering) { kept++ })

	if len(cov.Excluded) != 1 || cov.Excluded[0].Setting != "c.enabled=true" || cov.Excluded[0].Error != "c needs a host" {
		t.Errorf("excluded: %+v", cov.Excluded)
	}
	// Delta debugging narrows each failing configuration to its conflict.
	wantConflicts := map[string]string{
		"a.enabled=true d.enabled=false":                 "a needs d",
		"b.enabled=true d.enabled=false e.enabled=false": "b needs d or e",
	}
	if len(cov.Conflicts) != len(wantConflicts) {
		t.Errorf("conflicts: %+v", cov.Conflicts)
	}
	for _, c := range cov.Conflicts {
		if want, ok := wantConflicts[strings.Join(c.Settings, " ")]; !ok || c.Error != want {
			t.Errorf("conflict %+v", c)
		}
	}
	// Every pair of the four switches that render, but the one that
	// conflicts, renders; the 3-way conflict rules out no pair.
	if cov.Pairs != 24 || cov.Covered != 23 {
		t.Errorf("%d of %d pairs rendered, want 23 of 24", cov.Covered, cov.Pairs)
	}
	rendered := 0
	for i, cfg := range cov.Configurations {
		if cfg.Error == "" {
			rendered++
		}
		if cfg.Kind != "pairwise" {
			continue
		}
		if _, ok := cfg.Settings["c.enabled"]; ok || len(cfg.Settings) != 4 {
			t.Errorf("configuration %d: %+v", i+1, cfg)
		}
	}
	if kept != rendered {
		t.Errorf("kept %d renderings of %d configurations that rendered", kept, rendered)
	}
	// Each conflict fails at most one configuration: the ones after avoid it.
	if failed := len(cov.Configurations) - rendered - len(cov.Excluded); failed > len(cov.Conflicts) {
		t.Errorf("%d pairwise configurations failed for %d conflicts", failed, len(cov.Conflicts))
	}
	// Each configuration that didn't render names its conflict.
	for i, cfg := range cov.Configurations {
		if cfg.Kind != "pairwise" || cfg.Error == "" {
			continue
		}
		if cfg.Conflict == 0 || cfg.Error != cov.Conflicts[cfg.Conflict-1].Error {
			t.Errorf("configuration %d: conflict %d, error %q", i+1, cfg.Conflict, cfg.Error)
		}
	}

	if len(cov.Dependent) != 2 {
		t.Fatalf("dependent: %+v", cov.Dependent)
	}
	defaultOf := map[string]bool{}
	for _, sw := range switches {
		defaultOf[sw.Path] = sw.Default
	}
	for _, dep := range cov.Dependent {
		// The example is the first configuration that renders the image,
		// less the switches it leaves at their defaults.
		first := cov.Configurations[dep.Configurations[0]-1]
		var want []string
		for _, sw := range switches {
			if v, ok := first.Settings[sw.Path]; ok && v != defaultOf[sw.Path] {
				want = append(want, Setting{sw.Path, v}.String())
			}
		}
		if !reflect.DeepEqual(dep.Example, want) {
			t.Errorf("%s: example %v, want %v", dep.Image, dep.Example, want)
		}
		for _, i := range dep.Configurations {
			if !slices.Contains(cov.Configurations[i-1].Images, dep.Image) {
				t.Errorf("%s: configuration %d doesn't render it", dep.Image, i)
			}
		}
	}
	if x := cov.Dependent[0]; x.Image != "x" || len(x.Needs) != 0 {
		t.Errorf("x needs a combination: %+v", x)
	}
	if y := cov.Dependent[1]; y.Image != "y" || !reflect.DeepEqual(y.Needs, []string{"d.enabled=false"}) {
		t.Errorf("y comes with d.enabled=false: %+v", y)
	}
	t.Logf("%d configurations, %d renders in all", len(cov.Configurations), calls.Load())
}

// With one switch there are no pairs: flipping it on its own is enough.
func TestCoverageOneSwitch(t *testing.T) {
	var calls atomic.Int32
	render := fakeRender(&calls)
	defaults, _ := render(nil)
	cov := coverage([]Switch{{"a.enabled", false}}, defaults, render, func(*rendering) {})
	if len(cov.Configurations) != 1 || cov.Configurations[0].Kind != "single" || cov.Pairs != 0 {
		t.Errorf("coverage: %+v", cov)
	}
}

func TestCoverWithDoneAndForbidden(t *testing.T) {
	const n = 12
	done := [][]bool{make([]bool, n)} // all false
	forbidden := [][]Value{
		{{0, true}, {1, true}},
		{{2, true}, {3, false}, {4, true}},
	}
	rows := Cover(n, done, forbidden)
	for _, row := range rows {
		for _, f := range forbidden {
			all := true
			for _, v := range f {
				all = all && row[v.Switch] == v.On
			}
			if all {
				t.Errorf("row %v has the forbidden %v", row, f)
			}
		}
	}
	// Every pair but the forbidden one occurs in done or the rows.
	all := append(slices.Clone(done), rows...)
	for i := range n {
		for j := i + 1; j < n; j++ {
			for _, ab := range [][2]bool{{false, false}, {false, true}, {true, false}, {true, true}} {
				if i == 0 && j == 1 && ab == [2]bool{true, true} {
					continue
				}
				if !slices.ContainsFunc(all, func(r []bool) bool { return r[i] == ab[0] && r[j] == ab[1] }) {
					t.Errorf("pair %d=%v %d=%v isn't covered", i, ab[0], j, ab[1])
				}
			}
		}
	}
	// A row already rendered isn't repeated.
	for _, row := range rows {
		if !slices.Contains(row, true) {
			t.Errorf("Cover repeated the done row")
		}
	}
	if !reflect.DeepEqual(rows, Cover(n, done, forbidden)) {
		t.Error("Cover isn't reproducible")
	}
}

func TestIsolate(t *testing.T) {
	items := make([]int, 40)
	for i := range items {
		items[i] = i
	}
	// Each culprit with the tests QuickXplain takes to find it among 40:
	// O(k·log(n/k)), where ddmin takes 34 for {3, 31} and 54 for {2, 5, 39},
	// even when it remembers the sets it has tested.
	for culprit, most := range map[string]int{"7": 7, "3 31": 15, "2 5 39": 20, "0 1 2 3": 10} {
		culprit := ints(culprit)
		calls := 0
		fails := func(s []int) bool {
			calls++
			for _, c := range culprit {
				if !slices.Contains(s, c) {
					return false
				}
			}
			return true
		}
		if got := Isolate(items, fails); !reflect.DeepEqual(got, culprit) {
			t.Errorf("Isolate found %v, want %v", got, culprit)
		}
		if calls > most {
			t.Errorf("%v took %d tests, not %d", culprit, calls, most)
		}
	}
	// Either of two culprits will do, but the result must be minimal.
	fails := func(s []int) bool {
		return (slices.Contains(s, 4) && slices.Contains(s, 9)) || (slices.Contains(s, 20) && slices.Contains(s, 30))
	}
	got := Isolate(items, fails)
	for i := range got {
		if fails(slices.Delete(slices.Clone(got), i, i+1)) {
			t.Errorf("%v isn't 1-minimal", got)
		}
	}
}

func ints(s string) []int {
	var out []int
	for _, f := range strings.Fields(s) {
		n, err := strconv.Atoi(f)
		if err != nil {
			panic(err)
		}
		out = append(out, n)
	}
	return out
}

// A configuration that fails once and then renders isn't a conflict: there's
// nothing to avoid, and the pairs only it had stay uncovered.
func TestCoverageFlakyRender(t *testing.T) {
	switches := []Switch{{"a.enabled", false}, {"b.enabled", false}, {"e.enabled", true}}
	var calls atomic.Int32
	inner := fakeRender(&calls)
	var failed atomic.Bool
	// All three flipped, the one row the default and single configurations
	// leave to cover, fails the first time.
	render := func(o map[string]string) (*rendering, error) {
		if len(o) == 3 && o["a.enabled"] == "true" && o["b.enabled"] == "true" && o["e.enabled"] == "false" && failed.CompareAndSwap(false, true) {
			return nil, errors.New("helm timed out")
		}
		return inner(o)
	}
	defaults, _ := render(nil)
	cov := coverage(switches, defaults, render, func(*rendering) {})
	if len(cov.Conflicts) != 0 || !failed.Load() || cov.Covered >= cov.Pairs {
		t.Errorf("conflicts %+v, %d of %d pairs", cov.Conflicts, cov.Covered, cov.Pairs)
	}
}
