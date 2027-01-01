// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package check

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"sigs.k8s.io/yaml"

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
	// RegistryOverride, when set, also renders the charts with these values
	// pointed at OverrideRegistry and reports the images that don't move
	// there. "auto" means every value RegistryValues finds in the charts.
	RegistryOverride []string
	// FollowReleases also renders the charts of the Flux HelmReleases and
	// Argo CD Applications the charts deploy, with the values they give
	// them, and checks those images too.
	FollowReleases bool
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
	// Passed lists the images containers pass to their programs, in
	// variables and flags named for an image, that no container runs. The
	// programs start them at runtime, depending on their settings.
	Passed []Passed `json:"passed,omitempty"`
	// Annotation compares the images the charts declare with the rendered
	// ones.
	Annotation Annotation `json:"annotation"`
	// Coverage is the configurations checked beyond the default one, with
	// --configurations pairwise.
	Coverage *Coverage `json:"coverage,omitempty"`
	// RegistryValues are the charts' values that set an image registry or
	// repository, with the value that points each at OverrideRegistry.
	RegistryValues map[string]string `json:"registryValues,omitempty"`
	// Override is the registry override check, with --registry-override.
	Override *Override `json:"registryOverride,omitempty"`
	// Releases lists the releases the charts deploy through Flux
	// HelmReleases and Argo CD Applications, with --follow-releases: their
	// charts render too, and their workloads count among the charts'.
	Releases []Release `json:"releases,omitempty"`
	// Unfollowed counts the HelmReleases and Applications the charts deploy
	// when they aren't followed.
	Unfollowed int `json:"unfollowedReleases,omitempty"`
}

// Coverage is a check across configurations of the charts' feature
// switches, chosen so that every pair of switch settings renders.
type Coverage struct {
	Switches []string `json:"switches"`
	// Excluded lists the settings that don't render on their own, such as an
	// ingress without a host; pairwise coverage leaves those switches at their
	// defaults.
	Excluded []Excluded `json:"excluded,omitempty"`
	// Pairs counts the pairs of settings of the other switches, and Covered
	// those some configuration that rendered has, the default configuration
	// included.
	Pairs   int `json:"pairs"`
	Covered int `json:"covered"`
	// Conflicts lists the smallest combinations of settings found not to
	// render together; the configurations tried after each avoid it.
	Conflicts      []Conflict      `json:"conflicts,omitempty"`
	Configurations []Configuration `json:"configurations"`
	// Dependent lists the images some configurations render and the default
	// configuration doesn't.
	Dependent []DependentImage `json:"dependent"`
}

// Excluded is a switch setting that doesn't render on its own.
type Excluded struct {
	Setting string `json:"setting"`
	Error   string `json:"error"`
}

// Conflict is a combination of settings that doesn't render, though each
// renders on its own.
type Conflict struct {
	Settings []string `json:"settings"`
	Error    string   `json:"error"`
}

// Configuration is one set of switch settings and what it rendered.
type Configuration struct {
	// Kind is "single", one switch flipped from its default, or "pairwise",
	// a row of the covering array.
	Kind     string          `json:"kind"`
	Settings map[string]bool `json:"settings"`
	Error    string          `json:"error,omitempty"`
	// Conflict is the conflict, counted from 1, that a configuration that
	// didn't render has; 0 if none does.
	Conflict int      `json:"conflict,omitempty"`
	Images   []string `json:"images"`
}

// DependentImage is an image only some configurations render.
type DependentImage struct {
	Image string `json:"image"`
	// Needs lists the settings that bring it in on their own, such as
	// "metrics.enabled=true"; empty when it takes a combination.
	Needs []string `json:"needs"`
	// Example is the settings that differ from the defaults in the first
	// configuration that renders it.
	Example []string `json:"example"`
	// Configurations lists the configurations that render it, counted from 1.
	Configurations []int `json:"configurations"`
	InBundle       bool  `json:"inBundle"`
}

// Image is an image and the workloads that name it.
type Image struct {
	Image     string   `json:"image"`
	Workloads []string `json:"workloads"`
}

// Passed is an image containers pass to their programs, the workloads and
// how they pass it, and whether the bundle has it.
type Passed struct {
	Image     string   `json:"image"`
	Workloads []string `json:"workloads"`
	InBundle  bool     `json:"inBundle"`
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
func Run(ctx context.Context, in Input) (*Result, error) { return run(ctx, in, false) }

// RunPairwise also renders configurations of the charts' feature
// switches that cover every pair of settings, and reports the images that
// only some configurations need.
func RunPairwise(ctx context.Context, in Input) (*Result, error) { return run(ctx, in, true) }

func run(ctx context.Context, in Input, pairwise bool) (*Result, error) {
	d := in.Drill
	tmp, err := os.MkdirTemp("", "gapdrill-check-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)

	res := &Result{Drill: d.Metadata.Name, BundleCount: len(in.Bundle), Rendered: []Image{}, Missing: []Image{}}
	refs := d.Charts()
	paths := make([]string, len(refs))
	var declared []chartimages.Image
	sources := map[string]bool{}
	for i, ref := range refs {
		path, err := chartimages.Fetch(ctx, in.HelmBin, d.Dir, ref.Chart, ref.Version, filepath.Join(tmp, fmt.Sprintf("chart-%d", i)))
		if err != nil {
			return nil, fmt.Errorf("chart %s: %w", ref.Chart, err)
		}
		paths[i] = path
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
	for s := range sources {
		res.Annotation.Sources = append(res.Annotation.Sources, s)
	}
	sort.Strings(res.Annotation.Sources)

	used := map[string][]string{}
	seen := map[string]bool{} // workloads, by chart, of every configuration kept
	var follow *follower
	if in.FollowReleases {
		follow = newFollower(ctx, in, tmp)
	}
	// renderAll renders every chart with the overrides, and the releases
	// they deploy when following them.
	renderAll := func(overrides map[string]string) (*rendering, error) {
		r := &rendering{}
		var own, nested []Workload
		for i, ref := range refs {
			manifests, err := render(ctx, in, ref, paths[i], overrides)
			if err != nil {
				return nil, fmt.Errorf("render chart %s: %w", ref.Chart, err)
			}
			ws, err := RenderedWorkloads(manifests)
			if err != nil {
				return nil, fmt.Errorf("chart %s: %w", ref.Chart, err)
			}
			var deployed []Workload
			if follow != nil {
				// A release that doesn't render doesn't stop the configuration:
				// its error is reported with it.
				var rs []Release
				deployed, rs = follow.follow(manifests, d.Release.Namespace, 0, nil)
				r.releases = append(r.releases, rs...)
			} else if deps, err := gitopsReleases(manifests, d.Release.Namespace); err == nil {
				r.unfollowed += len(deps)
			}
			for _, w := range append(slices.Clone(ws), deployed...) {
				r.workloads = append(r.workloads, ref.Chart+"\x00"+w.Name)
			}
			own = append(own, ws...)
			nested = append(nested, deployed...)
		}
		r.images, r.passed = imagesAndPassed(append(slices.Clone(own), nested...))
		r.own = r.images
		if len(nested) > 0 {
			r.own, _ = imagesAndPassed(own)
		}
		return r, nil
	}
	passed := map[string][]string{}
	// ownUsed are the images the drill's charts render themselves, not
	// through the releases they deploy.
	ownUsed := map[string][]string{}
	releases := map[string]Release{}
	kept := 0 // configurations kept; the default is the first
	keep := func(r *rendering) {
		for img, ws := range r.images {
			used[img] = mergeSorted(used[img], ws)
		}
		for img, ws := range r.passed {
			passed[img] = mergeSorted(passed[img], ws)
		}
		for img, ws := range r.own {
			ownUsed[img] = mergeSorted(ownUsed[img], ws)
		}
		for _, w := range r.workloads {
			seen[w] = true
		}
		mergeReleases(releases, r.releases, kept == 0)
		kept++
	}
	defaults, err := renderAll(nil)
	if err != nil {
		return nil, err // the default configuration must render
	}
	keep(defaults)
	res.Workloads = len(defaults.workloads)
	var switches []Switch
	if pairwise {
		if switches, err = drillSwitches(ctx, in, paths); err != nil {
			return nil, err
		}
		before := len(seen)
		res.Coverage = coverage(switches, defaults, renderAll, keep)
		res.Workloads += len(seen) - before
	}
	if follow != nil {
		res.Releases = sortedReleases(releases)
	} else {
		res.Unfollowed = defaults.unfollowed
	}
	res.RegistryValues = drillRegistryValues(paths)
	if len(in.RegistryOverride) > 0 {
		res.Override = override(in.RegistryOverride, res.RegistryValues, renderAll, pairwise, switches)
	}
	for _, img := range sortedKeys(passed) {
		if _, runs := used[img]; !runs {
			res.Passed = append(res.Passed, Passed{Image: img, Workloads: passed[img], InBundle: inBundle(img, in.Bundle)})
		}
	}
	for _, img := range sortedKeys(used) {
		res.Rendered = append(res.Rendered, Image{Image: img, Workloads: used[img]})
		if !inBundle(img, in.Bundle) {
			res.Missing = append(res.Missing, Image{Image: img, Workloads: used[img]})
		}
	}
	if res.Coverage != nil {
		for i := range res.Coverage.Dependent {
			res.Coverage.Dependent[i].InBundle = inBundle(res.Coverage.Dependent[i].Image, in.Bundle)
		}
	}
	// The charts' annotations needn't declare the images of the releases
	// they deploy, though they may.
	cmp := chartimages.Compare(declared, ownUsed)
	for _, img := range sortedKeys(cmp.Undeclared) {
		res.Annotation.Undeclared = append(res.Annotation.Undeclared, Image{Image: img, Workloads: cmp.Undeclared[img]})
	}
	// A declared image a container passes to its program is named, though
	// a passed image the annotation lacks isn't held against it: the
	// program may never start it.
	named := maps.Clone(used)
	for img, ws := range passed {
		named[img] = mergeSorted(named[img], ws)
	}
	res.Annotation.NotRendered = chartimages.Compare(declared, named).NotUsed
	for _, bad := range cmp.Invalid {
		res.Annotation.Problems = append(res.Annotation.Problems, fmt.Sprintf("the annotation lists %q, which isn't an image reference", bad))
	}
	return res, nil
}

// drillRegistryValues returns the registry values of every chart the drill
// installs and of their subcharts, as the top chart's values address them.
// The first chart to name a value gives its value: a chart's own values
// come before its subcharts'. A chart whose values can't be read has none:
// they only suggest what to override.
func drillRegistryValues(charts []string) map[string]string {
	found := map[string]string{}
	for _, path := range charts {
		tree, _ := chartimages.Read(path)
		for _, c := range tree {
			moved, err := RegistryValues(c.Values)
			if err != nil {
				continue
			}
			for k, v := range moved {
				if c.ValuesPath != "" && !strings.HasPrefix(k, "global.") {
					k = c.ValuesPath + "." + k
				}
				if _, ok := found[k]; !ok {
					found[k] = v
				}
			}
		}
	}
	return found
}

// override renders the charts with their registry values pointed at
// OverrideRegistry: the named ones, or with "auto" every one the charts
// have, so an image that doesn't move can't be moved with values at all.
// With pairwise it renders every configuration of the switches that way
// too, since an optional feature's image may ignore the override.
//
// Many charts, Bitnami's among them, join an image's registry value and
// repository value into its reference, so with both moved the image names
// the registry twice, which no registry serves. With "auto", the repository
// and image values such images were built from are left out, and the charts
// render again; an image that still names the registry twice is reported.
// Values placed like the ones left out, whose images no configuration
// renders, are left out too, so the values reported work for those images
// as well.
func override(names []string, found map[string]string, renderAll func(map[string]string) (*rendering, error), pairwise bool, switches []Switch) *Override {
	set := overrideSet(names, found)
	o := overridePass(set, renderAll, pairwise, switches)
	if !isAuto(names) {
		return o
	}
	joined := joinedValues(set, o.Doubled) // none if the charts didn't render
	if len(joined) == 0 {
		return o
	}
	fewer := maps.Clone(set)
	for _, k := range joined {
		delete(fewer, k)
	}
	again := overridePass(fewer, renderAll, pairwise, switches)
	if again.Error != "" {
		return o
	}
	// The images of values no configuration renders can't show whether
	// they're joined, so values placed like the joined ones are left out
	// too. A value an image was built from shows in its reference, and
	// stays. Leaving a value out only restores the chart's default, so the
	// charts still render.
	for _, k := range joinedAlike(fewer, joined) {
		if !slices.ContainsFunc(again.rendered, func(img string) bool { return strings.Contains(img, "/"+relocatedPath(fewer[k])) }) {
			delete(fewer, k)
			joined = append(joined, k)
		}
	}
	sort.Strings(joined)
	again.Set, again.Joined = settings(fewer), joined
	return again
}

// overridePass renders the charts with set, in the default configuration
// and with pairwise every other one, and reports the images that don't
// move.
func overridePass(set map[string]string, renderAll func(map[string]string) (*rendering, error), pairwise bool, switches []Switch) *Override {
	o := &Override{Set: settings(set), Registry: OverrideRegistry, NotMoved: []Image{}}
	defaults, err := renderAll(set)
	if err != nil {
		o.Error = err.Error()
		return o
	}
	images := map[string][]string{}
	keep := func(r *rendering) {
		o.Configurations++
		for _, m := range []map[string][]string{r.images, r.passed} {
			for img, ws := range m {
				images[img] = mergeSorted(images[img], ws)
			}
		}
	}
	keep(defaults)
	if pairwise {
		withSet := func(settings map[string]string) (*rendering, error) {
			merged := maps.Clone(settings)
			maps.Copy(merged, set)
			return renderAll(merged)
		}
		coverage(switches, defaults, withSet, keep)
	}
	o.Images = len(images)
	o.rendered = sortedKeys(images)
	o.NotMoved, o.Doubled = notMoved(images)
	return o
}

// drillSwitches returns the feature switches of every chart the drill
// installs, since a site's settings carry through its upgrades. A switch's
// default is the one the first chart that has it gives.
func drillSwitches(ctx context.Context, in Input, charts []string) ([]Switch, error) {
	var switches []Switch
	known := map[string]bool{}
	for _, chart := range charts {
		found, err := chartSwitches(ctx, in, chart)
		if err != nil {
			return nil, err
		}
		for _, sw := range found {
			if !known[sw.Path] {
				known[sw.Path] = true
				switches = append(switches, sw)
			}
		}
	}
	sort.Slice(switches, func(i, j int) bool { return switches[i].Path < switches[j].Path })
	return switches, nil
}

// rendering is what a configuration renders: each image, canonical, with the
// workloads that name it, and the workloads by chart.
type rendering struct {
	images map[string][]string
	// passed maps the images containers pass to their programs, which
	// aren't in images, to the workloads and how they pass them.
	passed    map[string][]string
	workloads []string
	// own is images without the workloads of followed releases.
	own map[string][]string
	// releases are the releases followed; unfollowed counts the ones found
	// when they aren't followed.
	releases   []Release
	unfollowed int
}

// imagesAndPassed maps the images workloads run, and the images they pass
// to their programs, canonical, to the workloads.
func imagesAndPassed(workloads []Workload) (images, passed map[string][]string) {
	images, passed = map[string][]string{}, map[string][]string{}
	for img, ws := range ImagesOf(workloads) {
		ref := canonical(img)
		images[ref] = mergeSorted(images[ref], ws)
	}
	for img, ws := range PassedOf(workloads) {
		ref := canonical(img)
		passed[ref] = mergeSorted(passed[ref], ws)
	}
	return images, passed
}

// maxConflicts bounds the configurations that coverage narrows down to the
// settings that keep them from rendering.
const maxConflicts = 8

// coverage renders configurations of the feature switches in two stages.
//
// First each switch is flipped from its default on its own: an image that
// appears is brought in by that setting, and a setting that doesn't render,
// such as an ingress without a host, stays at its default from then on.
//
// Then it covers every pair of settings of the other switches, the default
// and single configurations counting toward it. When a configuration doesn't
// render, delta debugging narrows it to a smallest combination of its
// settings that doesn't, and the rest of the covering array avoids that
// combination: a conflict between two switches costs the one pair it rules
// out, not every pair its configuration happened to cover.
//
// render renders a configuration given as --set overrides, and keep records
// what a configuration that rendered renders.
func coverage(switches []Switch, defaults *rendering, render func(map[string]string) (*rendering, error), keep func(*rendering)) *Coverage {
	cov := &Coverage{Switches: []string{}, Configurations: []Configuration{}, Dependent: []DependentImage{}}
	needs := map[string][]string{}
	found := map[string][]int{}
	// record adds a configuration and what it rendered.
	record := func(kind string, settings map[string]bool, r *rendering, err error) error {
		cfg := Configuration{Kind: kind, Settings: settings, Images: []string{}}
		if err != nil {
			cfg.Error = err.Error()
		} else {
			keep(r)
			cfg.Images = sortedKeys(r.images)
		}
		cov.Configurations = append(cov.Configurations, cfg)
		for _, img := range cfg.Images {
			if _, ok := defaults.images[img]; !ok {
				found[img] = append(found[img], len(cov.Configurations))
			}
		}
		return err
	}
	singles := make([]map[string]bool, len(switches))
	for i, sw := range switches {
		singles[i] = map[string]bool{sw.Path: !sw.Default}
	}
	rendered, errs := renderEach(singles, render)
	var valid []Switch
	for i, sw := range switches {
		cov.Switches = append(cov.Switches, sw.Path)
		flipped := Setting{Switch: sw.Path, Value: !sw.Default}
		if err := record("single", singles[i], rendered[i], errs[i]); err != nil {
			cov.Excluded = append(cov.Excluded, Excluded{Setting: flipped.String(), Error: err.Error()})
			continue
		}
		for _, img := range cov.Configurations[len(cov.Configurations)-1].Images {
			if _, ok := defaults.images[img]; !ok {
				needs[img] = append(needs[img], flipped.String())
			}
		}
		valid = append(valid, sw)
	}

	n := len(valid)
	def := make([]bool, n)
	for i, sw := range valid {
		def[i] = sw.Default
	}
	// settingsOf sets every switch: its default, or the value given.
	settingsOf := func(values []Value) map[string]bool {
		m := map[string]bool{}
		for i, sw := range valid {
			m[sw.Path] = def[i]
		}
		for _, v := range values {
			m[valid[v.Switch].Path] = v.On
		}
		return m
	}
	// The default and single configurations rendered, so their pairs count.
	done := [][]bool{def}
	for i := range n {
		row := slices.Clone(def)
		row[i] = !row[i]
		done = append(done, row)
	}
	// changes lists the values of a row that differ from the defaults.
	changes := func(row []bool) []Value {
		var vs []Value
		for i := range row {
			if row[i] != def[i] {
				vs = append(vs, Value{Switch: i, On: row[i]})
			}
		}
		return vs
	}
	// explained reports whether a row has every value of a known conflict.
	var forbidden [][]Value
	explained := func(row []bool) bool {
		return slices.ContainsFunc(forbidden, func(f []Value) bool {
			return !slices.ContainsFunc(f, func(v Value) bool { return row[v.Switch] != v.On })
		})
	}
	for {
		rows := Cover(n, done, forbidden)
		settings := make([]map[string]bool, len(rows))
		for k, row := range rows {
			settings[k] = settingsOf(changes(row))
		}
		results, rowErrs := renderEach(settings, render)
		newConflict := false
		for k, row := range rows {
			if record("pairwise", settings[k], results[k], rowErrs[k]) == nil {
				done = append(done, row)
				continue
			}
			if explained(row) || len(cov.Conflicts) == maxConflicts {
				continue
			}
			conflict := Isolate(changes(row), func(vs []Value) bool {
				_, err := render(overridesOf(settingsOf(vs)))
				return err != nil
			})
			_, err := render(overridesOf(settingsOf(conflict)))
			if err == nil {
				continue // it rendered this time: nothing to avoid
			}
			c := Conflict{Settings: []string{}, Error: err.Error()}
			for _, v := range conflict {
				c.Settings = append(c.Settings, Setting{Switch: valid[v.Switch].Path, Value: v.On}.String())
			}
			cov.Conflicts = append(cov.Conflicts, c)
			forbidden = append(forbidden, conflict)
			newConflict = true
		}
		// A new conflict leaves pairs uncovered: choose rows that avoid it.
		if !newConflict {
			break
		}
	}
	for k := range cov.Configurations {
		cfg := &cov.Configurations[k]
		if cfg.Error == "" || cfg.Kind != "pairwise" {
			continue
		}
		for c, f := range forbidden {
			if !slices.ContainsFunc(f, func(v Value) bool { return cfg.Settings[valid[v.Switch].Path] != v.On }) {
				cfg.Conflict = c + 1
				break
			}
		}
	}
	cov.Pairs = 2 * n * (n - 1)
	covered := map[pair]bool{}
	for _, row := range done {
		for i := range n {
			for j := i + 1; j < n; j++ {
				covered[pair{i, j, row[i], row[j]}] = true
			}
		}
	}
	cov.Covered = len(covered)

	defaultOf := map[string]bool{}
	for _, sw := range switches {
		defaultOf[sw.Path] = sw.Default
	}
	for _, img := range sortedKeys(found) {
		first := cov.Configurations[found[img][0]-1].Settings
		example := []string{}
		for _, sw := range sortedKeys(first) {
			if first[sw] != defaultOf[sw] {
				example = append(example, Setting{Switch: sw, Value: first[sw]}.String())
			}
		}
		cov.Dependent = append(cov.Dependent, DependentImage{
			Image: img, Needs: append([]string{}, needs[img]...), Example: example, Configurations: found[img],
		})
	}
	return cov
}

// renderEach renders configurations a few at a time, as helm template uses
// about one CPU, and returns what each rendered, in order.
func renderEach(settings []map[string]bool, render func(map[string]string) (*rendering, error)) ([]*rendering, []error) {
	rendered, errs := make([]*rendering, len(settings)), make([]error, len(settings))
	sem := make(chan struct{}, min(runtime.GOMAXPROCS(0), 8))
	var wg sync.WaitGroup
	for i, s := range settings {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			rendered[i], errs[i] = render(overridesOf(s))
		})
	}
	wg.Wait()
	return rendered, errs
}

// overridesOf gives switch settings as --set values.
func overridesOf(settings map[string]bool) map[string]string {
	o := make(map[string]string, len(settings))
	for sw, v := range settings {
		o[sw] = strconv.FormatBool(v)
	}
	return o
}

// chartSwitches reads a chart's feature switches with helm.
func chartSwitches(ctx context.Context, in Input, path string) ([]Switch, error) {
	values, err := helmShow(ctx, in, "values", path)
	if err != nil {
		return nil, err
	}
	meta, err := helmShow(ctx, in, "chart", path)
	if err != nil {
		return nil, err
	}
	var chart struct {
		Dependencies []struct {
			Condition string `json:"condition"`
		} `json:"dependencies"`
	}
	if err := yaml.Unmarshal(meta, &chart); err != nil {
		return nil, fmt.Errorf("read Chart.yaml: %w", err)
	}
	var conditions []string
	for _, dep := range chart.Dependencies {
		if dep.Condition != "" {
			conditions = append(conditions, dep.Condition)
		}
	}
	switches, err := Switches(values, conditions)
	if err != nil {
		return nil, fmt.Errorf("read the chart's values: %w", err)
	}
	return switches, nil
}

func helmShow(ctx context.Context, in Input, what, path string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, in.HelmBin, "show", what, path)
	cmd.Dir = in.Drill.Dir
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("helm show %s: %s", what, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

func canonical(img string) string {
	if parsed, err := mirror.Parse(img); err == nil {
		return parsed.String()
	}
	return img
}

// render runs `helm template` for the chart with its values, for the
// drill's release, namespace and Kubernetes version.
func render(ctx context.Context, in Input, ref spec.ChartRef, path string, overrides map[string]string) (string, error) {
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
	// A configuration's switches come last, so they win over the drill's.
	switches := make([]string, 0, len(overrides))
	for k := range overrides {
		switches = append(switches, k)
	}
	sort.Strings(switches)
	for _, k := range switches {
		args = append(args, "--set", k+"="+overrides[k])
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

func sortedKeys[V any](m map[string]V) []string {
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
	r.passedText(p)
	r.releasesText(p)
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
	r.overrideText(p)
	if c := r.Coverage; c != nil {
		rendered := 0
		for _, cfg := range c.Configurations {
			if cfg.Error == "" {
				rendered++
			}
		}
		varied := len(c.Switches) - len(c.Excluded)
		switch {
		case len(c.Switches) == 0:
			p("\nConfiguration coverage: the chart has no feature switches (boolean \"enabled\" values or dependency conditions) to vary.\n")
		case varied < 2:
			p("\nConfiguration coverage: %d feature switch%s, %d configuration%s, %d rendered: each switch flipped on its own.\n",
				len(c.Switches), switchPlural(len(c.Switches)), len(c.Configurations), plural(len(c.Configurations)), rendered)
		default:
			p("\nConfiguration coverage: %d feature switch%s, %d configuration%s, %d rendered: each switch flipped on its own, then every pair of settings of the %d that render.\n",
				len(c.Switches), switchPlural(len(c.Switches)), len(c.Configurations), plural(len(c.Configurations)), rendered, varied)
			p("  %d of the %d pairs of settings rendered.\n", c.Covered, c.Pairs)
		}
		for _, e := range c.Excluded {
			p("  - %s doesn't render on its own, so it stays at its default: %s\n", e.Setting, oneLine(e.Error))
		}
		for _, conflict := range c.Conflicts {
			p("  - %s don't render together: %s\n", andList(conflict.Settings), oneLine(conflict.Error))
		}
		more := 0
		for _, cfg := range c.Configurations {
			if cfg.Error != "" && cfg.Kind == "pairwise" && cfg.Conflict == 0 {
				more++
			}
		}
		if more > 0 {
			p("  - %d more configuration%s didn't render; --json has their errors.\n", more, plural(more))
		}
		switch {
		case len(c.Dependent) == 0 && len(c.Configurations) > 0:
			p("  ✓ Every configuration renders the same images as the default.\n")
		case len(c.Dependent) > 0:
			p("  Images only some configurations render:\n")
			for _, dep := range c.Dependent {
				why := fmt.Sprintf("needs a combination of settings, such as %s", strings.Join(dep.Example, ", "))
				if len(dep.Needs) > 0 {
					why = "needs " + strings.Join(dep.Needs, " or ")
				}
				state := "in the bundle"
				if !dep.InBundle {
					state = "not in the bundle"
				}
				p("  - %s · %s · %s\n", dep.Image, why, state)
			}
		}
	}
	p("\nThis check reads rendered manifests only. Images chosen at runtime that aren't passed in a variable or flag named for an image, such as most that operators create, and network calls need a drill: gapdrill run.\n")
}

func (r *Result) passedText(p func(string, ...any)) {
	var missing []Passed
	for _, pi := range r.Passed {
		if !pi.InBundle {
			missing = append(missing, pi)
		}
	}
	n := len(r.Passed)
	switch {
	case n == 0:
	case len(missing) == 0:
		p("\n✓ The %d image%s containers pass to their programs %s in the bundle too.\n", n, plural(n), map[bool]string{true: "is", false: "are"}[n == 1])
	default:
		which := fmt.Sprintf("%d of the %d images", len(missing), n)
		if len(missing) == n {
			which = fmt.Sprintf("The %d image%s", n, plural(n))
		}
		p("\n⚠ %s containers pass to their programs %s in the bundle. The programs start them at runtime, depending on their settings; --require-passed-images fails the check on them:\n",
			which, map[bool]string{true: "isn't", false: "aren't"}[len(missing) == 1])
		for _, m := range missing {
			p("  - %s · %s\n", m.Image, strings.Join(m.Workloads, ", "))
		}
	}
}

func (r *Result) releasesText(p func(string, ...any)) {
	if r.Releases == nil {
		if n := r.Unfollowed; n > 0 {
			p("\nThe chart%s deploy%s %d release%s through Flux HelmReleases or Argo CD Applications, whose images this check doesn't see. To render their charts too: --follow-releases\n",
				plural(len(r.Charts)), map[bool]string{true: "s", false: ""}[len(r.Charts) == 1], n, plural(n))
		}
		return
	}
	if len(r.Releases) == 0 {
		p("\nFollowed releases: the chart%s deploy%s no Flux HelmReleases or Argo CD Applications.\n",
			plural(len(r.Charts)), map[bool]string{true: "s", false: ""}[len(r.Charts) == 1])
		return
	}
	var failed, skipped, sometimes int
	for _, rel := range r.Releases {
		switch {
		case rel.Error != "":
			failed++
		case rel.Skipped != "":
			skipped++
		}
		if rel.FailedConfigurations > 0 {
			sometimes++
		}
	}
	n := len(r.Releases)
	p("\nFollowed releases (%d), rendered with the values the chart%s give%s them; their images are checked above:\n",
		n, plural(len(r.Charts)), map[bool]string{true: "s", false: ""}[len(r.Charts) == 1])
	for _, rel := range r.Releases {
		switch {
		case rel.Error != "":
			p("  ✗ %s couldn't be rendered: %s\n", rel.Owner, oneLine(rel.Error))
		case rel.Skipped != "":
			p("  ⚠ %s isn't followed: %s\n", rel.Owner, rel.Skipped)
		default:
			only := ""
			if rel.Optional {
				only = " · only in other configurations"
			}
			p("  - %s · %s · %d workload%s%s\n", rel.Owner, rel.Source, rel.Workloads, plural(rel.Workloads), only)
		}
		if n := rel.FailedConfigurations; n > 0 {
			p("    ⚠ didn't render in %d other configuration%s: %s\n", n, plural(n), oneLine(rel.ConfigurationError))
		}
		if rel.Note != "" {
			p("    note: %s\n", rel.Note)
		}
	}
	if failed > 0 {
		p("  %d release%s couldn't be rendered, so %s images aren't checked.\n", failed, plural(failed), map[bool]string{true: "its", false: "their"}[failed == 1])
	}
	if skipped > 0 {
		p("  %d release%s %s followed, so %s images aren't checked: gapdrill run sees them.\n", skipped, plural(skipped),
			map[bool]string{true: "isn't", false: "aren't"}[skipped == 1], map[bool]string{true: "its", false: "their"}[skipped == 1])
	}
	if sometimes > 0 {
		p("  %d release%s didn't render in some other configurations, which need values a site would give; %s images in those aren't checked.\n",
			sometimes, plural(sometimes), map[bool]string{true: "its", false: "their"}[sometimes == 1])
	}
}

func (r *Result) overrideText(p func(string, ...any)) {
	o := r.Override
	if o == nil {
		if n := len(r.RegistryValues); n > 0 {
			p("\nA site can point images at its own registry with %d value%s, such as %s. To check that they move every image: --registry-override auto\n",
				n, plural(n), sortedKeys(r.RegistryValues)[0])
		}
		return
	}
	switch n := len(o.Set); {
	case n == 0:
		p("\nRegistry override: the chart%s %s no registry or image repository values, so every image keeps its registry.\n",
			plural(len(r.Charts)), map[bool]string{true: "has", false: "have"}[len(r.Charts) == 1])
	case n <= 4:
		p("\nRegistry override: %s.\n", andList(o.Set))
	default:
		p("\nRegistry override: %d values pointed at %s, such as %s (--json lists them).\n", n, o.Registry, o.Set[0])
	}
	if o.Configurations > 1 {
		p("  Rendered in %d configurations: the default and every pairwise one that renders.\n", o.Configurations)
	}
	if n := len(o.Joined); n > 0 {
		p("  Left out %s: the chart%s join%s %s to a registry value, and setting both names the registry twice.\n",
			andList(o.Joined), plural(len(r.Charts)), map[bool]string{true: "s", false: ""}[len(r.Charts) == 1],
			map[bool]string{true: "it", false: "them"}[n == 1])
	}
	if o.Error != "" {
		p("⚠ The chart%s didn't render with the override: %s\n", plural(len(r.Charts)), oneLine(o.Error))
		return
	}
	if len(o.NotMoved) == 0 && len(o.Doubled) == 0 {
		p("✓ Every image the chart%s render%s moves to the site's registry.\n", plural(len(r.Charts)), map[bool]string{true: "s", false: ""}[len(r.Charts) == 1])
		return
	}
	if n := len(o.NotMoved); n > 0 {
		p("✗ %d of %d image%s still name%s another registry, so a site that serves images only from its own registry can't pull %s:\n",
			n, o.Images, plural(o.Images), map[bool]string{true: "s", false: ""}[n == 1], map[bool]string{true: "it", false: "them"}[n == 1])
		for _, m := range o.NotMoved {
			p("  - %s · %s\n", m.Image, strings.Join(m.Workloads, ", "))
		}
	}
	if n := len(o.Doubled); n > 0 {
		p("✗ %d image%s name%s the site's registry twice, so no registry can serve %s. The chart%s join%s a registry value and a repository value that both name it; set only one:\n",
			n, plural(n), map[bool]string{true: "s", false: ""}[n == 1], map[bool]string{true: "it", false: "them"}[n == 1],
			plural(len(r.Charts)), map[bool]string{true: "s", false: ""}[len(r.Charts) == 1])
		for _, m := range o.Doubled {
			p("  - %s · %s\n", m.Image, strings.Join(m.Workloads, ", "))
		}
	}
}

// oneLine fits a render error, which Helm may spread over many lines, on
// one line of at most 240 characters.
func oneLine(msg string) string {
	msg = strings.Join(strings.Fields(msg), " ")
	if r := []rune(msg); len(r) > 240 {
		msg = string(r[:239]) + "…"
	}
	return msg
}

// andList joins items as "a and b" or "a, b and c".
func andList(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

func switchPlural(n int) string {
	if n == 1 {
		return ""
	}
	return "es"
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
