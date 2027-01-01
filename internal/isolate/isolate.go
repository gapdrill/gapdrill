// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

// Package isolate narrows a set of items to a minimal subset with a
// property, when each test of the property is expensive: rendering a chart,
// or running a drill.
package isolate

import "slices"

// Minimal narrows items, for which holds is true, to a minimal subset for
// which it's still true: without any one of its items, holds is false. It's
// QuickXplain (U. Junker, QuickXplain: Preferred Explanations and
// Relaxations for Over-Constrained Problems, AAAI 2004), which finds k items
// among n in O(k·log(n/k)) tests, where ddmin (A. Zeller and R. Hildebrandt,
// IEEE TSE 28(2), 2002) can take quadratically many. It assumes holds stays
// true as items are added and is false for no items, so it never tests
// either all of items or none. Items keep their order.
//
// It stops at the first error holds returns, and returns it.
func Minimal[T any](items []T, holds func([]T) (bool, error)) ([]T, error) {
	// qx returns the items of candidates that, with background, hold; added
	// says whether background grew since holds was last false for it.
	var qx func(background []T, added bool, candidates []T) ([]T, error)
	qx = func(background []T, added bool, candidates []T) ([]T, error) {
		if added {
			ok, err := holds(background)
			if err != nil || ok {
				return nil, err
			}
		}
		if len(candidates) == 1 {
			return slices.Clone(candidates), nil
		}
		c1, c2 := candidates[:len(candidates)/2], candidates[len(candidates)/2:]
		d2, err := qx(slices.Concat(background, c1), true, c2)
		if err != nil {
			return nil, err
		}
		d1, err := qx(slices.Concat(background, d2), len(d2) > 0, c1)
		if err != nil {
			return nil, err
		}
		return slices.Concat(d1, d2), nil
	}
	if len(items) == 0 {
		return nil, nil
	}
	return qx(nil, false, items)
}
