// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package check

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// fakeFollowHelm writes a helm that "pulls" a chart by copying
// $CHARTS/<name>, and "renders" one by printing its manifests.yaml with
// RELEASE replaced by the release name, after logging its arguments and the
// values files it was given. A chart with a needs-deps file doesn't render
// until helm dependency build has run.
func fakeFollowHelm(t *testing.T) (helm, log, charts string) {
	t.Helper()
	bin, charts := t.TempDir(), t.TempDir()
	log = filepath.Join(t.TempDir(), "helm.log")
	helm = filepath.Join(bin, "helm")
	write(t, helm, `#!/bin/sh
printf '%s\n' "$*" >>"$HELM_LOG"
case "$1" in
pull)
  ref=$2; untar=
  while [ $# -gt 0 ]; do [ "$1" = --untardir ] && untar=$2; shift; done
  if [ -n "$PULL_FAIL" ]; then echo "Error: $PULL_FAIL" >&2; exit 1; fi
  name=$(basename "$ref")
  mkdir -p "$untar/$name" "$untar/not-a-chart" && cp -R "$CHARTS/$name/." "$untar/$name/" ;;
template)
  release=$2 chart=$3 prev=
  for a; do
    [ "$prev" = --values ] && printf 'values %s\n' "$(tr '\n' ' ' <"$a")" >>"$HELM_LOG"
    prev=$a
  done
  if [ -f "$chart/needs-deps" ] && [ ! -f "$chart/charts/built" ]; then
    echo "Error: found in Chart.yaml, but missing in charts/ directory: db" >&2; exit 1
  fi
  sed "s/RELEASE/$release/g" "$chart/manifests.yaml" ;;
dependency)
  mkdir -p "$3/charts" && touch "$3/charts/built" ;;
esac
`)
	if err := os.Chmod(helm, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HELM_LOG", log)
	t.Setenv("CHARTS", charts)
	return helm, log, charts
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// gitRepo commits files to a new repository, tags the commit v1, and
// returns its file:// URL, letting git fetch from files for the test.
func gitRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git isn't on PATH")
	}
	dir := t.TempDir()
	for name, content := range files {
		write(t, filepath.Join(dir, name), content)
	}
	for _, args := range [][]string{
		{"init", "--quiet"}, {"add", "."},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--quiet", "-m", "chart"},
		{"tag", "v1"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	old := gitProtocols
	gitProtocols += ":file"
	t.Cleanup(func() { gitProtocols = old })
	return "file://" + dir
}

func deploymentOf(name, image string) string {
	return "---\napiVersion: apps/v1\nkind: Deployment\nmetadata: {name: " + name + "}\nspec: {template: {spec: {containers: [{name: c, image: \"" + image + "\"}]}}}\n"
}

func TestFollow(t *testing.T) {
	helm, log, charts := fakeFollowHelm(t)
	repo := gitRepo(t, map[string]string{
		"charts/api/Chart.yaml":       "apiVersion: v2\nname: api\nversion: 1.0.0\n",
		"charts/api/manifests.yaml":   deploymentOf("RELEASE-api", "ghcr.io/acme/api:1"),
		"charts/api/values-prod.yaml": "replicas: 3\n",
		"charts/api/values.yaml":      "replicas: 1\n",
		"site/values.yaml":            "site: root\n",
		"charts/deps/Chart.yaml":      "apiVersion: v2\nname: deps\nversion: 1.0.0\n",
		"charts/deps/needs-deps":      "",
		"charts/deps/manifests.yaml":  deploymentOf("deps", "ghcr.io/acme/deps:1"),
		"deploy/app.yaml":             deploymentOf("plain", "ghcr.io/acme/plain:1"),
	})
	// web deploys a Deployment and an Application for the api chart in git,
	// which deploys nothing more.
	write(t, filepath.Join(charts, "web/Chart.yaml"), "apiVersion: v2\nname: web\nversion: 1.0.0\n")
	write(t, filepath.Join(charts, "web/manifests.yaml"), deploymentOf("RELEASE", "ghcr.io/acme/web:1")+`---
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: api}
spec:
  destination: {namespace: api}
  source:
    repoURL: "`+repo+`"
    targetRevision: v1
    path: charts/api
    helm: {valueFiles: [values-prod.yaml], valuesObject: {tier: back}, parameters: [{name: image.tag, value: "7"}]}
`)
	manifests := `apiVersion: source.toolkit.fluxcd.io/v1
kind: HelmRepository
metadata: {name: charts}
spec: {url: https://charts.example}
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: web}
spec:
  targetNamespace: apps
  chart: {spec: {chart: web, sourceRef: {kind: HelmRepository, name: charts}}}
  values: {image: {tag: "1"}}
  postRenderers: [{kustomize: {images: [{name: ghcr.io/acme/web, newName: mirror.example/web}]}}]
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: web-again}
spec:
  chart: {spec: {chart: web, sourceRef: {kind: HelmRepository, name: charts}}}
---
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: deps}
spec:
  source: {repoURL: "` + repo + `", targetRevision: v1, path: charts/deps, helm: {parameters: [{name: replicas, value: "1"}]}}
---
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: plain}
spec:
  source: {repoURL: "` + repo + `", path: deploy}
---
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: escape}
spec:
  source: {repoURL: "` + repo + `", targetRevision: v1, path: charts/api, helm: {valueFiles: [../../../etc/passwd]}}
---
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: ext}
spec:
  source: {repoURL: "ext::sh -c touch% /tmp/pwned", path: chart}
---
apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata: {name: repo}
spec: {url: "` + repo + `", ref: {tag: v1}}
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: flux-api}
spec:
  chart: {spec: {chart: ./charts/api, valuesFiles: [charts/api/values.yaml, site/values.yaml], sourceRef: {kind: GitRepository, name: repo}}}
`
	dir := t.TempDir()
	f := newFollower(context.Background(), Input{HelmBin: helm, KubeVersion: "1.35.0"}, dir)
	ws, rs := f.follow(manifests, "site", 0, nil)

	var names []string
	images := map[string][]string{}
	for _, w := range ws {
		names = append(names, w.Name)
		images[w.Name] = w.Images
	}
	if want := []string{
		"Deployment apps-web (HelmRelease site/web)",
		"Deployment api-api (Application apps/api)",
		"Deployment web-again (HelmRelease site/web-again)",
		"Deployment api-api (Application site/api)",
		"Deployment deps (Application site/deps)",
		"Deployment flux-api-api (HelmRelease site/flux-api)",
	}; !reflect.DeepEqual(names, want) {
		t.Errorf("workloads %q, want %q", names, want)
	}
	if got := images["Deployment apps-web (HelmRelease site/web)"]; !reflect.DeepEqual(got, []string{"mirror.example/web:1"}) {
		t.Errorf("the post-renderer's image: %v", got)
	}
	byOwner := map[string]Release{}
	for _, r := range rs {
		byOwner[r.Owner] = r
	}
	if len(rs) != 9 {
		t.Errorf("%d releases, want 9: %+v", len(rs), rs)
	}
	if web := byOwner["HelmRelease site/web"]; web != (Release{Owner: "HelmRelease site/web", Source: "chart web from https://charts.example",
		Release: "apps-web", Namespace: "apps", Workloads: 1}) {
		t.Errorf("web: %+v", web)
	}
	if api := byOwner["Application site/api"]; api.Source != "charts/api in "+repo+" @ v1" || api.Workloads != 1 || api.Error != "" {
		t.Errorf("api: %+v", api)
	}
	if deps := byOwner["Application site/deps"]; deps.Workloads != 1 || deps.Error != "" {
		t.Errorf("a chart whose dependencies helm builds: %+v", deps)
	}
	// api, deps, escape and flux-api share a checkout of v1; plain checks
	// out HEAD.
	if n := len(f.fetched); n != 4 {
		t.Errorf("%d fetches, want 4: web, the repository at v1 and at HEAD, and the ext:: URL", n)
	}
	for owner, want := range map[string]string{
		"Application site/plain":  "Skipped: its source isn't a Helm chart: it has no Chart.yaml",
		"Application site/escape": "Error: its value file ../../../etc/passwd: it leaves its repository",
		"Application site/ext":    `Error: git URL "ext::sh -c touch% /tmp/pwned" isn't https, http, ssh or git`,
	} {
		r := byOwner[owner]
		if got := "Skipped: " + r.Skipped; r.Error != "" {
			got = "Error: " + r.Error
			if got != want {
				t.Errorf("%s: %q, want %q", owner, got, want)
			}
		} else if got != want {
			t.Errorf("%s: %q, want %q", owner, got, want)
		}
	}

	logged, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(logged)), "\n")
	count := func(prefix string) int {
		n := 0
		for _, l := range lines {
			if strings.HasPrefix(l, prefix) {
				n++
			}
		}
		return n
	}
	// web is pulled once for both releases; api renders once for both,
	// since its values are the same; deps builds its dependencies once.
	if n := count("pull web --repo https://charts.example --untar "); n != 1 {
		t.Errorf("web pulled %d times:\n%s", n, logged)
	}
	if n := count("template api "); n != 1 {
		t.Errorf("api rendered %d times:\n%s", n, logged)
	}
	if n := count("dependency build "); n != 1 {
		t.Errorf("deps built %d times:\n%s", n, logged)
	}
	for _, want := range []string{
		"template apps-web " + dir + string(filepath.Separator),
		"web --namespace apps --kube-version 1.35.0 --values ",
		`values {"image":{"tag":"1"}}`,
		"values replicas: 3",
		`values {"tier":"back"}`,
		".json --set image.tag=7\n", // parameters come after the values
		// A Flux release's valuesFiles are in the repository, not the chart.
		"values replicas: 1",
		"values site: root",
	} {
		if !strings.Contains(string(logged), want) {
			t.Errorf("helm log lacks %q:\n%s", want, logged)
		}
	}

	// The same release in another configuration renders from the cache.
	before := count("template ")
	_, again := f.follow(manifests, "site", 0, nil)
	logged, _ = os.ReadFile(log)
	lines = strings.Split(strings.TrimSpace(string(logged)), "\n")
	if count("template ") != before || !reflect.DeepEqual(again, rs) {
		t.Errorf("a second follow rendered again or differed:\n%s", logged)
	}
	// Other values, or parameters, render again.
	f.follow(strings.Replace(manifests, `tag: "1"`, `tag: "2"`, 1), "site", 0, nil)
	logged, _ = os.ReadFile(log)
	lines = strings.Split(strings.TrimSpace(string(logged)), "\n")
	if count("template ") != before+1 || count("template apps-web ") != 2 {
		t.Errorf("other values didn't render once more:\n%s", logged)
	}
	f.follow(strings.Replace(manifests, `value: "1"`, `value: "2"`, 1), "site", 0, nil)
	logged, _ = os.ReadFile(log)
	lines = strings.Split(strings.TrimSpace(string(logged)), "\n")
	if count("template ") != before+2 || count("template deps ") != 3 || !strings.Contains(string(logged), "--set replicas=2\n") {
		t.Errorf("other parameters didn't render deps once more:\n%s", logged)
	}
}

func TestFollowStops(t *testing.T) {
	helm, _, charts := fakeFollowHelm(t)
	// loop deploys itself; deep deploys a release of itself named for its
	// own release, so each level is new.
	repoObj := "apiVersion: source.toolkit.fluxcd.io/v1\nkind: HelmRepository\nmetadata: {name: charts}\nspec: {url: https://charts.example}\n"
	write(t, filepath.Join(charts, "loop/Chart.yaml"), "name: loop\n")
	write(t, filepath.Join(charts, "loop/manifests.yaml"), repoObj+
		"---\napiVersion: helm.toolkit.fluxcd.io/v2\nkind: HelmRelease\nmetadata: {name: loop}\nspec: {chart: {spec: {chart: loop, sourceRef: {kind: HelmRepository, name: charts}}}}\n")
	write(t, filepath.Join(charts, "deep/Chart.yaml"), "name: deep\n")
	write(t, filepath.Join(charts, "deep/manifests.yaml"), repoObj+deploymentOf("RELEASE", "busybox:1")+
		"---\napiVersion: helm.toolkit.fluxcd.io/v2\nkind: HelmRelease\nmetadata: {name: x-RELEASE}\nspec: {chart: {spec: {chart: deep, sourceRef: {kind: HelmRepository, name: charts}}}}\n")

	f := newFollower(context.Background(), Input{HelmBin: helm}, t.TempDir())
	_, rs := f.follow(strings.ReplaceAll(string(must(os.ReadFile(filepath.Join(charts, "loop/manifests.yaml")))), "RELEASE", "top"), "ns", 0, nil)
	if len(rs) != 2 || rs[0].Skipped != "" || rs[1].Skipped != "it deploys the release that deploys it" {
		t.Errorf("a release that deploys itself: %+v", rs)
	}
	ws, rs := f.follow(strings.ReplaceAll(string(must(os.ReadFile(filepath.Join(charts, "deep/manifests.yaml")))), "RELEASE", "top"), "ns", 0, nil)
	if len(rs) != maxFollowDepth+1 || rs[maxFollowDepth].Skipped != "releases nested more than 3 deep aren't followed" || len(ws) != maxFollowDepth {
		t.Errorf("releases nested deeply: %d workloads, %+v", len(ws), rs)
	}

	t.Setenv("PULL_FAIL", "chart not found")
	f = newFollower(context.Background(), Input{HelmBin: helm}, t.TempDir())
	if _, rs := f.follow(repoObj+"---\napiVersion: helm.toolkit.fluxcd.io/v2\nkind: HelmRelease\nmetadata: {name: gone}\nspec: {chart: {spec: {chart: gone, version: '-1', sourceRef: {kind: HelmRepository, name: charts}}}}\n---\napiVersion: helm.toolkit.fluxcd.io/v2\nkind: HelmRelease\nmetadata: {name: missing}\nspec: {chart: {spec: {chart: missing, sourceRef: {kind: HelmRepository, name: charts}}}}\n", "ns", 0, nil); len(rs) != 2 ||
		rs[0].Error != `its source names "-1", which isn't a chart or revision` || rs[1].Error != "helm pull: Error: chart not found" {
		t.Errorf("charts that can't be pulled: %+v", rs)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestGitURLAllowed(t *testing.T) {
	for url, want := range map[string]bool{
		"https://github.com/acme/charts.git": true,
		"ssh://git@github.com/acme/charts":   true,
		"git@github.com:acme/charts.git":     true,
		"git://example.com/charts":           true,
		"file:///etc":                        false,
		"ext::sh -c id":                      false,
		"-uhttps://x":                        false,
		"git@github.com:-oProxyCommand=x":    false,
		"/local/path":                        false,
	} {
		if got := gitURLAllowed(url); got != want {
			t.Errorf("gitURLAllowed(%q) = %v, want %v", url, got, want)
		}
	}
	for rel, ok := range map[string]bool{"charts/api": true, "./chart": true, ".": true, "/charts/api": true, "../x": false, "a/../../x": false} {
		if _, err := within("/repo", rel); (err == nil) != ok {
			t.Errorf("within(%q): %v", rel, err)
		}
	}
}

// A release the default configuration deploys is listed as it rendered
// there, and one that doesn't render there is an error. Other
// configurations add releases only they deploy, and count the
// configurations a release doesn't render in, without failing it.
func TestMergeReleases(t *testing.T) {
	m := map[string]Release{}
	ok := Release{Owner: "HelmRelease a/x", Source: "s", Release: "x", Namespace: "a", Workloads: 2}
	failed := ok
	failed.Workloads, failed.Error = 0, "boom"
	later := failed
	later.Error = "later"
	bigger := ok
	bigger.Workloads = 3
	broken := Release{Owner: "HelmRelease a/y", Source: "s", Release: "y", Namespace: "a", Error: "bad"}
	optional := Release{Owner: "HelmRelease a/z", Source: "s", Release: "z", Namespace: "a", Error: "needs a value"}
	mergeReleases(m, []Release{ok, broken}, true)
	mergeReleases(m, []Release{failed, broken, optional}, false)
	mergeReleases(m, []Release{later, bigger, optional}, false)
	optionalOK := optional
	optionalOK.Error, optionalOK.Workloads = "", 1
	mergeReleases(m, []Release{optionalOK}, false)

	wantX := ok
	wantX.Workloads, wantX.FailedConfigurations, wantX.ConfigurationError = 3, 2, "boom"
	wantY := broken
	wantY.FailedConfigurations, wantY.ConfigurationError = 1, "bad"
	wantZ := Release{Owner: "HelmRelease a/z", Source: "s", Release: "z", Namespace: "a", Workloads: 1, Optional: true,
		FailedConfigurations: 2, ConfigurationError: "needs a value"}
	if got := sortedReleases(m); !reflect.DeepEqual(got, []Release{wantX, wantY, wantZ}) {
		t.Errorf("merged\n%+v\nwant\n%+v", got, []Release{wantX, wantY, wantZ})
	}
	// A release the default configuration deploys twice, from two charts,
	// is an error if either fails.
	twice := map[string]Release{}
	mergeReleases(twice, []Release{ok, failed}, true)
	if got := twice[ok.Owner+"\x00s\x00a/x"]; got.Error != "boom" || got.FailedConfigurations != 0 {
		t.Errorf("a default release that fails once: %+v", got)
	}
	if got := sortedReleases(map[string]Release{}); got == nil || len(got) != 0 {
		t.Errorf("no releases: %#v, want an empty list", got)
	}
}

func TestReleasesText(t *testing.T) {
	var out strings.Builder
	r := &Result{Charts: []string{"./web"}, Releases: []Release{
		{Owner: "HelmRelease a/x", Source: "chart x from https://c.example", Workloads: 1, Optional: true, Note: "a note"},
		{Owner: "HelmRelease a/y", Skipped: "its HelmRepository a/r isn't in the rendered manifests"},
	}}
	r.releasesText(func(format string, args ...any) { fmt.Fprintf(&out, format, args...) })
	want := "\nFollowed releases (2), rendered with the values the chart gives them; their images are checked above:\n" +
		"  - HelmRelease a/x · chart x from https://c.example · 1 workload · only in other configurations\n" +
		"    note: a note\n" +
		"  ⚠ HelmRelease a/y isn't followed: its HelmRepository a/r isn't in the rendered manifests\n" +
		"  1 release isn't followed, so its images aren't checked: gapdrill run sees them.\n"
	if out.String() != want {
		t.Errorf("got\n%s\nwant\n%s", out.String(), want)
	}
	out.Reset()
	(&Result{Charts: []string{"a", "b"}, Releases: []Release{}}).releasesText(func(format string, args ...any) { fmt.Fprintf(&out, format, args...) })
	if want := "\nFollowed releases: the charts deploy no Flux HelmReleases or Argo CD Applications.\n"; out.String() != want {
		t.Errorf("no releases: %q", out.String())
	}
}

// A command that stops answering fails its release, with the programs it
// started, and a failed git command names its subcommand.
func TestFollowCommandsEnd(t *testing.T) {
	bin := t.TempDir()
	helm := filepath.Join(bin, "helm")
	write(t, helm, "#!/bin/sh\n[ \"$1\" = template ] && { printf 'coalesce.go:286: warning: a warning\\nError: the error\\n' >&2; exit 1; }\nsleep 30\n")
	if err := os.Chmod(helm, 0o700); err != nil {
		t.Fatal(err)
	}
	old := commandTimeout
	commandTimeout = 300 * time.Millisecond
	t.Cleanup(func() { commandTimeout = old })
	repo := gitRepo(t, map[string]string{"README": "no chart\n"})

	start := time.Now()
	f := newFollower(context.Background(), Input{HelmBin: helm}, t.TempDir())
	_, rs := f.follow(`apiVersion: source.toolkit.fluxcd.io/v1
kind: HelmRepository
metadata: {name: r}
spec: {url: "https://charts.example"}
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: slow}
spec: {chart: {spec: {chart: slow, sourceRef: {kind: HelmRepository, name: r}}}}
---
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: gone}
spec: {source: {repoURL: "`+repo+`-gone", targetRevision: v1, path: chart}}
`, "ns", 0, nil)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("took %s: the sleep outlived its helm", elapsed)
	}
	if len(rs) != 2 || rs[0].Error != "helm pull: timed out after 300ms" || !strings.HasPrefix(rs[1].Error, "git fetch: ") {
		t.Errorf("releases: %+v", rs)
	}
	// Helm's warnings before its error are left out.
	if _, err := f.run(helm, nil, "template", "x", "."); err == nil || err.Error() != "helm template: Error: the error" {
		t.Errorf("a helm error after warnings: %v", err)
	}
	if got := subcommand([]string{"-C", "dir", "-c", "a=b", "checkout", "-q"}); got != "checkout" {
		t.Errorf("subcommand: %q", got)
	}
}
