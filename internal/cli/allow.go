// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/gapdrill/gapdrill/internal/lockdown"
)

// allowList reads --allow-host values, each one entry or several separated
// by commas, and returns the entries in the form reports record them, in
// order and without duplicates. A value @FILE reads the entries from a
// file, such as the allow-list.txt that --find-allow-list writes: one or
// more per line, with # starting a comment.
func allowList(values []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	add := func(entries, where string) error {
		for _, entry := range strings.Split(entries, ",") {
			a, err := lockdown.ParseAllowance(entry)
			if err != nil {
				return fmt.Errorf("--allow-host%s: %w", where, err)
			}
			if s := a.String(); !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
		return nil
	}
	for _, v := range values {
		path, ok := strings.CutPrefix(v, "@")
		if !ok {
			if err := add(v, ""); err != nil {
				return nil, err
			}
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("--allow-host: %w", err)
		}
		for i, line := range strings.Split(string(data), "\n") {
			line, _, _ = strings.Cut(line, "#")
			if line = strings.TrimSpace(line); line == "" {
				continue
			}
			if err := add(line, fmt.Sprintf(" %s, line %d", v, i+1)); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}
