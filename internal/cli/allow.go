// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"fmt"
	"strings"

	"github.com/gapdrill/gapdrill/internal/lockdown"
)

// allowList reads --allow-host values, each one entry or several separated
// by commas, and returns the entries in the form reports record them, in
// order and without duplicates.
func allowList(values []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, v := range values {
		for _, entry := range strings.Split(v, ",") {
			a, err := lockdown.ParseAllowance(entry)
			if err != nil {
				return nil, fmt.Errorf("--allow-host: %w", err)
			}
			if s := a.String(); !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out, nil
}
