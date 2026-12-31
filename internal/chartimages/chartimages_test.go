// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package chartimages

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

func TestParse(t *testing.T) {
	// The example from HIP-0015, with Artifact Hub's extra field.
	images, err := Parse(`- name: podinfo
  image: ghcr.io/stefanprodan/podinfo:6.0.0
- name: redis
  image: docker.io/library/redis:6.0.8
  whitelisted: true
  dependency: cache
`)
	want := []Image{
		{Name: "podinfo", Image: "ghcr.io/stefanprodan/podinfo:6.0.0"},
		{Name: "redis", Image: "docker.io/library/redis:6.0.8", Dependency: "cache"},
	}
	if err != nil || !reflect.DeepEqual(images, want) {
		t.Fatalf("got %+v, %v; want %+v", images, err, want)
	}
	for _, tc := range []struct{ name, value, want string }{
		{"not a list", "image: busybox", "not a valid list"},
		{"no name", "- image: busybox:1", "must have a name"},
		{"no image", "- name: app", "must have an image reference"},
		{"blank image", "- name: app\n  image: '  '", "must have an image reference"},
		{"null entry", "- ~", "empty entry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse(tc.value); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want %q", err, tc.want)
			}
		})
	}
}

func chartYAML(name, images string) string {
	s := "apiVersion: v2\nname: " + name + "\nversion: 1.0.0\n"
	if images != "" {
		s += "annotations:\n  helm.sh/images: |\n"
		for _, line := range strings.Split(strings.TrimRight(images, "\n"), "\n") {
			s += "    " + line + "\n"
		}
	}
	return s
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// packageChart writes files as a gzipped tar, the way `helm package` does.
func packageChart(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(files[name]))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(files[name])); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func summary(charts []Chart) []string {
	var out []string
	for _, c := range charts {
		s := c.Name
		for _, img := range c.Images {
			s += " " + img.Image
		}
		if !c.Annotated {
			s += " (none)"
		}
		if c.Err != nil {
			s += " error"
		}
		out = append(out, s)
	}
	return out
}

func TestReadChartDirectory(t *testing.T) {
	cache := packageChart(t, map[string]string{"cache/Chart.yaml": chartYAML("cache", "- name: redis\n  image: redis:7\n")})
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"Chart.yaml":             chartYAML("web", "- name: web\n  image: ghcr.io/acme/web:1\n"),
		"templates/x.yaml":       "kind: ConfigMap",
		"charts/db/Chart.yaml":   chartYAML("db", ""),
		"charts/cache-1.0.tgz":   string(cache),
		"charts/README.md":       "not a chart",
		"charts/db/charts/.keep": "",
	})
	charts, err := Read(dir)
	want := []string{"web ghcr.io/acme/web:1", "web/charts/cache redis:7", "web/charts/db (none)"}
	if err != nil || !reflect.DeepEqual(summary(charts), want) {
		t.Fatalf("got %q, %v; want %q", summary(charts), err, want)
	}
}

func TestReadPackagedChart(t *testing.T) {
	sub := packageChart(t, map[string]string{"queue/Chart.yaml": chartYAML("queue", "- name: nats\n  image: nats:2\n")})
	pkg := packageChart(t, map[string]string{
		"web/Chart.yaml":                chartYAML("web", "- name: web\n  image: ghcr.io/acme/web:1\n"),
		"web/templates/deployment.yaml": "kind: Deployment",
		"web/charts/queue-2.0.0.tgz":    string(sub),
		// Unpacked subcharts, more than one, as a vendored chart has them.
		"web/charts/db/Chart.yaml":                 chartYAML("db", "- name: postgres\n  image: postgres:16\n"),
		"web/charts/cache/Chart.yaml":              chartYAML("cache", "- name: redis\n  image: redis:7\n"),
		"web/charts/cache/charts/inner/Chart.yaml": chartYAML("inner", "- bad"),
	})
	path := filepath.Join(t.TempDir(), "web-1.0.0.tgz")
	if err := os.WriteFile(path, pkg, 0o600); err != nil {
		t.Fatal(err)
	}
	charts, err := Read(path)
	want := []string{
		"web ghcr.io/acme/web:1",
		"web/charts/queue nats:2",
		"web/charts/cache redis:7",
		"web/charts/cache/charts/inner error",
		"web/charts/db postgres:16",
	}
	if err != nil || !reflect.DeepEqual(summary(charts), want) {
		t.Fatalf("got %q, %v; want %q", summary(charts), err, want)
	}
}

func TestReadRejectsNonCharts(t *testing.T) {
	dir := t.TempDir()
	if _, err := Read(dir); err == nil {
		t.Error("a directory without Chart.yaml is not a chart")
	}
	path := filepath.Join(t.TempDir(), "two.tgz")
	if err := os.WriteFile(path, packageChart(t, map[string]string{"a/Chart.yaml": chartYAML("a", ""), "b/Chart.yaml": chartYAML("b", "")}), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(path); err == nil || !strings.Contains(err.Error(), "more than one chart") {
		t.Errorf("two charts at the root: %v", err)
	}
}

func TestCompare(t *testing.T) {
	declared := []Image{
		{Name: "web", Image: "ghcr.io/acme/web:1"},
		{Name: "busybox", Image: "busybox:1.36.1"}, // short form, as charts often write it
		{Name: "pinned", Image: "ghcr.io/acme/agent@sha256:" + strings.Repeat("a", 64)},
		{Name: "unused", Image: "ghcr.io/acme/migrate:2"},
		{Name: "bad", Image: "Not A Reference"},
	}
	used := map[string][]string{
		"ghcr.io/acme/web:1":                                     {"Deployment web"},
		"docker.io/library/busybox:1.36.1":                       {"Job web-hook (Helm post-install hook)"},
		"ghcr.io/acme/agent:3@sha256:" + strings.Repeat("a", 64): {"DaemonSet agent"},
		"docker.io/library/busybox:1.37.0":                       {"CronJob cleanup"},
		"quay.io/acme/operand:5":                                 {"StatefulSet operand", "Pod scan"},
	}
	c := Compare(declared, used)
	wantUndeclared := map[string][]string{
		"docker.io/library/busybox:1.37.0": {"CronJob cleanup"},
		"quay.io/acme/operand:5":           {"StatefulSet operand", "Pod scan"},
	}
	if !reflect.DeepEqual(c.Undeclared, wantUndeclared) {
		t.Errorf("undeclared %v, want %v", c.Undeclared, wantUndeclared)
	}
	if want := []string{"ghcr.io/acme/migrate:2"}; !reflect.DeepEqual(c.NotUsed, want) {
		t.Errorf("not used %v, want %v", c.NotUsed, want)
	}
	if want := []string{"Not A Reference"}; !reflect.DeepEqual(c.Invalid, want) {
		t.Errorf("invalid %v, want %v", c.Invalid, want)
	}
}

func TestAnnotationForRoundTrips(t *testing.T) {
	refs := []string{"docker.io/library/busybox:1.37.0", "ghcr.io/acme/web@sha256:" + strings.Repeat("b", 64)}
	var chart struct {
		Annotations map[string]string `json:"annotations"`
	}
	if err := yaml.Unmarshal([]byte(AnnotationFor(refs)), &chart); err != nil {
		t.Fatal(err)
	}
	images, err := Parse(chart.Annotations[Annotation])
	want := []Image{{Name: "busybox", Image: refs[0]}, {Name: "web", Image: refs[1]}}
	if err != nil || !reflect.DeepEqual(images, want) {
		t.Fatalf("got %+v, %v; want %+v", images, err, want)
	}
}

func TestArtifactHubAnnotationIsAFallback(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"Chart.yaml": "apiVersion: v2\nname: web\nversion: 1.0.0\nannotations:\n  artifacthub.io/images: |\n    - name: web\n      image: ghcr.io/acme/web:1\n      whitelisted: true\n",
		"charts/both/Chart.yaml": "apiVersion: v2\nname: both\nversion: 1.0.0\nannotations:\n" +
			"  helm.sh/images: |\n    - name: new\n      image: ghcr.io/acme/new:2\n" +
			"  artifacthub.io/images: |\n    - name: old\n      image: ghcr.io/acme/old:1\n",
	})
	charts, err := Read(dir)
	if err != nil || len(charts) != 2 {
		t.Fatalf("got %+v, %v", charts, err)
	}
	if c := charts[0]; c.Source != ArtifactHubAnnotation || len(c.Images) != 1 || c.Images[0].Image != "ghcr.io/acme/web:1" {
		t.Errorf("Artifact Hub's annotation should be read: %+v", c)
	}
	// helm.sh/images wins when a chart has both.
	if c := charts[1]; c.Source != Annotation || len(c.Images) != 1 || c.Images[0].Image != "ghcr.io/acme/new:2" {
		t.Errorf("helm.sh/images should win: %+v", c)
	}
}

func TestFetchUsesTheChartOnDisk(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "charts", "web"), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := Fetch(t.Context(), "", dir, "charts/web", "", t.TempDir())
	if err != nil || got != filepath.Join(dir, "charts", "web") {
		t.Fatalf("Fetch = %q, %v", got, err)
	}
	// A chart that isn't on disk needs Helm to pull it.
	if _, err := Fetch(t.Context(), "", dir, "repo/web", "", t.TempDir()); err == nil {
		t.Fatal("without helm, a remote chart can't be fetched")
	}
}

// Each chart's values.yaml is read, with where its values sit in the top
// chart's: under the dependency's alias when it has one, and a level down
// for a subchart's subchart.
func TestReadValuesPaths(t *testing.T) {
	queue := packageChart(t, map[string]string{
		"queue/Chart.yaml":  "apiVersion: v2\nname: queue\nversion: 1.0.0\n",
		"queue/values.yaml": "image: {repository: nats}\n",
	})
	pkg := packageChart(t, map[string]string{
		"web/Chart.yaml":                           "apiVersion: v2\nname: web\nversion: 1.0.0\ndependencies:\n  - {name: queue, alias: jobs}\n  - {name: cache}\n",
		"web/values.yaml":                          "image: {repository: ghcr.io/acme/web}\n",
		"web/charts/queue-1.0.0.tgz":               string(queue),
		"web/charts/cache/Chart.yaml":              "apiVersion: v2\nname: cache\nversion: 1.0.0\ndependencies:\n  - {name: inner, alias: store}\n",
		"web/charts/cache/values.yaml":             "image: {repository: redis}\n",
		"web/charts/cache/charts/inner/Chart.yaml": "apiVersion: v2\nname: inner\nversion: 1.0.0\n",
	})
	path := filepath.Join(t.TempDir(), "web-1.0.0.tgz")
	if err := os.WriteFile(path, pkg, 0o600); err != nil {
		t.Fatal(err)
	}
	charts, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range charts {
		got = append(got, c.Name+" @"+c.ValuesPath+" "+strings.TrimSpace(string(c.Values)))
	}
	want := []string{
		"web @ image: {repository: ghcr.io/acme/web}",
		"web/charts/queue @jobs image: {repository: nats}",
		"web/charts/cache @cache image: {repository: redis}",
		"web/charts/cache/charts/inner @cache.store ",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}

	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"Chart.yaml":            "apiVersion: v2\nname: web\nversion: 1.0.0\n",
		"values.yaml":           "a: 1\n",
		"charts/db/Chart.yaml":  "apiVersion: v2\nname: db\nversion: 1.0.0\n",
		"charts/db/values.yaml": "b: 2\n",
	})
	if charts, err = Read(dir); err != nil || len(charts) != 2 || string(charts[0].Values) != "a: 1\n" ||
		charts[1].ValuesPath != "db" || string(charts[1].Values) != "b: 2\n" {
		t.Fatalf("a chart directory: %+v, %v", charts, err)
	}
}
