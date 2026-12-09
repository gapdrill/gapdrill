// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

// Package check compares the images a chart renders, and the images it
// declares, with an offline bundle, without a cluster.
package check

import (
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/util/yaml"
)

// Workload is a rendered object that runs pods, and the images it names.
type Workload struct {
	// Name is the kind and name, such as "CronJob demo-cleanup".
	Name   string
	Images []string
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
	seen := map[string]bool{}
	for _, field := range []string{"initContainers", "containers"} {
		containers, _ := spec[field].([]any)
		for _, c := range containers {
			cm, _ := c.(map[string]any)
			if image, _ := cm["image"].(string); strings.TrimSpace(image) != "" && !seen[image] {
				seen[image] = true
				w.Images = append(w.Images, strings.TrimSpace(image))
			}
		}
	}
	return w, true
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

// ImagesOf maps each image the workloads name to the workloads, sorted.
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
	out := make(map[string][]string, len(byImage))
	for img, ws := range byImage {
		for w := range ws {
			out[img] = append(out[img], w)
		}
		sort.Strings(out[img])
	}
	return out
}
