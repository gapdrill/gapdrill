// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gapdrill/gapdrill/internal/check"
	"github.com/gapdrill/gapdrill/internal/report"
	"github.com/gapdrill/gapdrill/internal/spec"
)

// A registry override drill sets the values gapdrill check finds: with
// auto, not the repository values the chart joins to a registry value.
func TestLoadOverride(t *testing.T) {
	dir, bin := t.TempDir(), t.TempDir()
	write := func(path, content string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir, "web", "Chart.yaml"), "apiVersion: v2\nname: web\nversion: 1.0.0\n", 0o644)
	write(filepath.Join(dir, "web", "values.yaml"), "global: {imageRegistry: \"\"}\nimage: {registry: docker.io, repository: bitnami/web}\n", 0o644)
	// Like Bitnami's charts: the registry is joined to the repository.
	write(filepath.Join(bin, "helm"), `#!/bin/sh
[ "$1" = template ] || exit 0
[ -n "$FAIL" ] && case " $* " in *registry.gapdrill.invalid*) echo "Error: bad registry" >&2; exit 1 ;; esac
reg=docker.io repo=bitnami/web prev=
for a in "$@"; do
  if [ "$prev" = --set ]; then
    case "$a" in
    global.imageRegistry=*|image.registry=*) reg=${a#*=} ;;
    image.repository=*) repo=${a#*=} ;;
    esac
  fi
  prev=$a
done
printf 'kind: Deployment\nmetadata: {name: web}\nspec: {template: {spec: {containers: [{name: web, image: "%s/%s:1"}]}}}\n' "$reg" "$repo"
`, 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	drill := &spec.Drill{Release: spec.Release{Chart: "./web", Name: "web", Namespace: "web"}, Dir: dir}
	site := check.OverrideRegistry

	r := &run{o: Options{RegistryOverride: []string{"auto"}}, drill: drill}
	if err := r.loadOverride(t.Context()); err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"global.imageRegistry": site, "image.registry": site}; !reflect.DeepEqual(r.override, want) {
		t.Errorf("values %v, want %v", r.override, want)
	}
	if want := (&report.RegistryOverride{Registry: site, Set: []string{"global.imageRegistry=" + site, "image.registry=" + site}, Joined: []string{"image.repository"}}); !reflect.DeepEqual(r.iso.RegistryOverride, want) {
		t.Errorf("report %+v, want %+v", r.iso.RegistryOverride, want)
	}

	// Named values are set as named.
	r = &run{o: Options{RegistryOverride: []string{"image.registry"}}, drill: drill}
	if err := r.loadOverride(t.Context()); err != nil || !reflect.DeepEqual(r.override, map[string]string{"image.registry": site}) {
		t.Errorf("named: %v, %v", r.override, err)
	}

	t.Setenv("FAIL", "1")
	r = &run{o: Options{RegistryOverride: []string{"auto"}}, drill: drill}
	if err := r.loadOverride(t.Context()); err == nil || !strings.Contains(err.Error(), "registry override: the charts don't render with the override: render chart ./web: helm template: Error: bad registry") {
		t.Errorf("a chart that doesn't render: %v", err)
	}

	t.Setenv("PATH", t.TempDir())
	r = &run{o: Options{RegistryOverride: []string{"auto"}}, drill: drill}
	if err := r.loadOverride(t.Context()); err == nil || !strings.Contains(err.Error(), "helm isn't on PATH, and a registry override renders the charts") {
		t.Errorf("no helm: %v", err)
	}
}
