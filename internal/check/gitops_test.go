// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package check

import (
	"reflect"
	"strings"
	"testing"
)

const fluxManifests = `apiVersion: source.toolkit.fluxcd.io/v1
kind: HelmRepository
metadata: {name: charts, namespace: flux}
spec: {url: https://charts.example}
---
apiVersion: source.toolkit.fluxcd.io/v1
kind: HelmRepository
metadata: {name: oci-charts}
spec: {url: oci://ghcr.io/acme/charts/, type: oci}
---
apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata: {name: repo}
spec: {url: https://git.example/acme/charts.git, ref: {branch: main, tag: v2, commit: 0123456789abcdef0123456789abcdef01234567}}
---
apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata: {name: tagged}
spec: {url: https://git.example/acme/tagged.git, ref: {branch: main, tag: v3}}
---
apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata: {name: ranged}
spec: {url: https://git.example/acme/ranged.git, ref: {semver: ">=1.0.0"}}
---
apiVersion: source.toolkit.fluxcd.io/v1
kind: OCIRepository
metadata: {name: pinned}
spec: {url: oci://ghcr.io/acme/charts/pinned, ref: {tag: "1.0.0", digest: "sha256:abc"}}
---
apiVersion: source.toolkit.fluxcd.io/v1
kind: OCIRepository
metadata: {name: ranged-oci}
spec: {url: oci://ghcr.io/acme/charts/ranged, ref: {tag: "1.0.0", semver: "1.x"}}
---
apiVersion: source.toolkit.fluxcd.io/v1
kind: HelmChart
metadata: {name: from-chart}
spec: {chart: api, version: "2.0.0", sourceRef: {kind: HelmRepository, name: charts, namespace: flux}}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: web-values}
data:
  values.yaml: |
    replicas: 2
    image: {repository: ghcr.io/acme/web, tag: "1"}
---
apiVersion: v1
kind: Secret
metadata: {name: web-secret}
data:
  extra: aW1hZ2U6IHt0YWc6ICIyIn0KbWV0cmljczoge2VuYWJsZWQ6IHRydWV9Cg==
stringData:
  token: s3cret
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: web}
spec:
  targetNamespace: apps
  chart:
    spec: {chart: web, version: "*", sourceRef: {kind: HelmRepository, name: charts, namespace: flux}}
  valuesFrom:
  - {kind: ConfigMap, name: web-values}
  - {kind: Secret, name: web-secret, valuesKey: extra}
  - {kind: Secret, name: web-secret, valuesKey: token, targetPath: auth.token}
  - {kind: Secret, name: absent, optional: true}
  - {kind: ConfigMap, name: web-values, valuesKey: absent, optional: true}
  values:
    image: {tag: "3"}
---
apiVersion: helm.toolkit.fluxcd.io/v2beta2
kind: HelmRelease
metadata: {name: git, namespace: team}
spec:
  releaseName: custom
  chart:
    spec:
      chart: ./charts/git
      sourceRef: {kind: GitRepository, name: repo, namespace: default}
      valuesFile: base.yaml
      valuesFiles: [values-prod.yaml]
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: tagged}
spec:
  chart:
    spec: {chart: ./chart, valuesFiles: [values.yaml, values-site.yaml], sourceRef: {kind: GitRepository, name: tagged}}
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: oci}
spec:
  chart:
    spec: {chart: db, version: "1.2.x", sourceRef: {kind: HelmRepository, name: oci-charts}}
  postRenderers:
  - kustomize:
      images:
      - {name: ghcr.io/acme/db, newName: mirror.example/db, newTag: "9"}
      patches:
      - patch: "[]"
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: pinned}
spec:
  chartRef: {kind: OCIRepository, name: pinned}
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: ranged-oci}
spec:
  chartRef: {kind: OCIRepository, name: ranged-oci}
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: chart-ref}
spec:
  chartRef: {kind: HelmChart, name: from-chart}
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: elsewhere}
spec:
  chart:
    spec: {chart: x, sourceRef: {kind: HelmRepository, name: shared, namespace: flux-system}}
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: ranged}
spec:
  chart:
    spec: {chart: ./chart, sourceRef: {kind: GitRepository, name: ranged}}
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: bucket}
spec:
  chart:
    spec: {chart: ./chart, sourceRef: {kind: Bucket, name: b}}
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: no-values}
spec:
  chartRef: {kind: OCIRepository, name: pinned}
  valuesFrom:
  - {kind: ConfigMap, name: missing}
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: no-key}
spec:
  chartRef: {kind: OCIRepository, name: pinned}
  valuesFrom:
  - {kind: ConfigMap, name: web-values, valuesKey: absent}
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: chartless}
spec: {}
---
apiVersion: example.com/v1
kind: HelmRelease
metadata: {name: not-flux}
`

func TestFluxHelmReleases(t *testing.T) {
	deps, err := gitopsReleases(fluxManifests, "default")
	if err != nil {
		t.Fatal(err)
	}
	byOwner := map[string]deployment{}
	var owners []string
	for _, d := range deps {
		byOwner[d.owner] = d
		owners = append(owners, d.owner)
	}
	if want := []string{
		"HelmRelease default/web", "HelmRelease team/git", "HelmRelease default/tagged", "HelmRelease default/oci",
		"HelmRelease default/pinned", "HelmRelease default/ranged-oci", "HelmRelease default/chart-ref", "HelmRelease default/elsewhere",
		"HelmRelease default/ranged", "HelmRelease default/bucket", "HelmRelease default/no-values", "HelmRelease default/no-key",
		"HelmRelease default/chartless",
	}; !reflect.DeepEqual(owners, want) {
		t.Fatalf("owners %q, want %q", owners, want)
	}

	// valuesFrom merges in order, an optional value that's absent is
	// skipped, a target path sets a string, and inline values win.
	web := byOwner["HelmRelease default/web"]
	if web.skip != "" || web.release != "apps-web" || web.namespace != "apps" ||
		web.source != (chartSource{kind: "helm", url: "https://charts.example", chart: "web"}) {
		t.Errorf("web: %+v", web)
	}
	wantValues := map[string]any{
		"replicas": float64(2),
		"image":    map[string]any{"repository": "ghcr.io/acme/web", "tag": "3"},
		"metrics":  map[string]any{"enabled": true},
		"auth":     map[string]any{"token": "s3cret"},
	}
	if !reflect.DeepEqual(web.values, wantValues) {
		t.Errorf("web values %v, want %v", web.values, wantValues)
	}

	// A GitRepository's commit wins over its tag and branch; valuesFiles,
	// after the older valuesFile, are in the repository, and Flux uses them
	// in place of values.yaml.
	git := byOwner["HelmRelease team/git"]
	if git.skip != "" || git.release != "custom" || git.namespace != "team" || !git.fromRoot ||
		git.source != (chartSource{kind: "git", url: "https://git.example/acme/charts.git", chart: "./charts/git", version: "0123456789abcdef0123456789abcdef01234567"}) ||
		!reflect.DeepEqual(git.valueFiles, []string{"base.yaml", "values-prod.yaml"}) || !strings.Contains(git.note, "in place of the chart's values.yaml") {
		t.Errorf("git: %+v", git)
	}
	if tagged := byOwner["HelmRelease default/tagged"]; tagged.source.version != "v3" || tagged.note != "" ||
		!reflect.DeepEqual(tagged.valueFiles, []string{"values.yaml", "values-site.yaml"}) {
		t.Errorf("a tag wins over a branch, and values.yaml first needs no note: %+v", tagged)
	}

	// An OCI HelmRepository's chart is its URL and the chart's name; a
	// post-renderer's image replacements apply, its patches don't.
	oci := byOwner["HelmRelease default/oci"]
	if oci.source != (chartSource{kind: "oci", url: "oci://ghcr.io/acme/charts/db", version: "1.2.x"}) ||
		!reflect.DeepEqual(oci.images, []imageChange{{name: "ghcr.io/acme/db", newName: "mirror.example/db", newTag: "9"}}) ||
		!strings.Contains(oci.note, "patches aren't applied") {
		t.Errorf("oci: %+v", oci)
	}
	if pinned := byOwner["HelmRelease default/pinned"]; pinned.source != (chartSource{kind: "oci", url: "oci://ghcr.io/acme/charts/pinned@sha256:abc"}) {
		t.Errorf("an OCIRepository's digest wins: %+v", pinned.source)
	}
	if ranged := byOwner["HelmRelease default/ranged-oci"]; ranged.source.version != "1.x" {
		t.Errorf("an OCIRepository's semver wins over its tag: %+v", ranged.source)
	}
	if ref := byOwner["HelmRelease default/chart-ref"]; ref.source != (chartSource{kind: "helm", url: "https://charts.example", chart: "api", version: "2.0.0"}) {
		t.Errorf("a HelmChart chartRef: %+v", ref)
	}

	for owner, want := range map[string]string{
		"HelmRelease default/elsewhere": "its HelmRepository flux-system/shared isn't in the rendered manifests",
		"HelmRelease default/ranged":    `its GitRepository's semver range ">=1.0.0" isn't resolved`,
		"HelmRelease default/bucket":    "charts from a Bucket aren't followed",
		"HelmRelease default/no-values": "its values ConfigMap default/missing isn't in the rendered manifests",
		"HelmRelease default/no-key":    `its values ConfigMap default/web-values has no key "absent"`,
		"HelmRelease default/chartless": "it names no chart",
	} {
		if got := byOwner[owner].skip; got != want {
			t.Errorf("%s skipped %q, want %q", owner, got, want)
		}
	}
}

const argoManifests = `apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: web, namespace: argocd}
spec:
  destination: {namespace: apps}
  source:
    repoURL: https://charts.example
    chart: web
    targetRevision: 1.2.3
    helm:
      releaseName: site-web
      values: |
        replicas: 5
      valuesObject:
        image: {tag: "2"}
      parameters:
      - {name: image.tag, value: "3"}
      - {name: build, value: "007", forceString: true}
---
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: multi, namespace: argocd}
spec:
  destination: {namespace: multi}
  sources:
  - {repoURL: https://git.example/acme/values.git, targetRevision: main, ref: values}
  - repoURL: https://git.example/acme/charts.git
    targetRevision: HEAD
    path: charts/api
    helm:
      namespace: api
      values: "replicas: 1"
      valueFiles: [values-prod.yaml]
  - repoURL: ghcr.io/acme/charts/
    chart: db
    targetRevision: 1.x
    helm:
      valueFiles: [$values/db.yaml]
  - {repoURL: "oci://ghcr.io/acme/charts/cache", targetRevision: "2.0.0", path: "."}
---
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: plain}
spec:
  source: {repoURL: https://git.example/acme/manifests.git, path: deploy, directory: {recurse: true}}
---
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: remote-values}
spec:
  source:
    repoURL: https://git.example/acme/charts.git
    path: chart
    helm: {valueFiles: ["https://values.example/site.yaml"], fileParameters: [{name: ca, path: ca.pem}]}
---
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: values-only}
spec:
  sources: [{repoURL: https://git.example/acme/values.git, ref: values}]
---
apiVersion: argoproj.io/v1alpha1
kind: ApplicationSet
metadata: {name: clusters, namespace: argocd}
`

func TestArgoApplications(t *testing.T) {
	deps, err := gitopsReleases(argoManifests, "gitops")
	if err != nil {
		t.Fatal(err)
	}
	if len(deps) != 8 {
		t.Fatalf("%d releases, want 8: %+v", len(deps), deps)
	}
	web := deps[0]
	// valuesObject takes the place of values, and parameters come last.
	if web.owner != "Application argocd/web" || web.release != "site-web" || web.namespace != "apps" || web.skip != "" ||
		web.source != (chartSource{kind: "helm", url: "https://charts.example", chart: "web", version: "1.2.3"}) ||
		!reflect.DeepEqual(web.values, map[string]any{"image": map[string]any{"tag": "2"}}) ||
		!reflect.DeepEqual(web.set, []setValue{{"--set", "image.tag=3"}, {"--set-string", "build=007"}}) {
		t.Errorf("web: %+v", web)
	}
	api, db, cache := deps[1], deps[2], deps[3]
	if api.owner != "Application argocd/multi" || api.release != "multi" || api.namespace != "api" || api.skip != "" || api.fromRoot ||
		api.source != (chartSource{kind: "git", url: "https://git.example/acme/charts.git", chart: "charts/api"}) ||
		!reflect.DeepEqual(api.valueFiles, []string{"values-prod.yaml"}) || !reflect.DeepEqual(api.values, map[string]any{"replicas": float64(1)}) {
		t.Errorf("a git chart: %+v", api)
	}
	if db.source != (chartSource{kind: "oci", url: "oci://ghcr.io/acme/charts/db", version: "1.x"}) ||
		db.skip != "its value file $values/db.yaml comes from another source" || db.namespace != "multi" {
		t.Errorf("an OCI chart without a scheme: %+v", db)
	}
	if cache.source != (chartSource{kind: "oci", url: "oci://ghcr.io/acme/charts/cache", version: "2.0.0"}) || cache.skip != "" {
		t.Errorf("an OCI source: %+v", cache)
	}
	for i, want := range map[int]string{
		4: "its source is a directory of manifests, not a Helm chart",
		5: "its file parameters aren't followed",
		6: "it has no Helm chart source",
	} {
		if deps[i].skip != want {
			t.Errorf("%s skipped %q, want %q", deps[i].owner, deps[i].skip, want)
		}
	}
	if deps[4].namespace != "gitops" {
		t.Errorf("an Application without a destination namespace: %q", deps[4].namespace)
	}
	if deps[6].owner != "Application gitops/values-only" || deps[7].owner != "ApplicationSet argocd/clusters" || !strings.Contains(deps[7].skip, "generators") {
		t.Errorf("order: %q, %q", deps[6].owner, deps[7].owner)
	}

	// A URL value file is skipped too.
	remote, err := gitopsReleases("apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata: {name: r}\nspec:\n  source:\n    repoURL: https://git.example/c.git\n    path: chart\n    helm: {valueFiles: [\"https://values.example/site.yaml\"]}\n", "ns")
	if err != nil || len(remote) != 1 || remote[0].skip != "its value file https://values.example/site.yaml is a URL" {
		t.Errorf("a URL value file: %+v, %v", remote, err)
	}
	if _, err := gitopsReleases("kind: [", "ns"); err == nil {
		t.Error("manifests that aren't YAML: no error")
	}
	bad, err := gitopsReleases("apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata: {name: b}\nspec: {source: {repoURL: https://c.example, chart: c, helm: {values: 'a: ['}}}\n", "ns")
	if err != nil || len(bad) != 1 || bad[0].err == nil {
		t.Errorf("values that aren't YAML: %+v, %v", bad, err)
	}
}

func TestReleasesInLists(t *testing.T) {
	deps, err := gitopsReleases(`kind: List
items:
- {apiVersion: source.toolkit.fluxcd.io/v1, kind: HelmRepository, metadata: {name: r}, spec: {url: "https://c.example"}}
- {apiVersion: helm.toolkit.fluxcd.io/v2, kind: HelmRelease, metadata: {name: a}, spec: {chart: {spec: {chart: a, sourceRef: {kind: HelmRepository, name: r}}}}}
`, "ns")
	if err != nil || len(deps) != 1 || deps[0].skip != "" || deps[0].source.url != "https://c.example" {
		t.Errorf("a List: %+v, %v", deps, err)
	}
}

func TestChangeImage(t *testing.T) {
	changes := []imageChange{
		{name: "ghcr.io/acme/web", newName: "mirror.example/web"},
		{name: "ghcr.io/acme/db", newTag: "9"},
		{name: "ghcr.io/acme/api", digest: "sha256:abc"},
		{name: "ghcr.io/acme/both", newTag: "2", digest: "sha256:def"},
		{name: "localhost:5000/app", newTag: "2"},
	}
	for img, want := range map[string]string{
		"ghcr.io/acme/web:1":                  "mirror.example/web:1",
		"ghcr.io/acme/web@sha256:111":         "mirror.example/web@sha256:111",
		"ghcr.io/acme/db:1@sha256:111":        "ghcr.io/acme/db:9",
		"ghcr.io/acme/api:1":                  "ghcr.io/acme/api@sha256:abc",
		"ghcr.io/acme/both:1":                 "ghcr.io/acme/both:2@sha256:def",
		"localhost:5000/app:1":                "localhost:5000/app:2",
		"localhost:5000/app":                  "localhost:5000/app:2",
		"ghcr.io/acme/web-extra:1":            "ghcr.io/acme/web-extra:1",
		"ghcr.io/acme/other:1":                "ghcr.io/acme/other:1",
		"ghcr.io/acme/db":                     "ghcr.io/acme/db:9",
		"docker.io/library/busybox:1.37.0":    "docker.io/library/busybox:1.37.0",
		"ghcr.io/acme/web:1-with-colons:look": "ghcr.io/acme/web:1-with-colons:look",
	} {
		if got := changeImage(img, changes); got != want {
			t.Errorf("changeImage(%q) = %q, want %q", img, got, want)
		}
	}
	ws := []Workload{{Name: "Deployment web", Images: []string{"ghcr.io/acme/web:1", "busybox:1"}}}
	applyImages(ws, changes)
	if !reflect.DeepEqual(ws[0].Images, []string{"mirror.example/web:1", "busybox:1"}) {
		t.Errorf("applyImages: %v", ws[0].Images)
	}
}

func TestMergeValues(t *testing.T) {
	src := map[string]any{"a": map[string]any{"b": 1, "c": map[string]any{"d": 2}}, "e": "x", "f": map[string]any{"g": 3}}
	dst := map[string]any{"a": map[string]any{"b": 0, "z": 9}, "e": map[string]any{"h": 1}, "f": "scalar"}
	mergeValues(dst, src)
	want := map[string]any{"a": map[string]any{"b": 1, "z": 9, "c": map[string]any{"d": 2}}, "e": "x", "f": map[string]any{"g": 3}}
	if !reflect.DeepEqual(dst, want) {
		t.Errorf("merged %v, want %v", dst, want)
	}
	// The merge copies maps, so a later merge doesn't change the source.
	mergeValues(dst, map[string]any{"f": map[string]any{"g": 4}})
	if src["f"].(map[string]any)["g"] != 3 {
		t.Errorf("the source changed: %v", src)
	}
	values := map[string]any{"auth": "flat"}
	setPath(values, []string{"auth", "token"}, "t")
	setPath(values, []string{"top"}, "v")
	if !reflect.DeepEqual(values, map[string]any{"auth": map[string]any{"token": "t"}, "top": "v"}) {
		t.Errorf("setPath: %v", values)
	}
}
