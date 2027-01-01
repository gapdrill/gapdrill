// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"errors"
	"strings"
	"testing"

	"github.com/gapdrill/gapdrill/internal/evidence"
	"github.com/gapdrill/gapdrill/internal/mirror"
)

// In a registry override drill, the bundle is served only under the site
// registry's names: a pull by another registry's name is a value that didn't
// move the image, even for an image in the bundle.
func TestRegistryOverrideFindings(t *testing.T) {
	const site = "registry.gapdrill.invalid"
	bundle := []string{"docker.io/library/busybox:1.36.1", "docker.io/bitnami/web:1"}
	served := map[string]string{}
	for _, b := range bundle {
		img, _ := mirror.Parse(b)
		for _, s := range img.SiteImages(site) {
			served[s.String()] = b
		}
	}
	pod := func(name string) *evidence.Pod {
		return &evidence.Pod{Namespace: "web", Name: name + "-x1", UID: "u-" + name, Owner: "Deployment " + name}
	}
	in := Input{
		Drill: "web", Started: t0, Finished: at(120),
		Isolation: Isolation{Verified: true, RegistryOverride: &RegistryOverride{
			Registry: site, Set: []string{"global.imageRegistry=" + site}, Joined: []string{"image.repository"},
		}},
		Bundle:     bundle,
		SiteImages: served,
		Operations: []OperationRun{{Name: "install", Type: "helmInstall", Start: at(0), End: at(100), Err: errors.New("context deadline exceeded")}},
		Evidence: []evidence.Item{
			{Kind: evidence.ImagePullFailed, Time: at(10), Pod: pod("legacy"), Image: "busybox:1.36.1"},
			{Kind: evidence.ImagePullFailed, Time: at(11), Pod: pod("extra"), Image: "quay.io/acme/extra:1"},
			{Kind: evidence.ImagePullFailed, Time: at(12), Pod: pod("web"), Image: site + "/bitnami/web:2"},
			{Kind: evidence.ImagePullFailed, Time: at(13), Pod: pod("flaky"), Image: site + "/bitnami/web:1", Message: "i/o timeout"},
			{Kind: evidence.ImagePullFailed, Time: at(14), Pod: pod("short"), Image: site + "/busybox:1.36.1", Message: "i/o timeout"},
			{Kind: evidence.ImagePullFailed, Time: at(15), Pod: pod("bad"), Image: "Bad:Ref", Reason: "InvalidImageName"},
			{Kind: evidence.ManifestNotFound, Time: at(10), Image: "docker.io/library/busybox:1.36.1"},
			{Kind: evidence.ManifestNotFound, Time: at(20), Image: "docker.io/acme/ghost:1"},
			{Kind: evidence.ManifestNotFound, Time: at(21), Image: site + "/bitnami/web:1"},
			{Kind: evidence.ManifestNotFound, Time: at(22), Image: site + "/acme/none:1"},
		},
	}
	r := Build(in)
	got := map[string]Finding{}
	for _, f := range r.Operations[0].Findings {
		if _, dup := got[f.Image]; dup {
			t.Errorf("two findings for %s", f.Image)
		}
		got[f.Image] = f
	}
	for image, want := range map[string]struct {
		kind         FindingKind
		message, fix string
	}{
		"docker.io/library/busybox:1.36.1": {NotOverridden,
			"Deployment legacy pulled docker.io/library/busybox:1.36.1 by that registry's name. The registry override didn't move it to registry.gapdrill.invalid, the only registry the site serves images from.",
			"Point the image at the site's registry with a chart value"},
		"quay.io/acme/extra:1": {NotOverridden,
			"Deployment extra pulled quay.io/acme/extra:1 by that registry's name. The registry override didn't move it to registry.gapdrill.invalid, the only registry the site serves images from. It isn't in the bundle either.",
			"Point the image"},
		site + "/bitnami/web:2": {MissingImage, "Deployment web needs registry.gapdrill.invalid/bitnami/web:2, which isn't in the bundle.",
			"No bundle image is served as `registry.gapdrill.invalid/bitnami/web:2`. Add the image to the bundle, or check the value that names it"},
		site + "/bitnami/web:1":  {ImagePullFailed, "Deployment flaky couldn't pull registry.gapdrill.invalid/bitnami/web:1, although it is in the bundle: i/o timeout", ""},
		site + "/busybox:1.36.1": {ImagePullFailed, "Deployment short couldn't pull registry.gapdrill.invalid/busybox:1.36.1, although it is in the bundle", ""},
		"docker.io/acme/ghost:1": {NotOverridden,
			"Something in the cluster requested docker.io/acme/ghost:1 by that registry's name. The registry override didn't move it to registry.gapdrill.invalid, the only registry the site serves images from. It isn't in the bundle either.",
			"Point the image"},
		site + "/acme/none:1": {MissingImage, "Something in the cluster requested registry.gapdrill.invalid/acme/none:1, which isn't in the bundle.", "No bundle image is served as"},
		// A name that isn't a reference names no registry.
		"Bad:Ref": {MissingImage, "Deployment bad needs Bad:Ref, which isn't in the bundle.", "Add `Bad:Ref` to the bundle's image list."},
	} {
		f, ok := got[image]
		if !ok {
			t.Errorf("no finding for %s", image)
			continue
		}
		if f.Kind != want.kind || !strings.HasPrefix(f.Message, want.message) || !strings.HasPrefix(f.Fix, want.fix) || (want.fix == "" && f.Fix != "") {
			t.Errorf("%s: %s %q, fix %q", image, f.Kind, f.Message, f.Fix)
		}
	}
	if len(got) != 8 {
		t.Errorf("want 8 findings, got %d: %v", len(got), got)
	}
	if s := r.Operations[0].Summary; !strings.HasPrefix(s, "Deployment legacy pulled docker.io/library/busybox:1.36.1 by that registry's name.") {
		t.Errorf("summary: %s", s)
	}

	md := r.Markdown()
	for _, want := range []string{
		"- **Not overridden** `docker.io/library/busybox:1.36.1` · Deployment legacy · pod `web/legacy-x1`\n",
		"- Registry override: no registry mirrors. The bundle's images were served only as `registry.gapdrill.invalid/…`, and pulls by any other registry's name failed.\n",
		"- Values set: `global.imageRegistry=registry.gapdrill.invalid`.\n",
		"- Left out, because the charts join them to a registry value: `image.repository`.\n",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown lacks %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "Every registry, including ones not in the bundle") {
		t.Errorf("markdown describes mirrors:\n%s", md)
	}
	if label, detail := r.Outcome(); label != "Registry override · ✗ Failed" || !strings.HasSuffix(detail, " Images were served only as registry.gapdrill.invalid/….") {
		t.Errorf("outcome: %q, %q", label, detail)
	}

	// Without the override, the bundle's images are served under their own
	// names, so the same pulls are ordinary failures.
	in.Isolation.RegistryOverride, in.SiteImages = nil, nil
	for _, f := range Build(in).Operations[0].Findings {
		if f.Kind == NotOverridden || f.Image == "docker.io/library/busybox:1.36.1" && f.Kind != ImagePullFailed {
			t.Errorf("a drill with mirrors: %s %s", f.Kind, f.Message)
		}
	}
}

// A not-overridden finding is the same across runs whatever its wording and
// whoever pulled the image, like a missing image.
func TestNotOverriddenID(t *testing.T) {
	a := Finding{Kind: NotOverridden, Image: "docker.io/acme/web:1", Message: "one", Pod: &evidence.Pod{Owner: "Deployment web"}}
	b := Finding{Kind: NotOverridden, Image: "docker.io/acme/web:1", Message: "two", Pod: &evidence.Pod{Owner: "CronJob report"}}
	c := Finding{Kind: MissingImage, Image: "docker.io/acme/web:1"}
	if findingID(a) != findingID(b) || findingID(a) == findingID(c) {
		t.Errorf("IDs %s, %s, %s", findingID(a), findingID(b), findingID(c))
	}
}
