// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

// Package chartimages reads the images a chart declares with the
// helm.sh/images annotation (HIP-0015) and compares them with the images a
// release's workloads used.
package chartimages

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/gapdrill/gapdrill/internal/mirror"
)

// Annotation is the Chart.yaml annotation HIP-0015 defines.
const Annotation = "helm.sh/images"

// ArtifactHubAnnotation is Artifact Hub's older annotation in the same format,
// which many published charts carry. It's read when Annotation isn't set.
const ArtifactHubAnnotation = "artifacthub.io/images"

// Image is one entry of the annotation. Fields HIP-0015 doesn't define, such
// as Artifact Hub's "whitelisted", are ignored.
type Image struct {
	Name       string `json:"name"`
	Image      string `json:"image"`
	Dependency string `json:"dependency,omitempty"`
}

// Parse reads the annotation's value the way Helm's proposed parser does
// (helm/helm#32742): a YAML list whose entries need a name and an image.
func Parse(value string) ([]Image, error) { return parse(Annotation, value) }

func parse(annotation, value string) ([]Image, error) {
	var images []*Image
	if err := yaml.Unmarshal([]byte(value), &images); err != nil {
		return nil, fmt.Errorf("annotation %q is not a valid list of images: %w", annotation, err)
	}
	out := make([]Image, 0, len(images))
	for _, img := range images {
		if img == nil {
			return nil, fmt.Errorf("annotation %q has an empty entry", annotation)
		}
		img.Name, img.Image, img.Dependency = strings.TrimSpace(img.Name), strings.TrimSpace(img.Image), strings.TrimSpace(img.Dependency)
		switch {
		case img.Name == "":
			return nil, fmt.Errorf("annotation %q: image %q must have a name", annotation, img.Image)
		case img.Image == "":
			return nil, fmt.Errorf("annotation %q: image %q must have an image reference", annotation, img.Name)
		}
		out = append(out, *img)
	}
	return out, nil
}

// Chart is what one chart, or a chart it depends on, declares.
type Chart struct {
	// Name is the chart's name, with its parents for a subchart
	// ("web/charts/redis").
	Name string
	// Annotated is true when the chart has the annotation, or Artifact Hub's.
	Annotated bool
	// Source is the annotation the images came from.
	Source string
	Images []Image
	// Err is set when the annotation can't be read.
	Err error
	// Values is the chart's values.yaml, if it has one that fits in
	// maxValuesYAML.
	Values []byte
	// ValuesPath is where the chart's values sit in the top chart's: "" for
	// the top chart, and the dependency's alias or name for a subchart
	// ("redis", or "web.redis" one level down).
	ValuesPath string
	// keys maps each dependency's name to the key its values sit under.
	keys map[string]string
}

// maxChartYAML bounds the Chart.yaml files and subchart archives read.
const maxChartYAML = 1 << 20

// maxSubchart bounds a packaged subchart read into memory.
const maxSubchart = 64 << 20

// maxValuesYAML bounds the values.yaml files read; a larger one is skipped.
const maxValuesYAML = 8 << 20

// Read returns what a chart and its subcharts declare. path is a chart
// directory or a packaged chart (.tgz).
func Read(path string) ([]Chart, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if st.IsDir() {
		return readDir(path, nil)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readArchive(f, nil)
}

func readDir(dir string, parent *Chart) ([]Chart, error) {
	b, err := readLimited(filepath.Join(dir, "Chart.yaml"))
	if err != nil {
		return nil, err
	}
	top := parseChart(b, parent)
	if v, err := os.ReadFile(filepath.Join(dir, "values.yaml")); err == nil && len(v) <= maxValuesYAML {
		top.Values = v
	}
	charts := []Chart{top}
	entries, err := os.ReadDir(filepath.Join(dir, "charts"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, e := range entries {
		sub := filepath.Join(dir, "charts", e.Name())
		var more []Chart
		switch {
		case e.IsDir():
			more, err = readDir(sub, &top)
		case strings.HasSuffix(e.Name(), ".tgz"):
			var f *os.File
			if f, err = os.Open(sub); err == nil {
				more, err = readArchive(f, &top)
				f.Close()
			}
		default:
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("subchart %s: %w", e.Name(), err)
		}
		charts = append(charts, more...)
	}
	return charts, nil
}

// readArchive reads a packaged chart: <chart>/Chart.yaml, and subcharts as
// <chart>/charts/<sub>/... or <chart>/charts/<sub>.tgz.
func readArchive(r io.Reader, parent *Chart) ([]Chart, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	files := map[string][]byte{}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		name := path.Clean(strings.TrimPrefix(h.Name, "./"))
		if h.Typeflag != tar.TypeReg || !wanted(name) {
			continue
		}
		limit := int64(maxChartYAML)
		switch {
		case strings.HasSuffix(name, ".tgz"):
			limit = maxSubchart
		case path.Base(name) == "values.yaml":
			if h.Size > maxValuesYAML {
				continue // only suggests values to set
			}
			limit = maxValuesYAML
		}
		if h.Size > limit {
			return nil, fmt.Errorf("%s exceeds %d bytes", name, limit)
		}
		b, err := io.ReadAll(io.LimitReader(tr, limit))
		if err != nil {
			return nil, err
		}
		files[name] = b
	}
	var root string
	for name := range files {
		if path.Base(name) == "Chart.yaml" && strings.Count(name, "/") == 1 {
			if root != "" {
				return nil, errors.New("more than one chart at the archive's root")
			}
			root = path.Dir(name)
		}
	}
	if root == "" {
		return nil, errors.New("no Chart.yaml at the archive's root")
	}
	return chartAt(files, root, parent)
}

// wanted reports whether an archive member is a Chart.yaml, a values.yaml
// or a packaged subchart.
func wanted(name string) bool {
	base := path.Base(name)
	return base == "Chart.yaml" || base == "values.yaml" || (strings.HasSuffix(base, ".tgz") && path.Base(path.Dir(name)) == "charts")
}

// chartAt reads the chart whose files are under root in an archive, then its
// subcharts: packaged ones (root/charts/<sub>.tgz) and unpacked ones
// (root/charts/<sub>/Chart.yaml).
func chartAt(files map[string][]byte, root string, parent *Chart) ([]Chart, error) {
	top := parseChart(files[root+"/Chart.yaml"], parent)
	top.Values = files[root+"/values.yaml"]
	charts := []Chart{top}
	prefix := root + "/charts/"
	var packaged, unpacked []string
	for name := range files {
		rel, ok := strings.CutPrefix(name, prefix)
		if !ok {
			continue
		}
		switch {
		case !strings.Contains(rel, "/") && strings.HasSuffix(rel, ".tgz"):
			packaged = append(packaged, name)
		case strings.Count(rel, "/") == 1 && path.Base(rel) == "Chart.yaml":
			unpacked = append(unpacked, prefix+path.Dir(rel))
		}
	}
	sort.Strings(packaged)
	sort.Strings(unpacked)
	for _, name := range packaged {
		more, err := readArchive(bytes.NewReader(files[name]), &top)
		if err != nil {
			return nil, fmt.Errorf("subchart %s: %w", path.Base(name), err)
		}
		charts = append(charts, more...)
	}
	for _, dir := range unpacked {
		more, err := chartAt(files, dir, &top)
		if err != nil {
			return nil, err
		}
		charts = append(charts, more...)
	}
	return charts, nil
}

func parseChart(b []byte, parent *Chart) Chart {
	var md struct {
		Name         string            `json:"name"`
		Annotations  map[string]string `json:"annotations"`
		Dependencies []struct {
			Name  string `json:"name"`
			Alias string `json:"alias"`
		} `json:"dependencies"`
	}
	c := Chart{}
	if err := yaml.Unmarshal(b, &md); err != nil {
		c.Err = fmt.Errorf("read Chart.yaml: %w", err)
		return c
	}
	c.Name = md.Name
	if parent != nil {
		c.Name = parent.Name + "/charts/" + md.Name
		key := md.Name
		if k, ok := parent.keys[md.Name]; ok {
			key = k
		}
		c.ValuesPath = key
		if parent.ValuesPath != "" {
			c.ValuesPath = parent.ValuesPath + "." + key
		}
	}
	c.keys = map[string]string{}
	for _, d := range md.Dependencies {
		if _, ok := c.keys[d.Name]; !ok && d.Alias != "" {
			c.keys[d.Name] = d.Alias // the first alias; a chart used twice keeps one
		}
	}
	for _, key := range []string{Annotation, ArtifactHubAnnotation} {
		if value, ok := md.Annotations[key]; ok {
			c.Annotated, c.Source = true, key
			c.Images, c.Err = parse(key, value)
			break
		}
	}
	return c
}

func readLimited(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxChartYAML+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxChartYAML {
		return nil, fmt.Errorf("%s exceeds %d bytes", path, maxChartYAML)
	}
	return b, nil
}

// Comparison is how the declared images and the used ones differ.
type Comparison struct {
	// Undeclared maps each used image no annotation declares to the
	// workloads that used it.
	Undeclared map[string][]string
	// NotUsed lists declared images no workload used.
	NotUsed []string
	// Invalid lists declared references that aren't image references.
	Invalid []string
}

// Compare matches used images (canonical reference → workloads) with the
// declared ones. A used image matches a declared one with the same registry
// and repository and the same tag or digest.
func Compare(declared []Image, used map[string][]string) Comparison {
	type key struct{ repo, ref string }
	have := map[key]bool{}
	var decl []mirror.Image
	c := Comparison{Undeclared: map[string][]string{}}
	for _, d := range declared {
		img, err := mirror.Parse(d.Image)
		if err != nil {
			c.Invalid = append(c.Invalid, d.Image)
			continue
		}
		decl = append(decl, img)
		repo := img.Registry + "/" + img.Repository
		for _, ref := range []string{img.Tag, img.Digest} {
			if ref != "" {
				have[key{repo, ref}] = true
			}
		}
	}
	usedKeys := map[key]bool{}
	for ref, workloads := range used {
		img, err := mirror.Parse(ref)
		if err != nil {
			continue
		}
		repo := img.Registry + "/" + img.Repository
		matched := false
		for _, r := range []string{img.Tag, img.Digest} {
			if r != "" {
				usedKeys[key{repo, r}] = true
				matched = matched || have[key{repo, r}]
			}
		}
		if !matched {
			c.Undeclared[ref] = workloads
		}
	}
	seen := map[string]bool{}
	for _, img := range decl {
		repo := img.Registry + "/" + img.Repository
		if (img.Tag != "" && usedKeys[key{repo, img.Tag}]) || (img.Digest != "" && usedKeys[key{repo, img.Digest}]) {
			continue
		}
		if s := img.String(); !seen[s] {
			seen[s] = true
			c.NotUsed = append(c.NotUsed, s)
		}
	}
	sort.Strings(c.NotUsed)
	sort.Strings(c.Invalid)
	return c
}

// AnnotationFor renders images as a helm.sh/images annotation, ready to paste
// into Chart.yaml. Each entry is named after its repository's last element.
func AnnotationFor(images []string) string {
	var b strings.Builder
	b.WriteString("annotations:\n  " + Annotation + ": |\n")
	for _, ref := range images {
		name := ref
		if img, err := mirror.Parse(ref); err == nil {
			name = path.Base(img.Repository)
		}
		fmt.Fprintf(&b, "    - name: %s\n      image: %s\n", name, ref)
	}
	return b.String()
}

// Fetch returns a local path to a chart: the chart itself when it's on disk
// relative to dir, or a packaged copy that helm pulls into dest. Pulling
// needs the network, which the host has.
func Fetch(ctx context.Context, helmBin, dir, chart, version, dest string) (string, error) {
	if !strings.Contains(chart, "://") {
		p := chart
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	if helmBin == "" {
		return "", errors.New("it isn't on disk, and helm isn't on PATH to pull it")
	}
	args := []string{"pull", chart, "--destination", dest}
	if version != "" {
		args = append(args, "--version", version)
	}
	cmd := exec.CommandContext(ctx, helmBin, args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("helm pull: %s", strings.TrimSpace(string(out)))
	}
	pulled, err := filepath.Glob(filepath.Join(dest, "*.tgz"))
	if err != nil || len(pulled) != 1 {
		return "", fmt.Errorf("helm pull wrote %d chart archives", len(pulled))
	}
	return pulled[0], nil
}
