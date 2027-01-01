// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gapdrill/gapdrill/internal/check"
	"github.com/gapdrill/gapdrill/internal/runner"
	"github.com/gapdrill/gapdrill/internal/spec"
)

func newCheck(stdout io.Writer) *cobra.Command {
	var auto autoFlags
	var path string
	var asJSON, declared, requirePassed, followReleases bool
	var configurations, registryOverride string
	cmd := &cobra.Command{
		Use:   "check",
		Short: "Compare the images a chart renders with the bundle, in seconds and without a cluster",
		Long: `Render each chart the drill installs with helm template, for the Kubernetes
version the drill's cluster runs, and compare the images its workloads name
(containers and init containers, hooks and tests included) with the bundle and
with the chart's helm.sh/images (HIP-0015) or artifacthub.io/images annotation.

It needs Helm but no Docker or cluster, so it's a fast first signal for every
pull request. It can't see network calls, or most images chosen at runtime,
such as the ones operators create: run the drill for those.

The drill comes from a drill file (--file), or from flags when --chart is set.

With --configurations pairwise, it also renders the charts under other
settings of their feature switches (boolean "enabled" values and dependency
conditions). First it flips each switch on its own, which shows the setting
that brings each new image in and finds settings that don't render alone,
such as an ingress without a host; those stay at their defaults. Then it
renders a covering array of the rest: every pair of their settings occurs in
some configuration, in far fewer configurations than all combinations. Every
image any configuration renders is checked against the bundle.

With --registry-override, it also renders the charts with their registry
values pointed at a site's registry, the way a site that can't configure
containerd mirrors installs them, and names every image that still points
elsewhere: a hard-coded hook image, say, or one passed to an operator in a
variable. Give the values, such as global.imageRegistry, or auto for every
value the charts have whose name says it sets a registry.

Containers often pass images to the programs they run, which start them at
runtime: an operator's CSI_ATTACHER_IMAGE variable or --engine-image flag, for
example. The check lists the ones in variables and flags whose names mention an
image and warns about those the bundle lacks; --require-passed-images fails on
them.

Umbrella charts such as Big Bang, and app-of-apps charts, deploy other charts
through Flux HelmReleases or Argo CD Applications, whose images helm template
doesn't show. With --follow-releases, the check fetches those charts from the
Helm repository, OCI registry or git repository the objects name, renders them
with the values the chart gives them (a HelmRelease's valuesFrom ConfigMaps and
Secrets and its values; an Application's helm values, value files and
parameters), and checks their images too, three levels deep.

Exit codes: 0 every rendered image is in the bundle; 1 a rendered image isn't,
or, with --require-declared-images, the annotation is missing or incomplete,
or, with --require-passed-images, a passed image isn't in the bundle,
or, with --registry-override, an image doesn't move to the site's registry;
2 the chart, or with --follow-releases a release it deploys, couldn't be
rendered; 3 invalid input.`,
		Example: `  gapdrill check                                       # reads ./gapdrill.yaml
  gapdrill check --chart ./charts/web --images images.txt
  gapdrill check --chart ./charts/web --zarf-package zarf-package-web-amd64-1.0.0.tar.zst --json
  gapdrill check --configurations pairwise             # also the images optional features need
  gapdrill check --registry-override auto              # does the chart's registry value move every image?
  gapdrill check --registry-override privateRegistry.registryUrl
  gapdrill check --follow-releases                     # also the charts its HelmReleases and Applications deploy`,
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
			in := check.Input{Drill: d, Bundle: images, HelmBin: helmBin, KubeVersion: runner.KubeVersion(d), FollowReleases: followReleases}
			if cmd.Flags().Changed("registry-override") {
				if in.RegistryOverride, err = registryValues(registryOverride); err != nil {
					return err
				}
			}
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
			if o := res.Override; o != nil && o.Error != "" {
				return exitError{runner.ExitError}
			}
			if slices.ContainsFunc(res.Releases, func(r check.Release) bool { return r.Error != "" }) {
				return exitError{runner.ExitError}
			}
			a := res.Annotation
			passedMissing := slices.ContainsFunc(res.Passed, func(p check.Passed) bool { return !p.InBundle })
			if len(res.Missing) > 0 || (declared && (!a.Annotated || len(a.Undeclared) > 0 || len(a.Problems) > 0)) ||
				(requirePassed && passedMissing) || (res.Override != nil && len(res.Override.NotMoved)+len(res.Override.Doubled) > 0) {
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
	f.BoolVar(&requirePassed, "require-passed-images", false, "also fail when an image a container passes to its program, in a variable or flag named for an image, isn't in the bundle")
	f.BoolVar(&followReleases, "follow-releases", false, "also render and check the charts of the Flux HelmReleases and Argo CD Applications the chart deploys")
	f.StringVar(&registryOverride, "registry-override", "", "also check that the chart values that set the image registry (comma-separated, or auto) move every image to a site's registry")
	return cmd
}

// registryValues parses --registry-override: auto, or chart value paths.
func registryValues(flag string) ([]string, error) {
	if strings.TrimSpace(flag) == "auto" {
		return []string{"auto"}, nil
	}
	var out []string
	for _, v := range strings.Split(flag, ",") {
		v = strings.TrimSpace(v)
		if v == "" || v == "auto" || strings.ContainsAny(v, "=[] \t") || strings.HasPrefix(v, ".") || strings.HasSuffix(v, ".") {
			return nil, fmt.Errorf("--registry-override takes auto, or chart value paths such as global.imageRegistry separated by commas, not %q", flag)
		}
		out = append(out, v)
	}
	return out, nil
}
