// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

// Package check compares the images a chart renders, and the images it
// declares, with an offline bundle, without a cluster.
package check

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/util/yaml"

	"github.com/gapdrill/gapdrill/internal/mirror"
)

// Workload is a rendered object that runs pods, and the images it names.
type Workload struct {
	// Name is the kind and name, such as "CronJob demo-cleanup".
	Name   string
	Images []string
	// Passed lists the images its containers pass to the programs they run,
	// which start them at runtime: an operator's CSI_ATTACHER_IMAGE, for
	// example.
	Passed []PassedImage
}

// PassedImage is an image a container passes to its program in an
// environment variable or a flag whose name mentions an image.
type PassedImage struct {
	Image string
	// Via names the variable or flag, such as "env CSI_ATTACHER_IMAGE" or
	// "flag --acme-http01-solver-image".
	Via string
}

// podSpecPaths locates the pod spec in each kind of workload.
var podSpecPaths = map[string][]string{
	"Pod":                   {"spec"},
	"Deployment":            {"spec", "template", "spec"},
	"StatefulSet":           {"spec", "template", "spec"},
	"DaemonSet":             {"spec", "template", "spec"},
	"ReplicaSet":            {"spec", "template", "spec"},
	"ReplicationController": {"spec", "template", "spec"},
	"Job":                   {"spec", "template", "spec"},
	"CronJob":               {"spec", "jobTemplate", "spec", "template", "spec"},
}

// RenderedWorkloads reads `helm template` output and returns the workloads
// in it with the images their containers and init containers name, in the
// order they appear. Other objects are ignored.
func RenderedWorkloads(manifests string) ([]Workload, error) {
	dec := yaml.NewYAMLOrJSONDecoder(strings.NewReader(manifests), 4096)
	var out []Workload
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
			continue // an empty document between separators
		}
		kind, _ := obj["kind"].(string)
		if kind == "List" {
			items, _ := obj["items"].([]any)
			for _, item := range items {
				if m, ok := item.(map[string]any); ok {
					if w, ok := workload(m); ok {
						out = append(out, w)
					}
				}
			}
			continue
		}
		if w, ok := workload(obj); ok {
			out = append(out, w)
		}
	}
}

func workload(obj map[string]any) (Workload, bool) {
	kind, _ := obj["kind"].(string)
	path, ok := podSpecPaths[kind]
	if !ok {
		return Workload{}, false
	}
	name, _ := lookup(obj, "metadata", "name").(string)
	spec, _ := lookup(obj, path...).(map[string]any)
	w := Workload{Name: kind + " " + name}
	meta, _ := lookup(obj, append(slices.Clone(path[:len(path)-1]), "metadata")...).(map[string]any)
	injected := istioInjected(meta)
	seen := map[string]bool{}
	passed := map[PassedImage]bool{}
	for _, field := range []string{"initContainers", "containers"} {
		containers, _ := spec[field].([]any)
		for _, c := range containers {
			cm, _ := c.(map[string]any)
			image, _ := cm["image"].(string)
			if injected && strings.TrimSpace(image) == "auto" {
				image = "" // Istio's injector puts its proxy image there
			}
			if strings.TrimSpace(image) != "" && !seen[image] {
				seen[image] = true
				w.Images = append(w.Images, strings.TrimSpace(image))
			}
			for _, p := range passedImages(cm) {
				if !passed[p] {
					passed[p] = true
					w.Passed = append(w.Passed, p)
				}
			}
		}
	}
	return w, true
}

// istioInjected reports whether Istio injects its proxy into a pod, given
// the pod template's metadata. Istio's gateway charts name the proxy
// container's image "auto", which the injector replaces.
func istioInjected(meta map[string]any) bool {
	if _, ok := lookup(meta, "annotations", "inject.istio.io/templates").(string); ok {
		return true
	}
	for _, field := range []string{"labels", "annotations"} {
		if v, _ := lookup(meta, field, "sidecar.istio.io/inject").(string); v == "true" {
			return true
		}
	}
	return false
}

// passedImages finds the images a container passes to its program: the
// values of environment variables whose names contain IMAGE, and of flags
// whose names contain "image", as --flag=value or --flag value. Only full
// references with a tag or digest count, since a bare repository is often a
// prefix the program completes.
func passedImages(container map[string]any) []PassedImage {
	var out []PassedImage
	env, _ := container["env"].([]any)
	for _, e := range env {
		m, _ := e.(map[string]any)
		name, _ := m["name"].(string)
		value, _ := m["value"].(string)
		if strings.Contains(strings.ToUpper(name), "IMAGE") && isImageRef(value) {
			out = append(out, PassedImage{Image: strings.TrimSpace(value), Via: "env " + name})
		}
	}
	for _, field := range []string{"command", "args"} {
		list, _ := container[field].([]any)
		for i, a := range list {
			arg, _ := a.(string)
			if !strings.HasPrefix(arg, "-") {
				continue
			}
			flag, value, inline := strings.Cut(arg, "=")
			if !inline && i+1 < len(list) {
				value, _ = list[i+1].(string)
			}
			if strings.Contains(strings.ToLower(flag), "image") && isImageRef(value) {
				out = append(out, PassedImage{Image: strings.TrimSpace(value), Via: "flag " + flag})
			}
		}
	}
	return out
}

// isImageRef reports whether s is an image reference with a tag or digest.
func isImageRef(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || strings.ContainsAny(s, " \t\n\"'{}$,;") || strings.Contains(s, "://") {
		return false
	}
	if last := s[strings.LastIndex(s, "/")+1:]; !strings.Contains(last, ":") && !strings.Contains(last, "@") {
		return false
	}
	_, err := mirror.Parse(s)
	return err == nil
}

func lookup(obj map[string]any, path ...string) any {
	var cur any = obj
	for _, key := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[key]
	}
	return cur
}

// ImagesOf maps each image the workloads' containers run to the workloads,
// sorted.
func ImagesOf(workloads []Workload) map[string][]string {
	byImage := map[string]map[string]bool{}
	for _, w := range workloads {
		for _, img := range w.Images {
			if byImage[img] == nil {
				byImage[img] = map[string]bool{}
			}
			byImage[img][w.Name] = true
		}
	}
	return sortedSets(byImage)
}

// PassedOf maps each image the workloads pass to their programs to the
// workloads and how they pass it, as in "Deployment csi (env
// CSI_ATTACHER_IMAGE)", sorted. A workload that runs the image it passes
// isn't listed for it: ImagesOf has it.
func PassedOf(workloads []Workload) map[string][]string {
	byImage := map[string]map[string]bool{}
	for _, w := range workloads {
		for _, p := range w.Passed {
			if slices.Contains(w.Images, p.Image) {
				continue
			}
			if byImage[p.Image] == nil {
				byImage[p.Image] = map[string]bool{}
			}
			byImage[p.Image][w.Name+" ("+p.Via+")"] = true
		}
	}
	return sortedSets(byImage)
}

func sortedSets(m map[string]map[string]bool) map[string][]string {
	out := make(map[string][]string, len(m))
	for k, set := range m {
		for v := range set {
			out[k] = append(out[k], v)
		}
		sort.Strings(out[k])
	}
	return out
}
