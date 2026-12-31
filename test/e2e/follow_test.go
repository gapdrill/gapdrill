// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// umbrella deploys podinfo three ways: a Flux HelmRelease from a Helm
// repository with values from a ConfigMap, a Flux HelmRelease from an OCI
// registry with a post-renderer that renames its image, and an Argo CD
// Application from a path in git.
const umbrella = `apiVersion: source.toolkit.fluxcd.io/v1
kind: HelmRepository
metadata: {name: podinfo}
spec: {url: "https://stefanprodan.github.io/podinfo"}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: podinfo-values}
data:
  values.yaml: |
    redis: {enabled: true}
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: podinfo}
spec:
  targetNamespace: apps
  chart: {spec: {chart: podinfo, version: "6.7.1", sourceRef: {kind: HelmRepository, name: podinfo}}}
  valuesFrom: [{kind: ConfigMap, name: podinfo-values}]
  values: {image: {tag: "6.7.0"}}
---
apiVersion: source.toolkit.fluxcd.io/v1
kind: OCIRepository
metadata: {name: podinfo-oci}
spec: {url: "oci://ghcr.io/stefanprodan/charts/podinfo", ref: {tag: "6.7.1"}}
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: podinfo-oci}
spec:
  chartRef: {kind: OCIRepository, name: podinfo-oci}
  postRenderers: [{kustomize: {images: [{name: ghcr.io/stefanprodan/podinfo, newName: registry.example/podinfo}]}}]
---
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: podinfo-git, namespace: argocd}
spec:
  destination: {namespace: web}
  source:
    repoURL: https://github.com/stefanprodan/podinfo.git
    targetRevision: 6.7.1
    path: charts/podinfo
    helm: {parameters: [{name: image.tag, value: "6.6.0"}]}
`

// With --follow-releases, the check fetches the charts an umbrella chart's
// HelmReleases and Applications deploy, from a Helm repository, an OCI
// registry and git, with the Helm the job installs, and checks their images.
func TestCheckFollowsReleasesFromPublicSources(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"umbrella/Chart.yaml":          "apiVersion: v2\nname: umbrella\nversion: 0.1.0\n",
		"umbrella/templates/apps.yaml": umbrella,
		"images.txt":                   "ghcr.io/stefanprodan/podinfo:6.7.0\n",
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	code, out := cli(t, "check", "--chart", filepath.Join(dir, "umbrella"), "--images", filepath.Join(dir, "images.txt"), "--follow-releases")
	for _, want := range []string{
		"Followed releases (3)",
		"  - Application argocd/podinfo-git · charts/podinfo in https://github.com/stefanprodan/podinfo.git @ 6.7.1 · ",
		"  - HelmRelease umbrella/podinfo · chart podinfo 6.7.1 from https://stefanprodan.github.io/podinfo · ",
		"  - HelmRelease umbrella/podinfo-oci · oci://ghcr.io/stefanprodan/charts/podinfo 6.7.1 · ",
		// The ConfigMap's values turn Redis on.
		" · Deployment apps-podinfo-redis (HelmRelease umbrella/podinfo)\n",
		"  - ghcr.io/stefanprodan/podinfo:6.6.0 · Deployment podinfo-git (Application argocd/podinfo-git)\n",
		"  - registry.example/podinfo:6.7.1 · Deployment podinfo-oci (HelmRelease umbrella/podinfo-oci)\n",
	} {
		if code != 1 || !strings.Contains(out, want) {
			t.Errorf("exit %d, want 1; output lacks %q", code, want)
		}
	}
	// The release's own image tag is in the bundle.
	if strings.Contains(out, "ghcr.io/stefanprodan/podinfo:6.7.0 ·") || strings.Contains(out, "couldn't be rendered") || t.Failed() {
		t.Errorf("output:\n%s", out)
	}
}
