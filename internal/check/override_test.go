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
