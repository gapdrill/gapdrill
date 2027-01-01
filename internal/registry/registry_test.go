// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"bytes"
	"context"
	"log"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	testregistry "github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/gapdrill/gapdrill/internal/mirror"
)

// lockedBuffer collects the test registry's log, which it writes from the
// handler goroutines.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// An alias serves the same manifest under the site registry's name, without
// uploading the layers again.
func TestAlias(t *testing.T) {
	var logs lockedBuffer
	srv := httptest.NewServer(testregistry.New(testregistry.Logger(log.New(&logs, "", 0))))
	defer srv.Close()
	reg := &Registry{HostAddr: strings.TrimPrefix(srv.URL, "http://")}
	ctx := context.Background()

	img, err := random.Image(256, 2)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := random.Index(128, 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		bundle string
		push   func(name.Reference) error
	}{
		{"docker.io/bitnami/nginx:1.29", func(ref name.Reference) error { return remote.Write(ref, img) }},
		{"quay.io/acme/multi:2", func(ref name.Reference) error { return remote.WriteIndex(ref, idx) }},
	} {
		bundle, err := mirror.Parse(c.bundle)
		if err != nil {
			t.Fatal(err)
		}
		ref, err := name.ParseReference(bundle.MirrorReference(reg.HostAddr))
		if err != nil {
			t.Fatal(err)
		}
		if err := c.push(ref); err != nil {
			t.Fatal(err)
		}
		desc, err := remote.Get(ref)
		if err != nil {
			t.Fatal(err)
		}
		logs.mu.Lock()
		logs.b.Reset()
		logs.mu.Unlock()
		for _, site := range bundle.SiteImages("registry.gapdrill.invalid") {
			if err := reg.Alias(ctx, bundle, desc.Digest.String(), site); err != nil {
				t.Fatalf("alias %s: %v", site, err)
			}
			as, err := name.ParseReference(site.MirrorReference(reg.HostAddr))
			if err != nil {
				t.Fatal(err)
			}
			got, err := remote.Get(as)
			if err != nil || got.Digest != desc.Digest {
				t.Errorf("%s: %v, %v, want %s", site, got, err, desc.Digest)
			}
		}
		// No layer is uploaded again: a registry that links blobs to
		// repositories, as Distribution does, gets a mount request, and this
		// one already serves them from every repository.
		for _, line := range strings.Split(logs.String(), "\n") {
			if strings.HasPrefix(line, "PATCH ") || strings.Contains(line, "/blobs/uploads") && !strings.Contains(line, "mount=") {
				t.Errorf("%s: a layer was uploaded again: %s", c.bundle, line)
			}
		}
	}

	missing, _ := mirror.Parse("docker.io/acme/missing:1")
	site := missing.SiteImages("registry.gapdrill.invalid")[0]
	if err := reg.Alias(ctx, missing, "sha256:0000000000000000000000000000000000000000000000000000000000000001", site); err == nil ||
		!strings.Contains(err.Error(), "serve docker.io/acme/missing:1 as registry.gapdrill.invalid/acme/missing:1") {
		t.Errorf("an image the registry lacks: %v", err)
	}
}
