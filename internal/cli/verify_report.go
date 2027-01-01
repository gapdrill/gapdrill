// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/gapdrill/gapdrill/internal/report"
	"github.com/gapdrill/gapdrill/internal/runner"
	"github.com/gapdrill/gapdrill/internal/spec"
)

func newVerifyReport(stdout io.Writer) *cobra.Command {
	var required []string
	var archiveDigest string
	var declaredImages bool
	var minLifetime time.Duration
	var allowHosts []string
	cmd := &cobra.Command{
		Use:   "verify-report REPORT",
		Short: "Check whether a saved report meets an offline release gate",
		Long: `Check a report from a trusted drill job. Require a successful strict run,
a probe that was reachable before isolation and unreachable afterward, and at
least one operation that ran. Use --require-operation repeatedly for specific
release paths and --archive-digest to check the delivery recorded in the report.
With --require-declared-images, the chart's helm.sh/images annotation (HIP-0015)
must list every image the release used. With --min-offline-lifetime, no
certificate the release created may expire sooner without a way to renew it
offline.

A report from an allow-list drill (gapdrill run --allow-host) passes only if
--allow-host lists every entry the drill let through: the gate then states
what the site allows.

Exit codes: 0 the gate passed, 1 a release requirement failed, 2 the report
cannot establish a strict offline run, 3 invalid report or command input.`,
		Example: "  gapdrill verify-report report.json --require-operation install --require-operation chart-tests",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			for _, name := range required {
				if strings.TrimSpace(name) == "" {
					return errors.New("--require-operation needs a nonempty operation name")
				}
			}
			permitted, err := allowList(allowHosts)
			if err != nil {
				return err
			}
			r, err := readReport(args[0])
			if err != nil {
				return err
			}
			if value := r.Bundle.ArchiveDigest; value != "" {
				if err := spec.ValidateArchiveDigest(value); err != nil {
					return fmt.Errorf("%s: invalid bundle.archiveDigest: %w", args[0], err)
				}
			}
			if r.Verdict != report.Errored {
				if strings.TrimSpace(r.Drill) == "" {
					return fmt.Errorf("%s: report has no drill name", args[0])
				}
				if err := r.CheckOperationIdentities(); err != nil {
					return fmt.Errorf("%s: %w", args[0], err)
				}
			}
			failures, err := r.VerifyOffline(required, archiveDigest)
			if err != nil {
				fmt.Fprintf(stdout, "Offline evidence is incomplete: %v\n", err)
				return exitError{runner.ExitError}
			}
			failures = append(failures, r.CheckAllowedHosts(permitted)...)
			if declaredImages {
				failures = append(failures, r.CheckDeclaredImages()...)
			}
			if cmd.Flags().Changed("min-offline-lifetime") {
				failures = append(failures, r.CheckOfflineLifetime(minLifetime)...)
			}
			if len(failures) > 0 {
				fmt.Fprintln(stdout, "Offline release gate failed.")
				for _, failure := range failures {
					fmt.Fprintln(stdout, "-", failure)
				}
				return exitError{runner.ExitFailed}
			}
			fmt.Fprintf(stdout, "Offline release gate passed for %q. Operations exercised: %d.\n", r.Drill, r.RanCount())
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&required, "require-operation", nil, "exact report operation name that must pass (repeatable)")
	cmd.Flags().Func("min-offline-lifetime", "also require the release to run offline at least this long before a certificate expires that nothing renews offline, such as 730d", func(v string) error {
		d, err := parseDays(v)
		if err != nil {
			return err
		}
		minLifetime = d
		return nil
	})
	cmd.Flags().StringArrayVar(&allowHosts, "allow-host", nil, "an allow-list entry the site lets through, as gapdrill run --allow-host takes it (repeatable, comma-separated, or @FILE); a report whose drill let through an entry not listed fails")
	cmd.Flags().BoolVar(&declaredImages, "require-declared-images", false, "also require the chart's helm.sh/images annotation (HIP-0015) to list every image the release used")
	registerArchiveDigest(cmd, &archiveDigest)
	return cmd
}

// parseDays reads a duration in days, such as "730d", or a Go duration.
func parseDays(v string) (time.Duration, error) {
	if days, ok := strings.CutSuffix(v, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("want a number of days such as 730d, got %q", v)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("want a duration such as 730d or 8760h, got %q", v)
	}
	return d, nil
}
