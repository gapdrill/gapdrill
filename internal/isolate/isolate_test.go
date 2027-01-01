// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package isolate

import (
	"errors"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
)

func needs(culprit []int, calls *[][]int) func([]int) (bool, error) {
	return func(s []int) (bool, error) {
		*calls = append(*calls, slices.Clone(s))
		for _, c := range culprit {
			if !slices.Contains(s, c) {
				return false, nil
			}
		}
		return true, nil
	}
}

func TestMinimal(t *testing.T) {
	items := make([]int, 40)
	for i := range items {
		items[i] = i
	}
	// Each culprit with the tests QuickXplain takes to find it among 40:
	// O(k·log(n/k)), where ddmin takes 34 for {3, 31} and 54 for {2, 5, 39},
	// even when it remembers the sets it has tested.
	for _, tt := range []struct {
		culprit []int
		most    int
	}{{[]int{7}, 7}, {[]int{3, 31}, 15}, {[]int{2, 5, 39}, 20}, {[]int{0, 1, 2, 3}, 10}} {
		var calls [][]int
		got, err := Minimal(items, needs(tt.culprit, &calls))
		if err != nil || !reflect.DeepEqual(got, tt.culprit) {
			t.Errorf("found %v, %v; want %v", got, err, tt.culprit)
		}
		if len(calls) > tt.most {
			t.Errorf("%v took %d tests, not %d", tt.culprit, len(calls), tt.most)
		}
		// Neither all the items nor none are tested: the caller knows.
		for _, c := range calls {
			if len(c) == 0 || len(c) == len(items) {
				t.Errorf("%v: tested %v", tt.culprit, c)
			}
		}
	}
	var calls [][]int
	if got, err := Minimal([]int{5}, needs([]int{5}, &calls)); err != nil || !reflect.DeepEqual(got, []int{5}) || len(calls) != 0 {
		t.Errorf("one item: %v, %v after %v", got, err, calls)
	}
	if got, err := Minimal(nil, needs(nil, &calls)); err != nil || got != nil || len(calls) != 0 {
		t.Errorf("no items: %v, %v after %v", got, err, calls)
	}
}

// Any monotone property: the result holds and is 1-minimal.
func TestMinimalIsMinimal(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	for range 500 {
		items := make([]int, 2+rng.IntN(12))
		for i := range items {
			items[i] = i
		}
		// The property holds when it includes one of a few culprits.
		var culprits [][]int
		for range 1 + rng.IntN(3) {
			var c []int
			for _, i := range items {
				if rng.IntN(3) == 0 {
					c = append(c, i)
				}
			}
			if len(c) == 0 {
				c = []int{items[rng.IntN(len(items))]}
			}
			culprits = append(culprits, c)
		}
		holds := func(s []int) bool {
			return slices.ContainsFunc(culprits, func(c []int) bool {
				return !slices.ContainsFunc(c, func(i int) bool { return !slices.Contains(s, i) })
			})
		}
		got, err := Minimal(items, func(s []int) (bool, error) { return holds(s), nil })
		if err != nil || !holds(got) {
			t.Fatalf("culprits %v: %v, %v doesn't hold", culprits, got, err)
		}
		for i := range got {
			if holds(slices.Delete(slices.Clone(got), i, i+1)) {
				t.Fatalf("culprits %v: %v isn't 1-minimal", culprits, got)
			}
		}
		if !slices.IsSorted(got) {
			t.Fatalf("%v lost the items' order", got)
		}
	}
}

func TestMinimalStopsAtAnError(t *testing.T) {
	items := []int{0, 1, 2, 3, 4, 5, 6, 7}
	boom := errors.New("boom")
	for n := 1; n <= 5; n++ {
		calls := 0
		got, err := Minimal(items, func(s []int) (bool, error) {
			if calls++; calls == n {
				return false, boom
			}
			return slices.Contains(s, 6) && slices.Contains(s, 1), nil
		})
		if !errors.Is(err, boom) || got != nil || calls != n {
			t.Errorf("error on test %d: %v, %v after %d tests", n, got, err, calls)
		}
	}
}
