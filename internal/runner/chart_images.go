// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/gapdrill/gapdrill/internal/chartimages"
	"github.com/gapdrill/gapdrill/internal/report"
	"github.com/gapdrill/gapdrill/internal/spec"
)

// chartImages compares the helm.sh/images annotations (HIP-0015) of the
// drill's charts, the release's and each upgrade's with their subcharts, with
// the images the release's workloads used.
func (r *run) chartImages() *report.ChartImages {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c := &report.ChartImages{Declared: []string{}, Used: []report.UsedImage{}}
	var declared []chartimages.Image
	sources := map[string]bool{}
	for i, ref := range uniqueCharts(r.drill.Charts()) {
		path, err := chartimages.Fetch(ctx, r.helmBin, r.drill.Dir, ref.Chart, ref.Version, filepath.Join(r.tmpDir, fmt.Sprintf("chart-%d", i)))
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
			c.Problems = append(c.Problems, fmt.Sprintf("couldn't read chart %s: %v", ref.Chart, err))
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

	// The charts declare the bundle's names for images a registry override
	// drill served under the site registry's.
	used := map[string][]string{}
	for img, workloads := range r.obs.UsedImages() {
		name := r.bundleName(img)
		used[name] = mergeWorkloads(used[name], workloads)
	}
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

// uniqueCharts drops repeats of the same chart and version: their
// annotations are the same.
func uniqueCharts(refs []spec.ChartRef) []spec.ChartRef {
	type key struct{ chart, version string }
	seen := map[key]bool{}
	var out []spec.ChartRef
	for _, ref := range refs {
		k := key{ref.Chart, ref.Version}
		if !seen[k] {
			seen[k] = true
			out = append(out, ref)
		}
	}
	return out
}

// mergeWorkloads adds b's workloads to a, sorted and without repeats.
func mergeWorkloads(a, b []string) []string {
	out := append(slices.Clone(a), b...)
	sort.Strings(out)
	return slices.Compact(out)
}
