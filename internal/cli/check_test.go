// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gapdrill/gapdrill/internal/check"
	"github.com/gapdrill/gapdrill/internal/runner"
	"github.com/gapdrill/gapdrill/internal/spec"
)

const checkManifests = `apiVersion: apps/v1
kind: Deployment
metadata: {name: web}
spec:
  template:
    spec:
      initContainers: [{name: migrate, image: ghcr.io/acme/migrate:1}]
      containers: [{name: web, image: ghcr.io/acme/web:1}]
---
apiVersion: batch/v1
kind: CronJob
metadata: {name: cleanup}
spec: {jobTemplate: {spec: {template: {spec: {containers: [{name: c, image: busybox:1.37.0}]}}}}}
`

// fakeHelm puts a helm on PATH that records its arguments and prints
// checkManifests for `helm template`, or fails when HELM_FAIL is set.
func fakeHelm(t *testing.T) (argsFile string) {
	t.Helper()
	bin := t.TempDir()
	argsFile = filepath.Join(t.TempDir(), "args")
	manifests := filepath.Join(t.TempDir(), "manifests.yaml")
	if err := os.WriteFile(manifests, []byte(checkManifests), 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\necho \"$@\" >>\"$HELM_ARGS\"\n" +
		"if [ \"$1\" = template ]; then\n  if [ -n \"$HELM_FAIL\" ]; then echo 'Error: values don'\\''t meet the specifications' >&2; exit 1; fi\n  cat \"$HELM_MANIFESTS\"\nfi\n"
	if err := os.WriteFile(filepath.Join(bin, "helm"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HELM_ARGS", argsFile)
	t.Setenv("HELM_MANIFESTS", manifests)
	return argsFile
}

func TestCheck(t *testing.T) {
	t.Chdir(t.TempDir())
	args := fakeHelm(t)
	writeFile(t, "web/Chart.yaml", "apiVersion: v2\nname: web\nversion: 1.0.0\nannotations:\n  helm.sh/images: |\n"+
		"    - {name: web, image: ghcr.io/acme/web:1}\n    - {name: retired, image: ghcr.io/acme/retired:1}\n")
	writeFile(t, "images.txt", "ghcr.io/acme/migrate:1\nghcr.io/acme/web:1\n")
	writeFile(t, "all.txt", "ghcr.io/acme/migrate:1\nghcr.io/acme/web:1\nbusybox:1.37.0\n")

	code, out, stderr := execute(t, "check", "--chart", "./web", "--images", "images.txt", "--set", "replicas=2")
	if code != runner.ExitFailed {
		t.Fatalf("a rendered image missing from the bundle: exit %d, %s%s", code, out, stderr)
	}
	for _, want := range []string{
		"1 chart rendered · 2 workloads · 3 images · 2 bundle images",
		"✗ 1 rendered image isn't in the bundle:\n  - docker.io/library/busybox:1.37.0 · CronJob cleanup",
		"The image annotation (helm.sh/images):",
		"misses docker.io/library/busybox:1.37.0 · CronJob cleanup",
		"misses ghcr.io/acme/migrate:1 · Deployment web",
		"lists ghcr.io/acme/retired:1, which no rendered workload names",
		"need a drill: gapdrill run",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	recorded, err := os.ReadFile(args)
	if err != nil {
		t.Fatal(err)
	}
	// It renders for the drill cluster's Kubernetes version and the release's
	// namespace, with the drill's values.
	if want := "template web " + filepath.Join(mustGetwd(t), "web") + " --namespace web --kube-version " + runner.KubeVersion(&spec.Drill{}) + " --set replicas=2"; !strings.Contains(string(recorded), want) {
		t.Errorf("helm ran with\n%s\nwant %q", recorded, want)
	}

	if code, out, _ := execute(t, "check", "--chart", "./web", "--images", "all.txt"); code != runner.ExitPassed || !strings.Contains(out, "✓ Every image the chart renders is in the bundle.") {
		t.Errorf("a complete bundle: exit %d\n%s", code, out)
	}
	if code, _, _ := execute(t, "check", "--chart", "./web", "--images", "all.txt", "--require-declared-images"); code != runner.ExitFailed {
		t.Errorf("an incomplete annotation with --require-declared-images: exit %d", code)
	}

	code, out, _ = execute(t, "check", "--chart", "./web", "--images", "images.txt", "--json")
	var res check.Result
	if err := json.Unmarshal([]byte(out), &res); err != nil || code != runner.ExitFailed || len(res.Missing) != 1 || res.Missing[0].Image != "docker.io/library/busybox:1.37.0" {
		t.Errorf("--json: exit %d, %+v, %v\n%s", code, res, err, out)
	}

	t.Setenv("HELM_FAIL", "1")
	if code, out, _ := execute(t, "check", "--chart", "./web", "--images", "images.txt"); code != runner.ExitError || !strings.Contains(out, "values don't meet the specifications") {
		t.Errorf("a chart that doesn't render: exit %d\n%s", code, out)
	}
}

func TestCheckRendersEveryChartTheDrillInstalls(t *testing.T) {
	t.Chdir(t.TempDir())
	args := fakeHelm(t)
	writeFile(t, "v1/Chart.yaml", "apiVersion: v2\nname: web\nversion: 1.0.0\n")
	writeFile(t, "v2/Chart.yaml", "apiVersion: v2\nname: web\nversion: 2.0.0\n")
	writeFile(t, "images.txt", "busybox:1.37.0\n")
	writeFile(t, "gapdrill.yaml", `apiVersion: gapdrill/v1alpha1
kind: Drill
metadata: {name: upgrade}
bundle: {imagesFile: images.txt}
cluster: {nodeImage: "kindest/node:v1.35.2"}
release: {chart: ./v1, name: web, namespace: site}
operations:
  - {name: install, helmInstall: {}}
  - {name: upgrade, helmUpgrade: {chart: ./v2, set: {migrate: "true"}}}
`)
	if code, out, stderr := execute(t, "check"); code != runner.ExitFailed || !strings.Contains(out, "2 charts rendered") {
		t.Fatalf("exit %d\n%s%s", code, out, stderr)
	}
	recorded, err := os.ReadFile(args)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(recorded)), "\n")
	if len(lines) != 2 || !strings.HasSuffix(lines[0], "/v1 --namespace site --kube-version v1.35.2") ||
		!strings.HasSuffix(lines[1], "/v2 --namespace site --kube-version v1.35.2 --set migrate=true") {
		t.Errorf("helm ran with\n%s", recorded)
	}
}

func TestCheckNeedsHelm(t *testing.T) {
	t.Chdir(t.TempDir())
	writeFile(t, "web/Chart.yaml", "apiVersion: v2\nname: web\nversion: 1.0.0\n")
	writeFile(t, "images.txt", "busybox:1\n")
	t.Setenv("PATH", t.TempDir())
	if code, _, stderr := execute(t, "check", "--chart", "./web", "--images", "images.txt"); code != runner.ExitUsage || !strings.Contains(stderr, "helm isn't on PATH") {
		t.Errorf("exit %d, %s", code, stderr)
	}
}

func mustGetwd(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestCheckPairwiseConfigurations(t *testing.T) {
	t.Chdir(t.TempDir())
	bin, dir := t.TempDir(), t.TempDir()
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir, "values.yaml"), "metrics:\n  enabled: false\ningress:\n  enabled: false\nredis:\n  enabled: false\n")
	write(filepath.Join(dir, "chart.yaml"), "name: web\ndependencies:\n  - name: redis\n    condition: redis.enabled\n")
	write(filepath.Join(dir, "web.yaml"), checkManifests)
	// A helm that renders an exporter only with metrics, Redis only with its
	// condition, a Redis exporter only with both, and fails to render an
	// ingress without a host.
	write(filepath.Join(bin, "helm"), `#!/bin/sh
case "$1 $2" in
"show values") cat "$FAKE/values.yaml"; exit 0 ;;
"show chart") cat "$FAKE/chart.yaml"; exit 0 ;;
esac
[ "$1" = template ] || exit 0
case " $* " in *" ingress.enabled=true "*) echo "Error: ingress.host is required" >&2; exit 1 ;; esac
cat "$FAKE/web.yaml"
case " $* " in *" metrics.enabled=true "*) printf -- '---\nkind: Deployment\nmetadata: {name: exporter}\nspec: {template: {spec: {containers: [{name: e, image: quay.io/acme/exporter:2}]}}}\n' ;; esac
case " $* " in *" redis.enabled=true "*) printf -- '---\nkind: StatefulSet\nmetadata: {name: redis}\nspec: {template: {spec: {containers: [{name: r, image: redis:7}]}}}\n' ;; esac
case " $* " in *" metrics.enabled=true "*" redis.enabled=true "*) printf -- '---\nkind: Deployment\nmetadata: {name: redis-metrics}\nspec: {template: {spec: {containers: [{name: m, image: oliver006/redis_exporter:v1}]}}}\n' ;; esac
`)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE", dir)
	writeFile(t, "web/Chart.yaml", "apiVersion: v2\nname: web\nversion: 1.0.0\n")
	writeFile(t, "images.txt", "ghcr.io/acme/migrate:1\nghcr.io/acme/web:1\nbusybox:1.37.0\nredis:7\n")

	// The default configuration's images are all in the bundle.
	if code, out, _ := execute(t, "check", "--chart", "./web", "--images", "images.txt"); code != runner.ExitPassed {
		t.Fatalf("default configuration: exit %d\n%s", code, out)
	}
	code, out, stderr := execute(t, "check", "--chart", "./web", "--images", "images.txt", "--configurations", "pairwise")
	if code != runner.ExitFailed {
		t.Fatalf("an image only metrics needs is missing: exit %d\n%s%s", code, out, stderr)
	}
	for _, want := range []string{
		"1 chart rendered · 5 workloads · 6 images · 4 bundle images",
		"Configuration coverage: 3 feature switches, 4 configurations, 3 rendered: each switch flipped on its own, then every pair of settings of the 2 that render.\n  4 of the 4 pairs of settings rendered.",
		"ingress.enabled=true doesn't render on its own, so it stays at its default: render chart ./web: helm template: Error: ingress.host is required",
		"quay.io/acme/exporter:2 · needs metrics.enabled=true · not in the bundle",
		"docker.io/library/redis:7 · needs redis.enabled=true · in the bundle",
		"docker.io/oliver006/redis_exporter:v1 · needs a combination of settings, such as metrics.enabled=true, redis.enabled=true · not in the bundle",
		"✗ 2 rendered images aren't in the bundle:\n  - docker.io/oliver006/redis_exporter:v1 · Deployment redis-metrics\n  - quay.io/acme/exporter:2 · Deployment exporter",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}

	if n := strings.Count(out, "ingress.host is required"); n != 1 {
		t.Errorf("the ingress's render error is reported %d times", n)
	}

	_, out, _ = execute(t, "check", "--chart", "./web", "--images", "images.txt", "--configurations", "pairwise", "--json")
	var res check.Result
	if err := json.Unmarshal([]byte(out), &res); err != nil || res.Coverage == nil || len(res.Coverage.Dependent) != 3 || len(res.Coverage.Switches) != 3 {
		t.Fatalf("--json: %+v, %v\n%s", res.Coverage, err, out)
	}
	if ex := res.Coverage.Excluded; len(ex) != 1 || ex[0].Setting != "ingress.enabled=true" {
		t.Errorf("excluded: %+v", ex)
	}
	// The default and single configurations cover three of the four pairs
	// of the two switches that render; one more configuration, which leaves
	// the ingress at its default, covers the fourth.
	if c := res.Coverage; c.Pairs != 4 || c.Covered != 4 || len(c.Configurations) != 4 {
		t.Errorf("%d of %d pairs in %d configurations", c.Covered, c.Pairs, len(c.Configurations))
	}
	if cfg := res.Coverage.Configurations[3]; cfg.Kind != "pairwise" || cfg.Error != "" ||
		!reflect.DeepEqual(cfg.Settings, map[string]bool{"metrics.enabled": true, "redis.enabled": true}) {
		t.Errorf("pairwise configuration: %+v", cfg)
	}
	if code, _, stderr := execute(t, "check", "--chart", "./web", "--images", "images.txt", "--configurations", "all"); code != runner.ExitUsage || !strings.Contains(stderr, "default or pairwise") {
		t.Errorf("an unknown --configurations: exit %d, %s", code, stderr)
	}
}

// A switch only the upgrade's chart has is covered too: the site's settings
// carry through the upgrade.
func TestCheckPairwiseCoversUpgradeCharts(t *testing.T) {
	t.Chdir(t.TempDir())
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "helm"), []byte(`#!/bin/sh
case "$1 $2" in
"show values") cat "$3/values.yaml"; exit 0 ;;
"show chart") cat "$3/Chart.yaml"; exit 0 ;;
esac
[ "$1" = template ] || exit 0
printf 'kind: Deployment\nmetadata: {name: web}\nspec: {template: {spec: {containers: [{name: w, image: busybox:1.37.0}]}}}\n'
case "$3 $* " in */v2\ *" tracing.enabled=true "*) printf -- '---\nkind: DaemonSet\nmetadata: {name: agent}\nspec: {template: {spec: {containers: [{name: a, image: jaegertracing/jaeger-agent:1}]}}}\n' ;; esac
`), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	writeFile(t, "v1/Chart.yaml", "apiVersion: v2\nname: web\nversion: 1.0.0\n")
	writeFile(t, "v1/values.yaml", "metrics:\n  enabled: false\n")
	writeFile(t, "v2/Chart.yaml", "apiVersion: v2\nname: web\nversion: 2.0.0\n")
	writeFile(t, "v2/values.yaml", "metrics:\n  enabled: true\ntracing:\n  enabled: false\n")
	writeFile(t, "images.txt", "busybox:1.37.0\n")
	writeFile(t, "gapdrill.yaml", `apiVersion: gapdrill/v1alpha1
kind: Drill
metadata: {name: upgrade}
bundle: {imagesFile: images.txt}
cluster: {nodeImage: "kindest/node:v1.35.2"}
release: {chart: ./v1, name: web, namespace: site}
operations:
  - {name: install, helmInstall: {}}
  - {name: upgrade, helmUpgrade: {chart: ./v2}}
`)
	code, out, stderr := execute(t, "check", "--configurations", "pairwise", "--json")
	var res check.Result
	if err := json.Unmarshal([]byte(out), &res); err != nil || code != runner.ExitFailed || res.Coverage == nil {
		t.Fatalf("exit %d, %v\n%s%s", code, err, out, stderr)
	}
	if got := res.Coverage.Switches; !reflect.DeepEqual(got, []string{"metrics.enabled", "tracing.enabled"}) {
		t.Errorf("switches: %v", got)
	}
	// metrics.enabled defaults to false in the release chart, the first to
	// have it, so true is the setting flipped on its own.
	if cfg := res.Coverage.Configurations[0]; cfg.Kind != "single" || !reflect.DeepEqual(cfg.Settings, map[string]bool{"metrics.enabled": true}) {
		t.Errorf("first configuration: %+v", cfg)
	}
	dep := res.Coverage.Dependent
	if len(dep) != 1 || dep[0].Image != "docker.io/jaegertracing/jaeger-agent:1" || !reflect.DeepEqual(dep[0].Needs, []string{"tracing.enabled=true"}) || dep[0].InBundle {
		t.Errorf("dependent: %+v", dep)
	}
}

// A registry override check renders the chart with its registry values
// pointed at a site's registry and names the images that don't move: here a
// hook's hard-coded image, and, in the pairwise configurations, an
// exporter's.
func TestCheckRegistryOverride(t *testing.T) {
	t.Chdir(t.TempDir())
	bin, dir := t.TempDir(), t.TempDir()
	values := "global:\n  imageRegistry: \"\"\nimage:\n  repository: ghcr.io/acme/web\nmetrics:\n  enabled: false\n"
	writeFile(t, "web/Chart.yaml", "apiVersion: v2\nname: web\nversion: 1.0.0\nannotations:\n  helm.sh/images: |\n"+
		"    - {name: web, image: ghcr.io/acme/web:1}\n    - {name: helper, image: ghcr.io/acme/helper:1}\n    - {name: retired, image: ghcr.io/acme/retired:1}\n")
	writeFile(t, "web/values.yaml", values)
	writeFile(t, filepath.Join(dir, "values.yaml"), values)
	writeFile(t, filepath.Join(dir, "chart.yaml"), "name: web\n")
	// A helm that moves the web image, and the helper image it passes to its
	// program, to the registry global.imageRegistry names, but not the
	// migration Job's image or the exporter's.
	writeFile(t, filepath.Join(bin, "helm"), `#!/bin/sh
case "$1 $2" in
"show values") cat "$FAKE/values.yaml"; exit 0 ;;
"show chart") cat "$FAKE/chart.yaml"; exit 0 ;;
esac
[ "$1" = template ] || exit 0
reg=ghcr.io
case " $* " in *" global.imageRegistry=registry.gapdrill.invalid "*)
  if [ -n "$FAIL_OVERRIDE" ]; then echo "Error: bad registry" >&2; exit 1; fi
  reg=registry.gapdrill.invalid ;;
esac
printf -- 'kind: Deployment\nmetadata: {name: web}\nspec: {template: {spec: {containers: [{name: web, image: %s/acme/web:1, env: [{name: HELPER_IMAGE, value: "%s/acme/helper:1"}]}]}}}\n' "$reg" "$reg"
printf -- '---\nkind: Job\nmetadata: {name: migrate}\nspec: {template: {spec: {containers: [{name: m, image: "busybox:1.37.0"}]}}}\n'
case " $* " in *" metrics.enabled=true "*) printf -- '---\nkind: Deployment\nmetadata: {name: exporter}\nspec: {template: {spec: {containers: [{name: e, image: quay.io/acme/exporter:2}]}}}\n' ;; esac
if [ -n "$HELPER_RUNS" ]; then printf -- '---\nkind: Deployment\nmetadata: {name: helper}\nspec: {template: {spec: {containers: [{name: h, image: %s/acme/helper:1}]}}}\n' "$reg"; fi
`)
	if err := os.Chmod(filepath.Join(bin, "helm"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE", dir)
	writeFile(t, "all.txt", "ghcr.io/acme/web:1\nghcr.io/acme/helper:1\nbusybox:1.37.0\nquay.io/acme/exporter:2\n")
	writeFile(t, "no-helper.txt", "ghcr.io/acme/web:1\nbusybox:1.37.0\n")

	// Without the flag, the check lists the passed image and suggests the
	// override.
	code, out, _ := execute(t, "check", "--chart", "./web", "--images", "all.txt")
	for _, want := range []string{
		"1 chart rendered · 2 workloads · 2 images · 4 bundle images",
		"✓ The 1 image containers pass to their programs is in the bundle too.",
		"A site can point images at its own registry with 2 values, such as global.imageRegistry. To check that they move every image: --registry-override auto",
	} {
		if code != runner.ExitPassed || !strings.Contains(out, want) {
			t.Errorf("exit %d, output lacks %q:\n%s", code, want, out)
		}
	}
	// The annotation may declare a passed image: it's named.
	if strings.Contains(out, "lists ghcr.io/acme/helper:1") || !strings.Contains(out, "lists ghcr.io/acme/retired:1, which no rendered workload names") {
		t.Errorf("the annotation's passed image:\n%s", out)
	}
	// A passed image the bundle lacks is a warning, since the program may
	// never start it, unless --require-passed-images.
	warning := "⚠ The 1 image containers pass to their programs isn't in the bundle. The programs start them at runtime, depending on their settings; --require-passed-images fails the check on them:\n  - ghcr.io/acme/helper:1 · Deployment web (env HELPER_IMAGE)\n"
	if code, out, _ := execute(t, "check", "--chart", "./web", "--images", "no-helper.txt"); code != runner.ExitPassed || !strings.Contains(out, warning) {
		t.Errorf("a passed image missing from the bundle: exit %d\n%s", code, out)
	}
	if code, out, _ := execute(t, "check", "--chart", "./web", "--images", "no-helper.txt", "--require-passed-images"); code != runner.ExitFailed || !strings.Contains(out, warning) {
		t.Errorf("--require-passed-images: exit %d\n%s", code, out)
	}
	code, out, _ = execute(t, "check", "--chart", "./web", "--images", "no-helper.txt", "--json")
	var plain check.Result
	if err := json.Unmarshal([]byte(out), &plain); err != nil || code != runner.ExitPassed || len(plain.Missing) != 0 ||
		!reflect.DeepEqual(plain.Passed, []check.Passed{{Image: "ghcr.io/acme/helper:1", Workloads: []string{"Deployment web (env HELPER_IMAGE)"}}}) {
		t.Errorf("--json: exit %d, %+v, %v", code, plain, err)
	}

	// An image one workload passes and another runs is a rendered image.
	t.Setenv("HELPER_RUNS", "1")
	code, out, _ = execute(t, "check", "--chart", "./web", "--images", "no-helper.txt", "--json")
	var runs check.Result
	if err := json.Unmarshal([]byte(out), &runs); err != nil || code != runner.ExitFailed || len(runs.Passed) != 0 ||
		len(runs.Missing) != 1 || runs.Missing[0].Image != "ghcr.io/acme/helper:1" {
		t.Errorf("a passed image another workload runs: exit %d, %+v, %v", code, runs, err)
	}
	t.Setenv("HELPER_RUNS", "")

	notMoved := "✗ 1 of 3 images still names another registry, so a site that serves images only from its own registry can't pull it:\n  - docker.io/library/busybox:1.37.0 · Job migrate\n"
	for _, flag := range []string{"auto", "global.imageRegistry"} {
		code, out, _ := execute(t, "check", "--chart", "./web", "--images", "all.txt", "--registry-override", flag)
		if code != runner.ExitFailed || !strings.Contains(out, notMoved) {
			t.Errorf("--registry-override %s: exit %d\n%s", flag, code, out)
		}
	}
	if _, out, _ := execute(t, "check", "--chart", "./web", "--images", "all.txt", "--registry-override", "auto"); !strings.Contains(out,
		"Registry override: global.imageRegistry=registry.gapdrill.invalid and image.repository=registry.gapdrill.invalid/acme/web.\n") {
		t.Errorf("the values set:\n%s", out)
	}
	if code, out, _ := execute(t, "check", "--chart", "./web", "--images", "all.txt", "--registry-override", "image.repository"); code != runner.ExitFailed ||
		!strings.Contains(out, "✗ 3 of 3 images still name another registry, so a site that serves images only from its own registry can't pull them:") {
		t.Errorf("a value the chart ignores: exit %d\n%s", code, out)
	}

	// With pairwise, the override applies to every configuration too.
	code, out, _ = execute(t, "check", "--chart", "./web", "--images", "all.txt", "--registry-override", "auto", "--configurations", "pairwise", "--json")
	var res check.Result
	if err := json.Unmarshal([]byte(out), &res); err != nil || code != runner.ExitFailed || res.Override == nil {
		t.Fatalf("--json: exit %d, %v\n%s", code, err, out)
	}
	o := res.Override
	var moved []string
	for _, m := range o.NotMoved {
		moved = append(moved, m.Image)
	}
	if o.Configurations != 2 || o.Images != 4 || !reflect.DeepEqual(moved, []string{"docker.io/library/busybox:1.37.0", "quay.io/acme/exporter:2"}) ||
		!reflect.DeepEqual(o.Set, []string{"global.imageRegistry=registry.gapdrill.invalid", "image.repository=registry.gapdrill.invalid/acme/web"}) {
		t.Errorf("pairwise override: %+v", o)
	}

	t.Setenv("FAIL_OVERRIDE", "1")
	if code, out, _ := execute(t, "check", "--chart", "./web", "--images", "all.txt", "--registry-override", "auto"); code != runner.ExitError ||
		!strings.Contains(out, "⚠ The chart didn't render with the override: render chart ./web: helm template: Error: bad registry") {
		t.Errorf("a chart that doesn't render with the override: exit %d\n%s", code, out)
	}
	for _, bad := range []string{"", "a=b", "auto,global.imageRegistry", "global.", "a b"} {
		if code, _, stderr := execute(t, "check", "--chart", "./web", "--images", "all.txt", "--registry-override", bad); code != runner.ExitUsage ||
			!strings.Contains(stderr, "--registry-override takes auto") {
			t.Errorf("--registry-override %q: exit %d, %s", bad, code, stderr)
		}
	}
}

// Bitnami's charts join an image's registry value and repository value, so
// moving both names the registry twice. "auto" leaves out the repository
// values it finds joined, and values placed like them.
func TestCheckRegistryOverrideJoined(t *testing.T) {
	t.Chdir(t.TempDir())
	bin, dir := t.TempDir(), t.TempDir()
	values := `global: {imageRegistry: ""}
image: {registry: docker.io, repository: bitnami/web}
metrics:
  enabled: false
  image: {registry: docker.io, repository: bitnami/exporter}
git:
  enabled: false
  image: {registry: docker.io, repository: bitnami/git}
`
	writeFile(t, "web/Chart.yaml", "apiVersion: v2\nname: web\nversion: 1.0.0\n")
	writeFile(t, "web/values.yaml", values)
	writeFile(t, filepath.Join(dir, "values.yaml"), values)
	writeFile(t, filepath.Join(dir, "chart.yaml"), "name: web\n")
	// Like Bitnami's common.images.image: global.imageRegistry wins over an
	// image's registry, and is joined to its repository. The git image needs
	// a URL, so no configuration renders it. SIDECAR adds an image whose
	// chart ignores its registry value; TWO_REGISTRIES joins both registries,
	// and FIXED joins the global one twice to a fixed path. NEED_REPO fails
	// the override without image.repository.
	writeFile(t, filepath.Join(bin, "helm"), `#!/bin/sh
echo "$1" >>"$HELM_CALLS"
case "$1 $2" in
"show values") cat "$FAKE/values.yaml"; exit 0 ;;
"show chart") cat "$FAKE/chart.yaml"; exit 0 ;;
esac
[ "$1" = template ] || exit 0
greg= reg=docker.io repo=bitnami/web mreg=docker.io mrepo=bitnami/exporter metrics=false srepo=acme/sidecar prev= repos=
for a in "$@"; do
  if [ "$prev" = --set ]; then
    case "$a" in
    global.imageRegistry=*) greg=${a#*=} ;;
    image.registry=*) reg=${a#*=} ;;
    image.repository=*) repo=${a#*=}; repos="$repos image" ;;
    metrics.image.registry=*) mreg=${a#*=} ;;
    metrics.image.repository=*) mrepo=${a#*=} ;;
    metrics.enabled=*) metrics=${a#*=} ;;
    sidecar.repository=*) srepo=${a#*=} ;;
    git.enabled=true) echo "Error: git.url is required" >&2; exit 1 ;;
    esac
  fi
  prev=$a
done
if [ -n "$greg" ]; then
  case "$repos" in *image*) ;; *) if [ -n "$NEED_REPO" ]; then echo "Error: image.repository is required" >&2; exit 1; fi ;; esac
  if [ -n "$TWO_REGISTRIES" ]; then reg=$greg/$reg; else reg=$greg; fi
  if [ -n "$FIXED" ]; then reg=$greg/$greg repo=acme/fixed; fi
  mreg=$greg
fi
printf -- 'kind: Deployment\nmetadata: {name: web}\nspec: {template: {spec: {containers: [{name: web, image: "%s/%s:1"}]}}}\n' "$reg" "$repo"
if [ "$metrics" = true ]; then printf -- '---\nkind: Deployment\nmetadata: {name: exporter}\nspec: {template: {spec: {containers: [{name: e, image: "%s/%s:2"}]}}}\n' "$mreg" "$mrepo"; fi
if [ -n "$SIDECAR" ]; then printf -- '---\nkind: Deployment\nmetadata: {name: sidecar}\nspec: {template: {spec: {containers: [{name: s, image: "%s:3"}]}}}\n' "$srepo"; fi
`)
	if err := os.Chmod(filepath.Join(bin, "helm"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE", dir)
	calls := filepath.Join(t.TempDir(), "calls")
	t.Setenv("HELM_CALLS", calls)
	// renders counts the helm template runs since the last count.
	renders := func() int {
		t.Helper()
		b, _ := os.ReadFile(calls)
		if err := os.Remove(calls); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return strings.Count(string(b), "template\n")
	}
	writeFile(t, "images.txt", "bitnami/web:1\nbitnami/exporter:2\nacme/sidecar:3\n")
	override := func(args ...string) (int, string, *check.Override) {
		t.Helper()
		code, out, _ := execute(t, append([]string{"check", "--chart", "./web", "--images", "images.txt", "--json", "--registry-override"}, args...)...)
		var res check.Result
		if err := json.Unmarshal([]byte(out), &res); err != nil || res.Override == nil {
			t.Fatalf("--registry-override %v: exit %d, %v\n%s", args, code, err, out)
		}
		return code, out, res.Override
	}
	site := check.OverrideRegistry
	registries := []string{"git.image.registry=" + site, "global.imageRegistry=" + site, "image.registry=" + site, "metrics.image.registry=" + site}

	code, out, _ := execute(t, "check", "--chart", "./web", "--images", "images.txt", "--registry-override", "auto")
	for _, want := range []string{
		"  Left out git.image.repository, image.repository and metrics.image.repository: the chart joins them to a registry value, and setting both names the registry twice.\n",
		"✓ Every image the chart renders moves to the site's registry.\n",
	} {
		if code != runner.ExitPassed || !strings.Contains(out, want) {
			t.Errorf("auto: exit %d, output lacks %q:\n%s", code, want, out)
		}
	}
	// With pairwise the exporter renders, and its repository value is found
	// joined too; the git image never renders, so its value is only alike.
	code, _, o := override("auto", "--configurations", "pairwise")
	if code != runner.ExitPassed || o.Images != 2 || len(o.NotMoved) != 0 || len(o.Doubled) != 0 || !reflect.DeepEqual(o.Set, registries) ||
		!reflect.DeepEqual(o.Joined, []string{"git.image.repository", "image.repository", "metrics.image.repository"}) {
		t.Errorf("pairwise auto: exit %d, %+v", code, o)
	}

	// A value placed like a joined one stays when an image was built from
	// it, and the charts render only twice with the override.
	t.Setenv("SIDECAR", "1")
	writeFile(t, "web/values.yaml", values+"sidecar: {registry: docker.io, repository: acme/sidecar}\n")
	renders()
	code, _, o = override("auto")
	if n := renders(); code != runner.ExitPassed || n != 3 || len(o.NotMoved) != 0 || len(o.Doubled) != 0 ||
		!reflect.DeepEqual(o.Joined, []string{"git.image.repository", "image.repository", "metrics.image.repository"}) ||
		!slices.Contains(o.Set, "sidecar.repository="+site+"/acme/sidecar") || !slices.Contains(o.Set, "sidecar.registry="+site) {
		t.Errorf("a value the chart doesn't join: exit %d, %d renders, %+v", code, n, o)
	}
	t.Setenv("SIDECAR", "")
	writeFile(t, "web/values.yaml", values)

	// Named values are set as named, so an image may name the registry twice.
	doubled := "✗ 1 image names the site's registry twice, so no registry can serve it. The chart joins a registry value and a repository value that both name it; set only one:\n" +
		"  - " + site + "/" + site + "/bitnami/web:1 · Deployment web\n"
	code, out, _ = execute(t, "check", "--chart", "./web", "--images", "images.txt", "--registry-override", "image.registry,image.repository")
	if code != runner.ExitFailed || !strings.Contains(out, doubled) || strings.Contains(out, "Left out") || strings.Contains(out, "still name") {
		t.Errorf("named values: exit %d\n%s", code, out)
	}
	// An image that names the registry twice with no repository value set is
	// reported, not guessed at.
	t.Setenv("TWO_REGISTRIES", "1")
	code, _, o = override("auto")
	if code != runner.ExitFailed || len(o.Doubled) != 1 || o.Doubled[0].Image != site+"/"+site+"/bitnami/web:1" ||
		!reflect.DeepEqual(o.Joined, []string{"git.image.repository", "image.repository", "metrics.image.repository"}) {
		t.Errorf("two registries joined: exit %d, %+v", code, o)
	}
	t.Setenv("TWO_REGISTRIES", "")
	// With no value behind the image, the charts don't render again.
	t.Setenv("FIXED", "1")
	renders()
	code, _, o = override("auto")
	if n := renders(); code != runner.ExitFailed || n != 2 || len(o.Doubled) != 1 || o.Doubled[0].Image != site+"/"+site+"/acme/fixed:1" || o.Joined != nil {
		t.Errorf("a fixed path: exit %d, %d renders, %+v", code, n, o)
	}
	t.Setenv("FIXED", "")
	// A retry that doesn't render leaves the first result.
	t.Setenv("NEED_REPO", "1")
	code, _, o = override("auto")
	if code != runner.ExitFailed || o.Error != "" || len(o.Doubled) != 1 || o.Joined != nil || !slices.Contains(o.Set, "image.repository="+site+"/bitnami/web") {
		t.Errorf("a retry that doesn't render: exit %d, %+v", code, o)
	}
	t.Setenv("NEED_REPO", "")

	writeFile(t, "web/values.yaml", "global: {imageRegistry: \"\"}\nimage: {registry: docker.io, repository: bitnami/web}\n")
	if code, out, _ := execute(t, "check", "--chart", "./web", "--images", "images.txt", "--registry-override", "auto"); code != runner.ExitPassed ||
		!strings.Contains(out, "  Left out image.repository: the chart joins it to a registry value, and setting both names the registry twice.\n") {
		t.Errorf("one joined value: exit %d\n%s", code, out)
	}
}

// With --follow-releases, the check renders the charts of the HelmReleases
// a chart deploys, with the values it gives them, and checks their images
// too; without it, it says it doesn't see them.
func TestCheckFollowReleases(t *testing.T) {
	t.Chdir(t.TempDir())
	bin := t.TempDir()
	// The annotation lists the release's image too, as an umbrella chart's
	// may.
	writeFile(t, "web/Chart.yaml", "apiVersion: v2\nname: web\nversion: 1.0.0\nannotations:\n  helm.sh/images: |\n"+
		"    - {name: web, image: ghcr.io/acme/web:1}\n    - {name: db, image: ghcr.io/acme/db:2}\n")
	// db.tls.enabled=true passes tls to the release, whose chart then
	// needs a certificate it isn't given.
	writeFile(t, filepath.Join(bin, "helm"), `#!/bin/sh
case "$1 $2" in
"show values") printf 'db:\n  tls:\n    enabled: false\n'; exit 0 ;;
"show chart") printf 'name: web\n'; exit 0 ;;
esac
case "$1" in
pull)
  if [ -n "$PULL_FAIL" ]; then echo "Error: $PULL_FAIL" >&2; exit 1; fi
  while [ $# -gt 0 ]; do [ "$1" = --untardir ] && untar=$2; shift; done
  mkdir -p "$untar/db" && printf 'name: db\n' >"$untar/db/Chart.yaml" ;;
template)
  case "$3" in
  */web)
    printf 'kind: Deployment\nmetadata: {name: web}\nspec: {template: {spec: {containers: [{name: web, image: "ghcr.io/acme/web:1"}]}}}\n'
    printf -- '---\napiVersion: source.toolkit.fluxcd.io/v1\nkind: HelmRepository\nmetadata: {name: charts}\nspec: {url: "https://charts.example"}\n'
    tls=false
    case " $* " in *" db.tls.enabled=true "*) tls=true ;; esac
    printf -- '---\napiVersion: helm.toolkit.fluxcd.io/v2\nkind: HelmRelease\nmetadata: {name: db}\nspec: {targetNamespace: apps, chart: {spec: {chart: db, sourceRef: {kind: HelmRepository, name: charts}}}, values: {tag: "2", tls: %s}}\n' "$tls" ;;
  *)
    tag=1
    for v; do case "$v" in *.json) grep -q '"tag":"2"' "$v" && tag=2; grep -q '"tls":true' "$v" && { echo "Error: tls needs a certificate" >&2; exit 1; } ;; esac; done
    printf 'kind: StatefulSet\nmetadata: {name: %s}\nspec: {template: {spec: {containers: [{name: db, image: "ghcr.io/acme/db:%s"}]}}}\n' "$2" "$tag" ;;
  esac ;;
esac
`)
	if err := os.Chmod(filepath.Join(bin, "helm"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	writeFile(t, "web.txt", "ghcr.io/acme/web:1\n")
	writeFile(t, "all.txt", "ghcr.io/acme/web:1\nghcr.io/acme/db:2\n")

	code, out, _ := execute(t, "check", "--chart", "./web", "--images", "web.txt")
	for _, want := range []string{
		"1 chart rendered · 1 workload · 1 image",
		"✓ Every image the chart renders is in the bundle.",
		"The chart deploys 1 release through Flux HelmReleases or Argo CD Applications, whose images this check doesn't see. To render their charts too: --follow-releases\n",
		"lists ghcr.io/acme/db:2, which no rendered workload names",
	} {
		if code != runner.ExitPassed || !strings.Contains(out, want) {
			t.Errorf("without --follow-releases: exit %d, output lacks %q:\n%s", code, want, out)
		}
	}

	// The release's image is checked, with the values the chart gives it.
	// The annotation needn't list it, but may.
	code, out, _ = execute(t, "check", "--chart", "./web", "--images", "web.txt", "--follow-releases")
	for _, want := range []string{
		"1 chart rendered · 2 workloads · 2 images",
		"✗ 1 rendered image isn't in the bundle:\n  - ghcr.io/acme/db:2 · StatefulSet apps-db (HelmRelease web/db)\n",
		"Followed releases (1), rendered with the values the chart gives them; their images are checked above:\n" +
			"  - HelmRelease web/db · chart db from https://charts.example · 1 workload\n",
		"✓ The image annotation (helm.sh/images) lists exactly the rendered images.",
	} {
		if code != runner.ExitFailed || !strings.Contains(out, want) {
			t.Errorf("--follow-releases: exit %d, output lacks %q:\n%s", code, want, out)
		}
	}
	if strings.Contains(out, "To render their charts too") {
		t.Errorf("the hint with --follow-releases:\n%s", out)
	}
	code, out, _ = execute(t, "check", "--chart", "./web", "--images", "all.txt", "--follow-releases", "--json")
	var res check.Result
	if err := json.Unmarshal([]byte(out), &res); err != nil || code != runner.ExitPassed || res.Unfollowed != 0 ||
		!reflect.DeepEqual(res.Releases, []check.Release{{Owner: "HelmRelease web/db", Source: "chart db from https://charts.example", Release: "apps-db", Namespace: "apps", Workloads: 1}}) {
		t.Errorf("--json: exit %d, %+v, %v", code, res, err)
	}

	writeFile(t, "web/Chart.yaml", "apiVersion: v2\nname: web\nversion: 1.0.0\nannotations:\n  helm.sh/images: |\n    - {name: web, image: ghcr.io/acme/web:1}\n")
	if code, out, _ := execute(t, "check", "--chart", "./web", "--images", "all.txt", "--follow-releases", "--require-declared-images"); code != runner.ExitPassed ||
		!strings.Contains(out, "✓ The image annotation (helm.sh/images) lists exactly the rendered images.") {
		t.Errorf("an annotation without the release's images: exit %d\n%s", code, out)
	}

	// A release that doesn't render in another configuration, which needs
	// values a site would give, doesn't fail the check.
	code, out, _ = execute(t, "check", "--chart", "./web", "--images", "all.txt", "--follow-releases", "--configurations", "pairwise")
	for _, want := range []string{
		"  - HelmRelease web/db · chart db from https://charts.example · 1 workload\n" +
			"    ⚠ didn't render in 1 other configuration: helm template: Error: tls needs a certificate\n",
		"  1 release didn't render in some other configurations, which need values a site would give; its images in those aren't checked.\n",
	} {
		if code != runner.ExitPassed || !strings.Contains(out, want) {
			t.Errorf("pairwise: exit %d, output lacks %q:\n%s", code, want, out)
		}
	}
	// With the setting as the drill's values, it's an error.
	if code, out, _ := execute(t, "check", "--chart", "./web", "--images", "all.txt", "--follow-releases", "--set", "db.tls.enabled=true"); code != runner.ExitError ||
		!strings.Contains(out, "  ✗ HelmRelease web/db couldn't be rendered: helm template: Error: tls needs a certificate\n") {
		t.Errorf("a release the drill's values don't render: exit %d\n%s", code, out)
	}

	// A release whose chart can't be fetched leaves its images unchecked.
	t.Setenv("PULL_FAIL", "chart db not found")
	code, out, _ = execute(t, "check", "--chart", "./web", "--images", "all.txt", "--follow-releases")
	for _, want := range []string{
		"✓ Every image the chart renders is in the bundle.",
		"  ✗ HelmRelease web/db couldn't be rendered: helm pull: Error: chart db not found\n  1 release couldn't be rendered, so its images aren't checked.\n",
	} {
		if code != runner.ExitError || !strings.Contains(out, want) {
			t.Errorf("a release that can't be fetched: exit %d, output lacks %q:\n%s", code, want, out)
		}
	}
}
