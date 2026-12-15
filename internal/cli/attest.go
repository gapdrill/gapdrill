// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/gapdrill/gapdrill/internal/attest"
	"github.com/gapdrill/gapdrill/internal/runner"
)

func newAttest(stdout io.Writer) *cobra.Command {
	var subjects []string
	var predicatePath, statementPath string
	cmd := &cobra.Command{
		Use:   "attest REPORT",
		Short: "Write an in-toto attestation predicate for a passed offline drill, for signing",
		Long: `Write the predicate of an in-toto attestation that a delivery passed an
offline drill: the verdict, the node and pod isolation evidence, the
operations, the findings, the image annotation check, the offline lifetime and
the SHA-256 of the full report. Only a passed strict drill with verified
isolation is attested.

The attestation is about the delivery: an OCI archive or Zarf package drill
defaults to that file's digest, and --subject files must include it. An image
list drill needs --subject, such as the list or the bundle you ship.

Sign it in CI with the GitHub Action's attest input (actions/attest), or with
cosign attest-blob. A disconnected site verifies it without the internet:

  gh attestation verify DELIVERY --repo OWNER/REPO --bundle BUNDLE \
    --custom-trusted-root trusted_root.jsonl --predicate-type ` + attest.PredicateType + `

Exit codes: 0 written; 1 the drill didn't pass; 2 the report can't establish
a strict offline run; 3 invalid input.`,
		Example: "  gapdrill attest gapdrill-report/report.json --subject zarf-package-web-amd64-1.0.0.tar.zst",
		Args:    cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			raw, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			r, err := decodeReport(args[0], raw)
			if err != nil {
				return err
			}
			failures, err := attest.Check(r)
			if errors.Is(err, attest.ErrEvidence) {
				fmt.Fprintf(stdout, "Not attested: %v\n", err)
				return exitError{runner.ExitError}
			}
			if len(failures) > 0 {
				fmt.Fprintln(stdout, "Not attested: the drill didn't pass.")
				for _, f := range failures {
					fmt.Fprintln(stdout, "-", f)
				}
				return exitError{runner.ExitFailed}
			}
			var given []attest.Subject
			for _, path := range subjects {
				s, err := attest.FileSubject(path)
				if err != nil {
					return fmt.Errorf("--subject: %w", err)
				}
				given = append(given, s)
			}
			subs, err := attest.Subjects(r, given)
			if err != nil {
				return err
			}
			predicate := attest.NewPredicate(r, raw)
			if err := writeJSON(predicatePath, predicate); err != nil {
				return err
			}
			if statementPath != "" {
				st := attest.Statement{Type: attest.StatementType, Subject: subs, PredicateType: attest.PredicateType, Predicate: predicate}
				if err := writeJSON(statementPath, st); err != nil {
					return err
				}
			}
			fmt.Fprintf(stdout, "Wrote the offline drill predicate for %q to %s.\nPredicate type: %s\nSubjects:\n", r.Drill, predicatePath, attest.PredicateType)
			for _, s := range subs {
				fmt.Fprintf(stdout, "  %s sha256:%s\n", s.Name, s.Digest["sha256"])
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringArrayVar(&subjects, "subject", nil, "a file the attestation is about (repeatable)")
	f.StringVarP(&predicatePath, "output", "o", "offline-drill.predicate.json", "file to write the predicate to")
	f.StringVar(&statementPath, "statement", "", "also write the unsigned in-toto statement to this file")
	return cmd
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}
