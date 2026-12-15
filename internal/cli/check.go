// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"

	"github.com/spf13/cobra"

	"github.com/gapdrill/gapdrill/internal/check"
	"github.com/gapdrill/gapdrill/internal/runner"
	"github.com/gapdrill/gapdrill/internal/spec"
)

func newCheck(stdout io.Writer) *cobra.Command {
	var auto autoFlags
	var path string
	var asJSON, declared bool
	var configurations string
	cmd := &cobra.Command{
		Use:   "check",
		Short: "Compare the images a chart renders with the bundle, in seconds and without a cluster",
		Long: `Render each chart the drill installs with helm template, for the Kubernetes
version the drill's cluster runs, and compare the images its workloads name
(containers and init containers, hooks and tests included) with the bundle and
with the chart's helm.sh/images (HIP-0015) or artifacthub.io/images annotation.

It needs Helm but no Docker or cluster, so it's a fast first signal for every
pull request. It can't see images chosen at runtime, such as the ones operators
create, or network calls: run the drill for those.

The drill comes from a drill file (--file), or from flags when --chart is set.

With --configurations pairwise, it also renders the charts under other
settings of their feature switches (boolean "enabled" values and dependency
conditions). First it flips each switch on its own, which shows the setting
that brings each new image in and finds settings that don't render alone,
such as an ingress without a host; those stay at their defaults. Then it
renders a covering array of the rest: every pair of their settings occurs in
some configuration, in far fewer configurations than all combinations. Every
image any configuration renders is checked against the bundle.

Exit codes: 0 every rendered image is in the bundle; 1 a rendered image isn't,
or, with --require-declared-images, the annotation is missing or incomplete;
2 the chart couldn't be rendered; 3 invalid input.`,
		Example: `  gapdrill check                                       # reads ./gapdrill.yaml
  gapdrill check --chart ./charts/web --images images.txt
  gapdrill check --chart ./charts/web --zarf-package zarf-package-web-amd64-1.0.0.tar.zst --json
  gapdrill check --configurations pairwise             # also the images optional features need`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var d *spec.Drill
			var err error
			if auto.chart != "" {
				if cmd.Flags().Changed("file") {
					return errors.New("use --file or --chart, not both")
				}
				if d, err = auto.drill(); err != nil {
					return err
				}
			} else {
				for _, name := range autoFlagNames {
					if cmd.Flags().Changed(name) {
						return fmt.Errorf("--%s needs --chart", name)
					}
				}
				if d, err = spec.Load(path); err != nil {
					return err
				}
			}
			images, err := runner.LoadBundle(cmd.Context(), d, auto.archiveDigest)
			if err != nil {
				return fmt.Errorf("invalid drill: %w", err)
			}
			helmBin, err := exec.LookPath("helm")
			if err != nil {
				return errors.New("helm isn't on PATH; the check renders the chart with it")
			}
			in := check.Input{Drill: d, Bundle: images, HelmBin: helmBin, KubeVersion: runner.KubeVersion(d)}
			var res *check.Result
			switch configurations {
			case "default":
				res, err = check.Run(cmd.Context(), in)
			case "pairwise":
				res, err = check.RunPairwise(cmd.Context(), in)
			default:
				return fmt.Errorf("--configurations must be default or pairwise, not %q", configurations)
			}
			if err != nil {
				fmt.Fprintf(stdout, "The check couldn't run: %v\n", err)
				return exitError{runner.ExitError}
			}
			if asJSON {
				enc := json.NewEncoder(stdout)
				enc.SetIndent("", "  ")
				if err := enc.Encode(res); err != nil {
					return err
				}
			} else {
				res.Text(stdout)
			}
			a := res.Annotation
			if len(res.Missing) > 0 || (declared && (!a.Annotated || len(a.Undeclared) > 0 || len(a.Problems) > 0)) {
				return exitError{runner.ExitFailed}
			}
			return nil
		},
	}
	auto.register(cmd)
	f := cmd.Flags()
	f.StringVarP(&path, "file", "f", "gapdrill.yaml", "drill file")
	f.BoolVar(&asJSON, "json", false, "print the result as JSON")
	f.StringVar(&configurations, "configurations", "default", "default renders the drill's values; pairwise also renders each feature switch flipped and configurations that cover every pair of switch settings")
	f.BoolVar(&declared, "require-declared-images", false, "also fail when the chart's image annotation is missing or doesn't list every rendered image")
	return cmd
}
