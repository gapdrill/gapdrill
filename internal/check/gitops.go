// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package check

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"

	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
)

// Release is a release a rendered chart deploys through a GitOps
// controller, a Flux HelmRelease or an Argo CD Application, and what came
// of rendering its chart with --follow-releases.
type Release struct {
	// Owner names the object, such as "HelmRelease bigbang/kyverno".
	Owner string `json:"owner"`
	// Source says where its chart comes from.
	Source    string `json:"source,omitempty"`
	Release   string `json:"release,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	// Workloads counts the workloads its chart rendered.
	Workloads int `json:"workloads"`
	// Note says where the render may differ from the controller's.
	Note string `json:"note,omitempty"`
	// Skipped says why it isn't followed: something this check doesn't
	// read, such as an ApplicationSet or a source defined outside the chart.
	Skipped string `json:"skipped,omitempty"`
	// Error says why its chart couldn't be fetched or rendered with the
	// drill's values.
	Error string `json:"error,omitempty"`
	// Optional marks a release only configurations other than the default
	// deploy, with --configurations pairwise.
	Optional bool `json:"optional,omitempty"`
	// FailedConfigurations counts the other configurations in which it
	// didn't render, with --configurations pairwise, and ConfigurationError
	// says why the first didn't. Like a setting that doesn't render on its
	// own, these need values a site would give, so they don't fail the check.
	FailedConfigurations int    `json:"failedConfigurations,omitempty"`
	ConfigurationError   string `json:"configurationError,omitempty"`
}

// chartSource is where a followed release's chart comes from.
type chartSource struct {
	// kind is "helm" (a chart repository), "oci" (url is the chart) or
	// "git" (chart is a path in the repository).
	kind    string
	url     string
	chart   string
	version string // a version or constraint; for git, the revision
}

func (s chartSource) String() string {
	switch s.kind {
	case "helm":
		return strings.Join(strings.Fields(fmt.Sprintf("chart %s %s from %s", s.chart, s.version, s.url)), " ")
	case "oci":
		return strings.TrimSpace(s.url + " " + s.version)
	default:
		rev := s.version
		if rev == "" {
			rev = "HEAD"
		}
		return fmt.Sprintf("%s in %s @ %s", s.chart, s.url, rev)
	}
}

// key identifies the chart for the fetch cache.
func (s chartSource) key() string {
	return strings.Join([]string{s.kind, s.url, s.chart, s.version}, "\x00")
}

// deployment is a release found in rendered manifests, ready to render.
type deployment struct {
	owner     string
	source    chartSource
	release   string
	namespace string
	values    map[string]any
	// set holds Argo CD's parameters, as --set or --set-string values.
	set []setValue
	// valueFiles are paths of values files in the chart, or with fromRoot
	// in the git repository that holds it.
	valueFiles []string
	fromRoot   bool
	// images are a Flux post-renderer's image replacements.
	images []imageChange
	note   string
	skip   string
	err    error
}

type setValue struct{ flag, value string }

// imageChange is a Kustomize image replacement.
type imageChange struct{ name, newName, newTag, digest string }

// object is a decoded manifest.
type object map[string]any

func (o object) str(path ...string) string {
	s, _ := lookup(o, path...).(string)
	return s
}

func (o object) list(path ...string) []map[string]any {
	items, _ := lookup(o, path...).([]any)
	var out []map[string]any
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func (o object) group() string {
	g, _, _ := strings.Cut(o.str("apiVersion"), "/")
	return g
}

// decodeObjects reads rendered manifests, items of Lists included.
func decodeObjects(manifests string) ([]object, error) {
	dec := k8syaml.NewYAMLOrJSONDecoder(strings.NewReader(manifests), 4096)
	var out []object
	for {
		var obj map[string]any
		err := dec.Decode(&obj)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read rendered manifests: %w", err)
		}
		if obj == nil {
			continue
		}
		if obj["kind"] == "List" {
			for _, item := range object(obj).list("items") {
				out = append(out, item)
			}
			continue
		}
		out = append(out, obj)
	}
}

// gitopsReleases finds the releases that Flux HelmReleases and Argo CD
// Applications in rendered manifests deploy, in order. ns is the namespace
// objects without one are installed in.
func gitopsReleases(manifests, ns string) ([]deployment, error) {
	objs, err := decodeObjects(manifests)
	if err != nil {
		return nil, err
	}
	nsOf := func(o object) string {
		if n := o.str("metadata", "namespace"); n != "" {
			return n
		}
		return ns
	}
	byName := map[string]object{}
	for _, o := range objs {
		byName[o.str("kind")+"/"+nsOf(o)+"/"+o.str("metadata", "name")] = o
	}
	var out []deployment
	for _, o := range objs {
		name := nsOf(o) + "/" + o.str("metadata", "name")
		switch kind := o.str("kind"); {
		case o.group() == "helm.toolkit.fluxcd.io" && kind == "HelmRelease":
			out = append(out, helmRelease(o, nsOf(o), byName))
		case o.group() == "argoproj.io" && kind == "Application":
			out = append(out, application(o, nsOf(o))...)
		case o.group() == "argoproj.io" && kind == "ApplicationSet":
			out = append(out, deployment{owner: "ApplicationSet " + name,
				skip: "its generators make Applications in the cluster, so this check can't see them"})
		}
	}
	return out, nil
}

// helmRelease reads a Flux HelmRelease: its chart, from spec.chart's
// source or spec.chartRef, and its values, spec.valuesFrom in order and
// then spec.values, merged as helm-controller merges them.
func helmRelease(o object, ns string, byName map[string]object) deployment {
	name := o.str("metadata", "name")
	d := deployment{owner: "HelmRelease " + ns + "/" + name, namespace: ns}
	target := o.str("spec", "targetNamespace")
	if target != "" {
		d.namespace = target
	}
	if d.release = o.str("spec", "releaseName"); d.release == "" {
		d.release = name
		if target != "" {
			d.release = target + "-" + name
		}
	}
	// ref finds an object the release names; Flux defaults its namespace
	// to the release's.
	ref := func(kind, name, refNS string) (object, bool) {
		if refNS == "" {
			refNS = ns
		}
		src, ok := byName[kind+"/"+refNS+"/"+name]
		if !ok {
			d.skip = fmt.Sprintf("its %s %s/%s isn't in the rendered manifests", kind, refNS, name)
		}
		return src, ok
	}
	// fromSpec reads a HelmChart template's chart and its source.
	fromSpec := func(spec object) {
		chart, version := spec.str("chart"), spec.str("version")
		if version == "*" {
			version = ""
		}
		kind := spec.str("sourceRef", "kind")
		if kind != "HelmRepository" && kind != "GitRepository" {
			d.skip = fmt.Sprintf("charts from a %s aren't followed", kind)
			return
		}
		src, ok := ref(kind, spec.str("sourceRef", "name"), spec.str("sourceRef", "namespace"))
		if !ok {
			return
		}
		switch kind {
		case "HelmRepository":
			url := src.str("spec", "url")
			if src.str("spec", "type") == "oci" || strings.HasPrefix(url, "oci://") {
				d.source = chartSource{kind: "oci", url: strings.TrimSuffix(url, "/") + "/" + chart, version: version}
			} else {
				d.source = chartSource{kind: "helm", url: url, chart: chart, version: version}
			}
		case "GitRepository":
			rev, err := gitRevision(src)
			if err != nil {
				d.skip = err.Error()
				return
			}
			d.source = chartSource{kind: "git", url: src.str("spec", "url"), chart: chart, version: rev}
			d.fromRoot = true
		}
		files, _ := lookup(spec, "valuesFiles").([]any)
		if file := spec.str("valuesFile"); file != "" {
			files = append([]any{file}, files...)
		}
		for _, f := range files {
			if file, _ := f.(string); file != "" {
				d.valueFiles = append(d.valueFiles, file)
			}
		}
		if len(d.valueFiles) > 0 && d.valueFiles[0] != "values.yaml" {
			d.note = "Flux uses its chart's valuesFiles in place of the chart's values.yaml; this check merges them over it"
		}
	}
	if spec, ok := lookup(o, "spec", "chart", "spec").(map[string]any); ok {
		fromSpec(spec)
	} else {
		switch kind := o.str("spec", "chartRef", "kind"); kind {
		case "OCIRepository":
			if src, ok := ref(kind, o.str("spec", "chartRef", "name"), o.str("spec", "chartRef", "namespace")); ok {
				d.source = chartSource{kind: "oci", url: src.str("spec", "url")}
				if digest := src.str("spec", "ref", "digest"); digest != "" {
					d.source.url += "@" + digest
				} else if d.source.version = src.str("spec", "ref", "semver"); d.source.version == "" {
					d.source.version = src.str("spec", "ref", "tag")
				}
			}
		case "HelmChart":
			if src, ok := ref(kind, o.str("spec", "chartRef", "name"), o.str("spec", "chartRef", "namespace")); ok {
				spec, _ := src["spec"].(map[string]any)
				fromSpec(spec)
			}
		case "":
			d.skip = "it names no chart"
		default:
			d.skip = fmt.Sprintf("charts from a %s aren't followed", kind)
		}
	}
	if d.skip != "" {
		return d
	}
	d.values = map[string]any{}
	for _, from := range o.list("spec", "valuesFrom") {
		if err := mergeValuesFrom(d.values, from, ns, byName); err != nil {
			d.skip = err.Error()
			return d
		}
	}
	if inline, ok := lookup(o, "spec", "values").(map[string]any); ok {
		mergeValues(d.values, inline)
	}
	for _, pr := range o.list("spec", "postRenderers") {
		k := object(pr)
		for _, img := range k.list("kustomize", "images") {
			i := object(img)
			d.images = append(d.images, imageChange{name: i.str("name"), newName: i.str("newName"), newTag: i.str("newTag"), digest: i.str("digest")})
		}
		for _, patches := range []string{"patches", "patchesStrategicMerge", "patchesJson6902"} {
			if lookup(k, "kustomize", patches) != nil {
				d.note = "its post-renderer's patches aren't applied, though its image replacements are"
			}
		}
	}
	return d
}

// mergeValuesFrom merges one entry of a HelmRelease's spec.valuesFrom into
// values. A ConfigMap or Secret that isn't in the rendered manifests is an
// error unless the entry is optional, as for helm-controller.
func mergeValuesFrom(values map[string]any, ref object, ns string, byName map[string]object) error {
	kind, name := ref.str("kind"), ref.str("name")
	key := ref.str("valuesKey")
	if key == "" {
		key = "values.yaml"
	}
	if kind != "ConfigMap" && kind != "Secret" {
		return fmt.Errorf("values from a %s aren't followed", kind)
	}
	src, ok := byName[kind+"/"+ns+"/"+name]
	optional, _ := ref["optional"].(bool)
	if !ok {
		if optional {
			return nil
		}
		return fmt.Errorf("its values %s %s/%s isn't in the rendered manifests", kind, ns, name)
	}
	content, found := lookup(src, "data", key).(string)
	if kind == "Secret" {
		if plain, ok := lookup(src, "stringData", key).(string); ok {
			content, found = plain, true
		} else if found {
			b, err := base64.StdEncoding.DecodeString(content)
			if err != nil {
				return fmt.Errorf("its values Secret %s/%s key %q isn't base64: %w", ns, name, key, err)
			}
			content = string(b)
		}
	}
	if !found {
		if optional {
			return nil
		}
		return fmt.Errorf("its values %s %s/%s has no key %q", kind, ns, name, key)
	}
	if path := ref.str("targetPath"); path != "" {
		if strings.ContainsAny(path, "[]\\") || strings.Contains(path, "..") || strings.HasPrefix(path, ".") || strings.HasSuffix(path, ".") {
			return fmt.Errorf("its values target path %q isn't followed", path)
		}
		setPath(values, strings.Split(path, "."), content)
		return nil
	}
	var m map[string]any
	if err := yaml.Unmarshal([]byte(content), &m); err != nil {
		return fmt.Errorf("its values %s %s/%s key %q: %w", kind, ns, name, key, err)
	}
	mergeValues(values, m)
	return nil
}

// gitRevision is the revision of a GitRepository Flux checks out: its
// commit, ref name, tag or branch, in that order of precedence. A semver
// range isn't resolved.
func gitRevision(src object) (string, error) {
	if v := src.str("spec", "ref", "commit"); v != "" {
		return v, nil
	}
	if v := src.str("spec", "ref", "name"); v != "" {
		return v, nil
	}
	if v := src.str("spec", "ref", "semver"); v != "" {
		return "", fmt.Errorf("its GitRepository's semver range %q isn't resolved", v)
	}
	for _, k := range []string{"tag", "branch"} {
		if v := src.str("spec", "ref", k); v != "" {
			return v, nil
		}
	}
	return "", nil
}

// application reads an Argo CD Application: a release for each Helm
// source, a chart from a chart repository or OCI registry or a chart's
// path in git, with its helm values, value files and parameters.
func application(o object, ns string) []deployment {
	name := o.str("metadata", "name")
	owner := "Application " + ns + "/" + name
	var sources []map[string]any
	if s, ok := lookup(o, "spec", "source").(map[string]any); ok {
		sources = append(sources, s)
	}
	sources = append(sources, o.list("spec", "sources")...)
	var out []deployment
	for _, s := range sources {
		src := object(s)
		repo, chart, path := src.str("repoURL"), src.str("chart"), src.str("path")
		if chart == "" && path == "" && !strings.HasPrefix(repo, "oci://") {
			continue // a source of value files for the others
		}
		d := deployment{owner: owner, namespace: o.str("spec", "destination", "namespace"), values: map[string]any{}}
		if d.namespace == "" {
			d.namespace = ns
		}
		if n := src.str("helm", "namespace"); n != "" {
			d.namespace = n
		}
		if d.release = src.str("helm", "releaseName"); d.release == "" {
			d.release = name
		}
		rev := src.str("targetRevision")
		switch {
		case strings.HasPrefix(repo, "oci://") && chart == "":
			if path != "" && path != "." {
				d.skip = fmt.Sprintf("a path (%s) in an OCI artifact isn't followed", path)
			}
			d.source = chartSource{kind: "oci", url: repo, version: rev}
		case chart != "" && strings.Contains(repo, "://") && !strings.HasPrefix(repo, "oci://"):
			d.source = chartSource{kind: "helm", url: repo, chart: chart, version: rev}
		case chart != "":
			// Argo CD names OCI chart repositories without a scheme.
			d.source = chartSource{kind: "oci", url: "oci://" + strings.TrimSuffix(strings.TrimPrefix(repo, "oci://"), "/") + "/" + chart, version: rev}
		default:
			if rev == "HEAD" {
				rev = ""
			}
			d.source = chartSource{kind: "git", url: repo, chart: path, version: rev}
		}
		for _, k := range []string{"directory", "kustomize", "plugin"} {
			if lookup(src, k) != nil {
				d.skip = fmt.Sprintf("its source is a %s, not a Helm chart", map[string]string{"directory": "directory of manifests", "kustomize": "Kustomization", "plugin": "plugin's"}[k])
			}
		}
		files, _ := lookup(src, "helm", "valueFiles").([]any)
		for _, f := range files {
			file, _ := f.(string)
			switch {
			case strings.HasPrefix(file, "$"):
				d.skip = fmt.Sprintf("its value file %s comes from another source", file)
			case strings.Contains(file, "://"):
				d.skip = fmt.Sprintf("its value file %s is a URL", file)
			case file != "":
				d.valueFiles = append(d.valueFiles, file)
			}
		}
		// valuesObject takes the place of values, as in Argo CD.
		if obj, ok := lookup(src, "helm", "valuesObject").(map[string]any); ok {
			mergeValues(d.values, obj)
		} else if text := src.str("helm", "values"); text != "" {
			var m map[string]any
			if err := yaml.Unmarshal([]byte(text), &m); err != nil {
				d.err = fmt.Errorf("its helm.values: %w", err)
			}
			mergeValues(d.values, m)
		}
		for _, p := range src.list("helm", "parameters") {
			param := object(p)
			flag := "--set"
			if force, _ := param["forceString"].(bool); force {
				flag = "--set-string"
			}
			d.set = append(d.set, setValue{flag: flag, value: param.str("name") + "=" + param.str("value")})
		}
		if lookup(src, "helm", "fileParameters") != nil {
			d.skip = "its file parameters aren't followed"
		}
		out = append(out, d)
	}
	if len(out) == 0 {
		return []deployment{{owner: owner, skip: "it has no Helm chart source"}}
	}
	return out
}

// mergeValues merges src into dst the way Helm coalesces values files:
// maps merge key by key, and anything else replaces what was there.
func mergeValues(dst, src map[string]any) {
	for k, v := range src {
		if sm, ok := v.(map[string]any); ok {
			dm, ok := dst[k].(map[string]any)
			if !ok {
				dm = map[string]any{}
				dst[k] = dm
			}
			mergeValues(dm, sm)
			continue
		}
		dst[k] = v
	}
}

// setPath sets a value at a path of keys, making maps on the way.
func setPath(values map[string]any, path []string, v any) {
	for _, k := range path[:len(path)-1] {
		next, ok := values[k].(map[string]any)
		if !ok {
			next = map[string]any{}
			values[k] = next
		}
		values = next
	}
	values[path[len(path)-1]] = v
}

// applyImages applies Kustomize image replacements to the images the
// workloads' containers run, as a Flux post-renderer does.
func applyImages(ws []Workload, changes []imageChange) {
	if len(changes) == 0 {
		return
	}
	for i := range ws {
		for j, img := range ws[i].Images {
			ws[i].Images[j] = changeImage(img, changes)
		}
	}
}

// changeImage applies the first replacement whose name is the image's
// name, without its tag or digest.
func changeImage(img string, changes []imageChange) string {
	name, tag, digest := img, "", ""
	if i := strings.Index(name, "@"); i >= 0 {
		name, digest = name[:i], name[i+1:]
	}
	if i := strings.LastIndex(name, ":"); i > strings.LastIndex(name, "/") {
		name, tag = name[:i], name[i+1:]
	}
	for _, c := range changes {
		if c.name != name {
			continue
		}
		if c.newName != "" {
			name = c.newName
		}
		if c.newTag != "" {
			tag = c.newTag
			if c.digest == "" {
				digest = ""
			}
		}
		if c.digest != "" {
			digest = c.digest
			if c.newTag == "" {
				tag = ""
			}
		}
		out := name
		if tag != "" {
			out += ":" + tag
		}
		if digest != "" {
			out += "@" + digest
		}
		return out
	}
	return img
}
