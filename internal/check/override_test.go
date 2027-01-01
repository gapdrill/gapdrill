// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package check

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestRegistryValues(t *testing.T) {
	values := []byte(`
global:
  imageRegistry: ""
image:
  registry: docker.io
  repository: bitnami/web
  tag: "1"
privateRegistry:
  registryUrl: ~
  registryUser: ~
sidecar:
  image: ghcr.io/acme/side:1
operator:
  defaultImage: quay.io/acme/op@sha256:0000000000000000000000000000000000000000000000000000000000000001
  helperRepository: localhost:5000/acme/helper
  pinnedImage: quay.io/acme/pinned:2@sha256:0000000000000000000000000000000000000000000000000000000000000002
kafka:
  schemaRegistry: http://schema:8081
chart:
  repository: https://charts.example.com
blank:
  repository: ""
templated:
  image: "{{ .Values.x }}"
list:
  - image: {registry: docker.io}
"dotted.key":
  registry: docker.io
replicas: 2
`)
	got, err := RegistryValues(values)
	want := map[string]string{
		"global.imageRegistry":        OverrideRegistry,
		"image.registry":              OverrideRegistry,
		"image.repository":            OverrideRegistry + "/bitnami/web",
		"privateRegistry.registryUrl": OverrideRegistry,
		"sidecar.image":               OverrideRegistry + "/acme/side:1",
		"operator.defaultImage":       OverrideRegistry + "/acme/op@sha256:0000000000000000000000000000000000000000000000000000000000000001",
		"operator.helperRepository":   OverrideRegistry + "/acme/helper",
		"operator.pinnedImage":        OverrideRegistry + "/acme/pinned@sha256:0000000000000000000000000000000000000000000000000000000000000002",
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, %v\nwant %v", got, err, want)
	}
	if _, err := RegistryValues([]byte("a: [")); err == nil {
		t.Error("invalid YAML should be an error")
	}
	if got, err := RegistryValues(nil); err != nil || len(got) != 0 {
		t.Errorf("no values.yaml: %v, %v", got, err)
	}
}

func TestOverrideSet(t *testing.T) {
	found := map[string]string{"global.imageRegistry": OverrideRegistry, "image.repository": OverrideRegistry + "/acme/web"}
	if got := overrideSet([]string{"auto"}, found); !reflect.DeepEqual(got, found) {
		t.Errorf("auto: %v", got)
	}
	got := overrideSet([]string{"image.repository", "site.registry"}, found)
	want := map[string]string{"image.repository": OverrideRegistry + "/acme/web", "site.registry": OverrideRegistry}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("named values: %v, want %v", got, want)
	}
}

// An image that names the registry twice is moved, but no registry serves
// it; an image that keeps another registry, or isn't a reference, isn't.
func TestNotMoved(t *testing.T) {
	site := OverrideRegistry
	out, doubled := notMoved(map[string][]string{
		site + "/acme/web:1":               {"Deployment web"},
		site + "/quay.io/acme/op:1":        {"Deployment op"},
		site + "/" + site + "/acme/db:1":   {"StatefulSet db"},
		"quay.io/acme/side:1":              {"Deployment side"},
		"Not A Reference":                  {"Job bad"},
		"registry.gapdrill.invalid.x/a:1":  {"Job near"},
		site + "/registry.gapdrill/acme:1": {"Job other"},
		site + "/" + site + "ity/acme:1":   {"Job prefix"},
	})
	want := []Image{{Image: "Not A Reference", Workloads: []string{"Job bad"}}, {Image: "quay.io/acme/side:1", Workloads: []string{"Deployment side"}},
		{Image: "registry.gapdrill.invalid.x/a:1", Workloads: []string{"Job near"}}}
	if !reflect.DeepEqual(out, want) || !reflect.DeepEqual(doubled, []Image{{Image: site + "/" + site + "/acme/db:1", Workloads: []string{"StatefulSet db"}}}) {
		t.Errorf("got %v and %v", out, doubled)
	}
	if out, doubled := notMoved(nil); out == nil || len(out) != 0 || doubled != nil {
		t.Errorf("no images: %v, %v", out, doubled)
	}
}

func TestJoinedValues(t *testing.T) {
	site := OverrideRegistry
	set := map[string]string{
		"global.imageRegistry": site,
		"image.registry":       site,
		"image.repository":     site + "/bitnami/web",
		"db.image":             site + "/bitnami/db:2",
		"other.repository":     site + "/acme/other",
		"web.repository":       site + "/web",
	}
	doubled := []Image{
		{Image: site + "/" + site + "/bitnami/web:1"},
		{Image: site + "/" + site + "/" + site + "/bitnami/db:2"},
		{Image: site + "/" + site + "/acme/other-two:1"},
	}
	if got := joinedValues(set, doubled); !reflect.DeepEqual(got, []string{"db.image", "image.repository"}) {
		t.Errorf("got %v", got)
	}
	for _, img := range []string{
		site + "/" + site + "/bitnami/db:3",                    // another tag
		site + "/" + site + "/acme-" + site + "/bitnami/web:1", // not after a registry
		site + "/" + site + "/" + site + ":1",                  // named like the registry
	} {
		if got := joinedValues(set, []Image{{Image: img}}); got != nil {
			t.Errorf("%s: %v", img, got)
		}
	}
}

func TestJoinedAlike(t *testing.T) {
	site := OverrideRegistry
	set := map[string]string{
		"image.registry":                     site,
		"image.repository":                   site + "/bitnami/web",
		"metrics.image.registry":             site,
		"metrics.image.repository":           site + "/bitnami/exporter",
		"volumePermissions.image.registry":   "docker.io",
		"volumePermissions.image.repository": site + "/bitnami/os-shell",
		"sidecar.imageRegistry":              site,
		"sidecar.repository":                 site + "/acme/sidecar",
		"registry":                           site,
		"repository":                         site + "/acme/top",
		"tool.image":                         site + "/acme/tool:1",
		"tool.registry":                      site,
	}
	if got := joinedAlike(set, []string{"image.repository"}); !reflect.DeepEqual(got, []string{"metrics.image.repository", "repository"}) {
		t.Errorf("got %v", got)
	}
	// A top-level joined value has the same shape as any other.
	if got := joinedAlike(set, []string{"repository"}); !reflect.DeepEqual(got, []string{"image.repository", "metrics.image.repository"}) {
		t.Errorf("a top-level joined value: %v", got)
	}
	// The registry value beside a joined one may have another name.
	set["proxy.imageRegistry"], set["proxy.repository"] = site, site+"/acme/proxy"
	if got := joinedAlike(set, []string{"sidecar.repository"}); !reflect.DeepEqual(got, []string{"proxy.repository"}) {
		t.Errorf("a registry value named imageRegistry: %v", got)
	}
	// A joined value with no registry value beside it shows no shape.
	if got := joinedAlike(set, []string{"other.repository"}); got != nil {
		t.Errorf("no registry value beside it: %v", got)
	}
}

func TestWithoutTag(t *testing.T) {
	for in, want := range map[string]string{
		"a/b:1":                "a/b",
		"a/b@sha256:00":        "a/b",
		"a/b:1@sha256:00":      "a/b",
		"localhost:5000/a/b":   "localhost:5000/a/b",
		"localhost:5000/a/b:1": "localhost:5000/a/b",
		"registry.example/a/b": "registry.example/a/b",
	} {
		if got := withoutTag(in); got != want {
			t.Errorf("withoutTag(%q) = %q, want %q", in, got, want)
		}
	}
}

// A subchart's values are addressed through the top chart's, under the
// dependency's alias; its global values stay global, and the top chart's
// own value wins over a subchart default at the same path.
func TestDrillRegistryValuesIncludesSubcharts(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("Chart.yaml", "apiVersion: v2\nname: web\nversion: 1.0.0\ndependencies:\n  - {name: redis-ha, alias: redis}\n")
	write("values.yaml", "image: {repository: ghcr.io/acme/web}\nredis:\n  image: {repository: docker.io/acme/redis-pinned}\n")
	write("charts/redis-ha/Chart.yaml", "apiVersion: v2\nname: redis-ha\nversion: 1.0.0\n")
	write("charts/redis-ha/values.yaml", "global: {imageRegistry: \"\"}\nimage: {repository: redis}\ntest:\n  image: koalaman/shellcheck:v0.11.0\n")
	got := drillRegistryValues([]string{dir})
	want := map[string]string{
		"image.repository":       OverrideRegistry + "/acme/web",
		"redis.image.repository": OverrideRegistry + "/acme/redis-pinned",
		"redis.test.image":       OverrideRegistry + "/koalaman/shellcheck:v0.11.0",
		"global.imageRegistry":   OverrideRegistry,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}

// A value placed like a joined one is left out unless a rendered image has
// its path, as a whole path, not the end of another.
func TestOverrideLeavesOutAlikeValues(t *testing.T) {
	site := OverrideRegistry
	found := map[string]string{
		"image.registry":   site,
		"image.repository": site + "/bitnami/web",
		"git.registry":     site,
		"git.repository":   site + "/bitnami/git",
		"ui.registry":      site,
		"ui.repository":    site + "/acme/ui:2",
	}
	renders := 0
	renderAll := func(set map[string]string) (*rendering, error) {
		renders++
		web := site + "/bitnami/web:1"
		if v, ok := set["image.repository"]; ok {
			web = site + "/" + v + ":1"
		}
		ui := "docker.io/acme/ui:1"
		if v, ok := set["ui.repository"]; ok {
			ui = withoutTag(v) + ":1" // this chart ignores ui.registry, and sets the tag itself
		}
		images := map[string][]string{web: {"Deployment web"}, ui: {"Deployment ui"}, site + "/acme-bitnami/git:1": {"Job other"}}
		return &rendering{images: images}, nil
	}
	o := override([]string{"auto"}, found, renderAll, false, nil)
	if renders != 2 || len(o.NotMoved) != 0 || len(o.Doubled) != 0 || !reflect.DeepEqual(o.Joined, []string{"git.repository", "image.repository"}) ||
		!reflect.DeepEqual(o.Set, []string{"git.registry=" + site, "image.registry=" + site, "ui.registry=" + site, "ui.repository=" + site + "/acme/ui:2"}) {
		t.Errorf("%d renders, %+v", renders, o)
	}
}
