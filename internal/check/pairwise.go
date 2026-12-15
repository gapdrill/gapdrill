// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package check

import (
	"math/rand/v2"
	"slices"
	"sort"
	"strconv"
	"strings"

	"sigs.k8s.io/yaml"
)

// Pairwise returns rows of n boolean switches such that every pair of
// switches takes every combination of values (true/true, true/false,
// false/true and false/false) in at least one row: a strength-2 covering
// array. The same n gives the same rows.
func Pairwise(n int) [][]bool {
	if n == 1 {
		return [][]bool{{true}, {false}}
	}
	return Cover(n, nil, nil)
}

// Value is one switch's value in a row, the switch counted from 0.
type Value struct {
	Switch int
	On     bool
}

// pair is two switches' values, I < J.
type pair struct {
	i, j int
	a, b bool
}

// Cover returns rows of n boolean switches that, with the rows in done,
// contain every pair of values of two switches, except a pair that is itself
// a forbidden combination. No row it returns contains all the values of a
// forbidden combination, of any size.
//
// It's built greedily, one row at a time, in the spirit of AETG (Cohen,
// Dalal, Fredman and Patton, IEEE TSE 23(7), 1997): each candidate row starts
// from an uncovered pair and takes, switch by switch in a random order, the
// value that covers more new pairs without completing a forbidden
// combination, and the best of 32 candidates is kept. Avoiding forbidden
// combinations while choosing rows follows the constrained greedy
// construction of Cohen, Dwyer and Shi (IEEE TSE 34(5), 2008). It stops early
// if no candidate covers a new pair, which only constraints can cause. The
// same arguments give the same rows.
func Cover(n int, done [][]bool, forbidden [][]Value) [][]bool {
	if n < 2 {
		return nil
	}
	bit := func(a, b bool) uint8 {
		k := 0
		if a {
			k |= 2
		}
		if b {
			k |= 1
		}
		return 1 << k
	}
	// uncovered[i][j] holds a bit per value combination of switches i < j.
	uncovered := make([][]uint8, n)
	left := 0
	for i := range n {
		uncovered[i] = make([]uint8, n)
		for j := i + 1; j < n; j++ {
			uncovered[i][j] = 0b1111
			left += 4
		}
	}
	mark := func(i, j int, a, b bool) {
		if i > j {
			i, j, a, b = j, i, b, a
		}
		if i != j && uncovered[i][j]&bit(a, b) != 0 {
			uncovered[i][j] &^= bit(a, b)
			left--
		}
	}
	for _, row := range done {
		for i := range n {
			for j := i + 1; j < n; j++ {
				mark(i, j, row[i], row[j])
			}
		}
	}
	// byValue lists the forbidden combinations each value takes part in.
	byValue := map[Value][][]Value{}
	for _, f := range forbidden {
		if len(f) == 2 {
			mark(f[0].Switch, f[1].Switch, f[0].On, f[1].On)
		}
		for _, v := range f {
			byValue[v] = append(byValue[v], f)
		}
	}
	// allowed reports whether switch i can take v without completing a
	// forbidden combination with the switches already set.
	allowed := func(row, set []bool, i int, v bool) bool {
		for _, f := range byValue[Value{i, v}] {
			complete := true
			for _, w := range f {
				if w.Switch != i && (!set[w.Switch] || row[w.Switch] != w.On) {
					complete = false
					break
				}
			}
			if complete {
				return false
			}
		}
		return true
	}
	gain := func(row, set []bool, i int, v bool) int {
		g := 0
		for j := range n {
			if j == i || !set[j] {
				continue
			}
			a, b, x, y := i, j, v, row[j]
			if a > b {
				a, b, x, y = b, a, y, x
			}
			if uncovered[a][b]&bit(x, y) != 0 {
				g++
			}
		}
		return g
	}
	rng := rand.New(rand.NewPCG(uint64(n), 0x9e3779b97f4a7c15)) //nolint:gosec // reproducible, not secret
	var rows [][]bool
	for left > 0 {
		var open []pair
		for i := range n {
			for j := i + 1; j < n; j++ {
				for _, ab := range [4][2]bool{{false, false}, {false, true}, {true, false}, {true, true}} {
					if uncovered[i][j]&bit(ab[0], ab[1]) != 0 {
						open = append(open, pair{i, j, ab[0], ab[1]})
					}
				}
			}
		}
		var best []bool
		bestGain := 0
		for range 32 {
			p := open[rng.IntN(len(open))]
			row, set := make([]bool, n), make([]bool, n)
			row[p.i], set[p.i] = p.a, true
			if !allowed(row, set, p.j, p.b) {
				continue
			}
			row[p.j], set[p.j] = p.b, true
			total, ok := 1, true
			for _, i := range rng.Perm(n) {
				if set[i] {
					continue
				}
				gt, gf := -1, -1
				if allowed(row, set, i, true) {
					gt = gain(row, set, i, true)
				}
				if allowed(row, set, i, false) {
					gf = gain(row, set, i, false)
				}
				if gt < 0 && gf < 0 {
					ok = false
					break
				}
				v := gt > gf || (gt == gf && rng.IntN(2) == 0)
				row[i], set[i] = v, true
				total += max(gt, gf)
			}
			if ok && total > bestGain {
				best, bestGain = row, total
			}
		}
		if best == nil {
			break
		}
		for i := range n {
			for j := i + 1; j < n; j++ {
				mark(i, j, best[i], best[j])
			}
		}
		rows = append(rows, best)
	}
	return rows
}

// Isolate narrows items, for which fails is true, to a minimal subset for
// which it's still true: without any one of its items, fails is false. It's
// QuickXplain (Junker, "QuickXplain: Preferred Explanations and Relaxations
// for Over-Constrained Problems", AAAI 2004), which finds a conflict of k
// items among n in O(k·log(n/k)) tests; ddmin (Zeller and Hildebrandt, IEEE
// TSE 28(2), 2002) can take quadratically many. It assumes fails stays true
// as items are added and is false for no items. Items keep their order.
func Isolate[T any](items []T, fails func([]T) bool) []T {
	// qx returns the items of candidates that, with background, fail; added
	// says whether background grew since it last failed to fail.
	var qx func(background []T, added bool, candidates []T) []T
	qx = func(background []T, added bool, candidates []T) []T {
		if added && fails(background) {
			return nil
		}
		if len(candidates) == 1 {
			return slices.Clone(candidates)
		}
		c1, c2 := candidates[:len(candidates)/2], candidates[len(candidates)/2:]
		d2 := qx(slices.Concat(background, c1), true, c2)
		d1 := qx(slices.Concat(background, d2), len(d2) > 0, c1)
		return slices.Concat(d1, d2)
	}
	if len(items) == 0 {
		return nil
	}
	return qx(nil, false, items)
}

// Switch is a chart feature switch and its default value.
type Switch struct {
	Path    string
	Default bool
}

// Switches returns a chart's feature switches, sorted by path: boolean values
// named "enabled", or ending in "Enabled", and the conditions of the chart's
// dependencies. A condition with no value in values.yaml defaults to true,
// since Helm then leaves the dependency enabled. Keys that --set can't
// address plainly (with dots, brackets or commas) and values inside lists are
// left out.
func Switches(valuesYAML []byte, conditions []string) ([]Switch, error) {
	var values map[string]any
	if err := yaml.Unmarshal(valuesYAML, &values); err != nil {
		return nil, err
	}
	found := map[string]bool{}
	var walk func(prefix string, m map[string]any)
	walk = func(prefix string, m map[string]any) {
		for k, v := range m {
			if strings.ContainsAny(k, ".[],=\\ ") {
				continue
			}
			path := k
			if prefix != "" {
				path = prefix + "." + k
			}
			switch t := v.(type) {
			case map[string]any:
				walk(path, t)
			case bool:
				if k == "enabled" || strings.HasSuffix(k, "Enabled") {
					found[path] = t
				}
			}
		}
	}
	walk("", values)
	for _, c := range conditions {
		// A condition may list several paths; Helm uses the first that exists.
		for _, path := range strings.Split(c, ",") {
			if path = strings.TrimSpace(path); path == "" || strings.ContainsAny(path, "[]=\\ ") {
				continue
			}
			if _, ok := found[path]; !ok {
				found[path] = boolAt(values, path, true)
			}
		}
	}
	out := make([]Switch, 0, len(found))
	for path, def := range found {
		out = append(out, Switch{Path: path, Default: def})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// boolAt returns the boolean at a dotted path in values, or def.
func boolAt(values map[string]any, path string, def bool) bool {
	var cur any = values
	for _, k := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return def
		}
		cur = m[k]
	}
	if b, ok := cur.(bool); ok {
		return b
	}
	return def
}

// Setting is one switch's value in a configuration.
type Setting struct {
	Switch string
	Value  bool
}

func (s Setting) String() string { return s.Switch + "=" + strconv.FormatBool(s.Value) }
