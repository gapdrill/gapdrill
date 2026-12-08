// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gapdrill/gapdrill/internal/chartimages"
	"github.com/gapdrill/gapdrill/internal/report"
)

// chartRef is a chart the drill installs or upgrades to.
type chartRef struct{ chart, version string }

// chartImages compares the helm.sh/images annotations (HIP-0015) of the
// drill's charts, the release's and each upgrade's with their subcharts, with
// the images the release's workloads used.
func (r *run) chartImages() *report.ChartImages {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c := &report.ChartImages{Declared: []string{}, Used: []report.UsedImage{}}
	var declared []chartimages.Image
	sources := map[string]bool{}
	for i, ref := range r.chartRefs() {
		path, err := r.chartPath(ctx, ref, i)
		if err == nil {
			var charts []chartimages.Chart
			if charts, err = chartimages.Read(path); err == nil {
				for _, ch := range charts {
					if ch.Err != nil {
						c.Problems = append(c.Problems, fmt.Sprintf("chart %s: %v", ch.Name, ch.Err))
					}
					c.Annotated = c.Annotated || ch.Annotated
					if ch.Source != "" {
						sources[ch.Source] = true
					}
					declared = append(declared, ch.Images...)
				}
			}
		}
		if err != nil {
			c.Problems = append(c.Problems, fmt.Sprintf("couldn't read chart %s: %v", ref.chart, err))
		}
	}
	for s := range sources {
		c.Annotations = append(c.Annotations, s)
	}
	sort.Strings(c.Annotations)
	seen := map[string]bool{}
	for _, d := range declared {
		if !seen[d.Image] {
			seen[d.Image] = true
			c.Declared = append(c.Declared, d.Image)
		}
	}
	sort.Strings(c.Declared)

	used := r.obs.UsedImages()
	for img, workloads := range used {
		c.Used = append(c.Used, report.UsedImage{Image: img, Workloads: workloads})
	}
	sort.Slice(c.Used, func(i, j int) bool { return c.Used[i].Image < c.Used[j].Image })
	cmp := chartimages.Compare(declared, used)
	for _, u := range c.Used {
		if workloads, ok := cmp.Undeclared[u.Image]; ok {
			c.Undeclared = append(c.Undeclared, report.UsedImage{Image: u.Image, Workloads: workloads})
		}
	}
	c.NotUsed = cmp.NotUsed
	for _, bad := range cmp.Invalid {
		c.Problems = append(c.Problems, fmt.Sprintf("helm.sh/images lists %q, which isn't an image reference", bad))
	}
	return c
}

// chartRefs returns the release's chart and each upgrade's, once each.
func (r *run) chartRefs() []chartRef {
	refs := []chartRef{{chart: r.drill.Release.Chart}}
	for _, op := range r.drill.Operations {
		if up := op.HelmUpgrade; up != nil {
			refs = append(refs, chartRef{chart: up.Chart, version: up.Version})
		}
	}
	seen := map[chartRef]bool{}
	out := refs[:0]
	for _, ref := range refs {
		if !seen[ref] {
			seen[ref] = true
			out = append(out, ref)
		}
	}
	return out
}

// chartPath returns a local path to the chart: the chart itself when it's on
// disk, relative to the drill, or a copy Helm pulls. The host is online.
func (r *run) chartPath(ctx context.Context, ref chartRef, i int) (string, error) {
	if !strings.Contains(ref.chart, "://") {
		if p := r.drill.Path(ref.chart); exists(p) {
			return p, nil
		}
	}
	if r.helmBin == "" {
		return "", fmt.Errorf("it isn't on disk, and helm isn't on PATH to pull it")
	}
	dest := filepath.Join(r.tmpDir, fmt.Sprintf("chart-%d", i))
	args := []string{"pull", ref.chart, "--destination", dest}
	if ref.version != "" {
		args = append(args, "--version", ref.version)
	}
	cmd := exec.CommandContext(ctx, r.helmBin, args...)
	cmd.Dir = r.drill.Dir
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("helm pull: %s", strings.TrimSpace(string(out)))
	}
	pulled, err := filepath.Glob(filepath.Join(dest, "*.tgz"))
	if err != nil || len(pulled) != 1 {
		return "", fmt.Errorf("helm pull wrote %d chart archives", len(pulled))
	}
	return pulled[0], nil
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
