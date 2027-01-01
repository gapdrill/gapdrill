// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"io"
	"log"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	testregistry "github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/gapdrill/gapdrill/internal/check"
	"github.com/gapdrill/gapdrill/internal/mirror"
	"github.com/gapdrill/gapdrill/internal/registry"
)

// A registry override drill serves each bundle image under the site
// registry's names for it, and maps what the nodes pulled back to the
// bundle's names. Two images that move to the same name leave it to the
// first, with a warning.
func TestServeAsSite(t *testing.T) {
	srv := httptest.NewServer(testregistry.New(testregistry.Logger(log.New(io.Discard, "", 0))))
	defer srv.Close()
	r := &run{registry: &registry.Registry{HostAddr: strings.TrimPrefix(srv.URL, "http://")}, override: map[string]string{}}
	site := check.OverrideRegistry
	digests := map[string]string{}
	for _, ref := range []string{"busybox:1.37.0", "quay.io/library/busybox:1.37.0"} {
		img, err := mirror.Parse(ref)
		if err != nil {
			t.Fatal(err)
		}
		random, err := random.Image(64, 1)
		if err != nil {
			t.Fatal(err)
		}
		dst, err := name.ParseReference(img.MirrorReference(r.registry.HostAddr))
		if err != nil {
			t.Fatal(err)
		}
		if err := remote.Write(dst, random); err != nil {
			t.Fatal(err)
		}
		d, _ := random.Digest()
		digests[img.String()] = d.String()
		if err := r.serveAsSite(t.Context(), img, d.String()); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]string{
		site + "/library/busybox:1.37.0":           "docker.io/library/busybox:1.37.0",
		site + "/docker.io/library/busybox:1.37.0": "docker.io/library/busybox:1.37.0",
		site + "/busybox:1.37.0":                   "docker.io/library/busybox:1.37.0",
		site + "/quay.io/library/busybox:1.37.0":   "quay.io/library/busybox:1.37.0",
	}
	if !reflect.DeepEqual(r.siteImages, want) {
		t.Errorf("served %v", r.siteImages)
	}
	if !reflect.DeepEqual(r.bundleWarnings, []string{"docker.io/library/busybox:1.37.0 and quay.io/library/busybox:1.37.0 both move to " + site + "/library/busybox:1.37.0; the site registry serves docker.io/library/busybox:1.37.0"}) {
		t.Errorf("warnings %v", r.bundleWarnings)
	}
	// The site registry serves the first image's manifest under its names.
	for ref, bundle := range want {
		img, _ := mirror.Parse(ref)
		got, err := remote.Get(mustRef(t, img.MirrorReference(r.registry.HostAddr)))
		if err != nil || got.Digest.String() != digests[bundle] {
			t.Errorf("%s: %v, %v, want %s", ref, got, err, digests[bundle])
		}
	}
	for in, out := range map[string]string{
		site + "/busybox:1.37.0": "docker.io/library/busybox:1.37.0",
		site + "/library/busybox@" + digests["docker.io/library/busybox:1.37.0"]: "docker.io/library/busybox@" + digests["docker.io/library/busybox:1.37.0"],
		site + "/quay.io/library/busybox:2":                                      "quay.io/library/busybox:2",
		site + "/acme/unknown:1":                                                 site + "/acme/unknown:1",
		"docker.io/library/busybox:1.37.0":                                       "docker.io/library/busybox:1.37.0",
		"Not A Reference":                                                        "Not A Reference",
	} {
		if got := r.bundleName(in); got != out {
			t.Errorf("bundleName(%q) = %q, want %q", in, got, out)
		}
	}
	if got := r.servedRegistries(); !reflect.DeepEqual(got, []string{site}) {
		t.Errorf("served registries: %v", got)
	}
	// A drill with mirrors serves the bundle's registries only, under their
	// own names.
	plain := &run{}
	if got := plain.bundleName(site + "/busybox:1.37.0"); got != site+"/busybox:1.37.0" {
		t.Errorf("a drill with mirrors renamed %s", got)
	}
}

func mustRef(t *testing.T, ref string) name.Reference {
	t.Helper()
	r, err := name.ParseReference(ref)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
