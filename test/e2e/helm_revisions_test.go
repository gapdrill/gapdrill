// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"testing"

	"github.com/gapdrill/gapdrill/internal/report"
)

func TestNativeHelmUpgradeAndRollback(t *testing.T) {
	r, code, _ := drill(t, "gapdrill-upgrade.yaml")
	if code != 1 || r.Verdict != report.Failed || !r.Isolation.Verified || r.Isolation.Learn {
		t.Fatalf("want one failed offline upgrade, got exit %d and report %+v", code, r)
	}
	for _, name := range []string{"install", "restore-working-release", "check-restored-service", "upgrade-shipped-image"} {
		if op := operation(t, r, name); op.Status != report.StatusPassed {
			t.Fatalf("%s should pass: %+v", name, op)
		}
	}
	up := operation(t, r, "upgrade-missing-image")
	if up.Type != "helmUpgrade" || up.Status != report.StatusFailed || !hasFinding(up, report.MissingImage, func(f report.Finding) bool {
		return f.Image == "docker.io/library/busybox:1.37.0"
	}) {
		t.Errorf("want the missing web image attributed to the upgrade: %+v", up)
	}
	if got := operation(t, r, "restore-working-release").Type; got != "helmRollback" {
		t.Errorf("rollback operation type = %s", got)
	}
}
