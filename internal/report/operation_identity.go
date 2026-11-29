// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"fmt"
	"strings"
)

// CheckOperationIdentities checks the names and types used by operation gates.
func (r *Report) CheckOperationIdentities() error {
	for i, op := range r.Operations {
		if strings.TrimSpace(op.Name) == "" || strings.TrimSpace(op.Type) == "" {
			return fmt.Errorf("operations[%d] needs a name and type", i)
		}
	}
	return nil
}
