// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/gapdrill/gapdrill/internal/report"
)

func TestSummaryDescribesWhatRan(t *testing.T) {
	for _, tc := range []struct {
		name, label, detail string
		learn               bool
		verdict             report.Verdict
		status              report.Status
	}{
		{"strict pass", "✓ Passed", "the operation passed.", false, report.Passed, report.StatusPassed},
		{"strict failure", "✗ Failed", "1 of 1 operation failed.", false, report.Failed, report.StatusFailed},
		{"learn pass", "Learn run · ✓ Passed", "the operation passed. Nodes could pull images from upstream registries.", true, report.Passed, report.StatusPassed},
		{"learn failure", "Learn run · ✗ Failed", "1 of 1 operation failed. Nodes could pull images from upstream registries.", true, report.Failed, report.StatusFailed},
		{"strict skip", "No operations ran", "Offline behavior was not exercised. 1 skipped.", false, report.Passed, report.StatusSkipped},
		{"learn skip", "Learn run · No operations ran", "Offline behavior was not exercised. Nodes could pull images from upstream registries. 1 skipped.", true, report.Passed, report.StatusSkipped},
		{"setup error", "⚠ The drill couldn't run", "cluster unavailable", true, report.Errored, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &report.Report{Verdict: tc.verdict, Error: "cluster unavailable", Isolation: report.Isolation{Learn: tc.learn}}
			if tc.status != "" {
				r.Operations = []report.Operation{{Name: "chart-tests", Type: "helmTest", Status: tc.status}}
			}
			var stdout bytes.Buffer
			newProgress(io.Discard, false).summary(&stdout, r, nil)
			if !strings.HasPrefix(stdout.String(), "\n"+tc.label+": "+tc.detail+"\n") {
				t.Errorf("CLI summary: %q", stdout.String())
			}
			if !strings.Contains(r.Markdown(), "\n**"+tc.label+":** "+tc.detail+"\n") {
				t.Errorf("Markdown summary: %s", r.Markdown())
			}
		})
	}
}
