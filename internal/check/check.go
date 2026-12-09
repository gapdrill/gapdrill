// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package check

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/gapdrill/gapdrill/internal/chartimages"
	"github.com/gapdrill/gapdrill/internal/mirror"
	"github.com/gapdrill/gapdrill/internal/spec"
)

// Input is what a check needs.
type Input struct {
	Drill *spec.Drill
	// Bundle is the drill's bundle, from its image list, archive or package.
	Bundle  []mirror.Image
	HelmBin string
	// KubeVersion is the Kubernetes version charts render for, the drill
	// cluster's.
	KubeVersion string
}

// Result is what a check found.
type Result struct {
	Drill string `json:"drill"`
	// Charts lists the charts rendered: the release's and each upgrade's.
	Charts      []string `json:"charts"`
	Workloads   int      `json:"workloads"`
	BundleCount int      `json:"bundleImages"`
	// Rendered lists every image the rendered workloads name.
	Rendered []Image `json:"rendered"`
	// Missing lists rendered images the bundle lacks.
	Missing []Image `json:"missing"`
	// Annotation compares the images the charts declare with the rendered
	// ones.
	Annotation Annotation `json:"annotation"`
}

// Image is an image and the workloads that name it.
type Image struct {
	Image     string   `json:"image"`
	Workloads []string `json:"workloads"`
}

// Annotation is how the charts' helm.sh/images or artifacthub.io/images
// annotations compare with the rendered images.
type Annotation struct {
	Annotated   bool     `json:"annotated"`
	Sources     []string `json:"sources,omitempty"`
	Undeclared  []Image  `json:"undeclared,omitempty"`
	NotRendered []string `json:"notRendered,omitempty"`
	Problems    []string `json:"problems,omitempty"`
}

// Run renders each chart the drill installs and compares the images.
func Run(ctx context.Context, in Input) (*Result, error) {
	d := in.Drill
	tmp, err := os.MkdirTemp("", "gapdrill-check-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)

	res := &Result{Drill: d.Metadata.Name, BundleCount: len(in.Bundle), Rendered: []Image{}, Missing: []Image{}}
	var workloads []Workload
	var declared []chartimages.Image
	sources := map[string]bool{}
	for i, ref := range d.Charts() {
		path, err := chartimages.Fetch(ctx, in.HelmBin, d.Dir, ref.Chart, ref.Version, filepath.Join(tmp, fmt.Sprintf("chart-%d", i)))
		if err != nil {
			return nil, fmt.Errorf("chart %s: %w", ref.Chart, err)
		}
		manifests, err := render(ctx, in, ref, path)
		if err != nil {
			return nil, fmt.Errorf("render chart %s: %w", ref.Chart, err)
		}
		ws, err := RenderedWorkloads(manifests)
		if err != nil {
			return nil, fmt.Errorf("chart %s: %w", ref.Chart, err)
		}
		workloads = append(workloads, ws...)
		res.Charts = append(res.Charts, ref.Chart)

		charts, err := chartimages.Read(path)
		if err != nil {
			res.Annotation.Problems = append(res.Annotation.Problems, fmt.Sprintf("couldn't read chart %s: %v", ref.Chart, err))
		}
		for _, ch := range charts {
			if ch.Err != nil {
				res.Annotation.Problems = append(res.Annotation.Problems, fmt.Sprintf("chart %s: %v", ch.Name, ch.Err))
			}
			res.Annotation.Annotated = res.Annotation.Annotated || ch.Annotated
			if ch.Source != "" {
				sources[ch.Source] = true
			}
			declared = append(declared, ch.Images...)
		}
	}
	res.Workloads = len(workloads)
	for s := range sources {
		res.Annotation.Sources = append(res.Annotation.Sources, s)
	}
	sort.Strings(res.Annotation.Sources)

	// Canonical references, so "busybox:1.36.1" and its full form are one.
	used := map[string][]string{}
	for img, ws := range ImagesOf(workloads) {
		ref := img
		if parsed, err := mirror.Parse(img); err == nil {
			ref = parsed.String()
		}
		used[ref] = mergeSorted(used[ref], ws)
	}
	for _, img := range sortedKeys(used) {
		res.Rendered = append(res.Rendered, Image{Image: img, Workloads: used[img]})
		if !inBundle(img, in.Bundle) {
			res.Missing = append(res.Missing, Image{Image: img, Workloads: used[img]})
		}
	}
	cmp := chartimages.Compare(declared, used)
	for _, img := range sortedKeys(cmp.Undeclared) {
		res.Annotation.Undeclared = append(res.Annotation.Undeclared, Image{Image: img, Workloads: cmp.Undeclared[img]})
	}
	res.Annotation.NotRendered = cmp.NotUsed
	for _, bad := range cmp.Invalid {
		res.Annotation.Problems = append(res.Annotation.Problems, fmt.Sprintf("the annotation lists %q, which isn't an image reference", bad))
	}
	return res, nil
}

// render runs `helm template` for the chart with its values, for the
// drill's release, namespace and Kubernetes version.
func render(ctx context.Context, in Input, ref spec.ChartRef, path string) (string, error) {
	if in.HelmBin == "" {
		return "", fmt.Errorf("helm isn't on PATH")
	}
	d := in.Drill
	args := []string{"template", d.Release.Name, path, "--namespace", d.Release.Namespace}
	if in.KubeVersion != "" {
		args = append(args, "--kube-version", in.KubeVersion)
	}
	for _, f := range ref.ValuesFiles {
		args = append(args, "--values", f)
	}
	keys := make([]string, 0, len(ref.Set))
	for k := range ref.Set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, "--set", k+"="+ref.Set[k])
	}
	cmd := exec.CommandContext(ctx, in.HelmBin, args...)
	cmd.Dir = d.Dir
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("helm template: %s", msg)
	}
	return string(out), nil
}

// inBundle reports whether a bundle image serves ref: the same repository
// with the same tag or digest.
func inBundle(ref string, bundle []mirror.Image) bool {
	img, err := mirror.Parse(ref)
	if err != nil {
		return false
	}
	for _, b := range bundle {
		if b.Registry != img.Registry || b.Repository != img.Repository {
			continue
		}
		if (img.Tag != "" && b.Tag == img.Tag) || (img.Digest != "" && b.Digest == img.Digest) {
			return true
		}
	}
	return false
}

func mergeSorted(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range append(append([]string(nil), a...), b...) {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func sortedKeys(m map[string][]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Text writes the result for people.
func (r *Result) Text(w io.Writer) {
	p := func(format string, args ...any) { fmt.Fprintf(w, format, args...) }
	p("gapdrill check · drill %q · %d chart%s rendered · %d workload%s · %d image%s · %d bundle image%s\n\n",
		r.Drill, len(r.Charts), plural(len(r.Charts)), r.Workloads, plural(r.Workloads),
		len(r.Rendered), plural(len(r.Rendered)), r.BundleCount, plural(r.BundleCount))
	if n := len(r.Missing); n == 0 {
		p("✓ Every image the chart renders is in the bundle.\n")
	} else {
		p("✗ %d rendered image%s %s in the bundle:\n", n, plural(n), map[bool]string{true: "isn't", false: "aren't"}[n == 1])
		for _, m := range r.Missing {
			p("  - %s · %s\n", m.Image, strings.Join(m.Workloads, ", "))
		}
	}
	a := r.Annotation
	switch {
	case !a.Annotated:
		p("\nThe chart doesn't declare its images in a helm.sh/images (HIP-0015) or artifacthub.io/images annotation.\n")
	case len(a.Undeclared) == 0 && len(a.NotRendered) == 0:
		p("\n✓ The image annotation (%s) lists exactly the rendered images.\n", strings.Join(a.Sources, ", "))
	default:
		p("\nThe image annotation (%s):\n", strings.Join(a.Sources, ", "))
		for _, u := range a.Undeclared {
			p("  - misses %s · %s\n", u.Image, strings.Join(u.Workloads, ", "))
		}
		for _, n := range a.NotRendered {
			p("  - lists %s, which no rendered workload names\n", n)
		}
	}
	for _, problem := range a.Problems {
		p("  warning: %s\n", problem)
	}
	p("\nThis check reads rendered manifests only. Images chosen at runtime, such as the ones operators create, and network calls need a drill: gapdrill run.\n")
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
