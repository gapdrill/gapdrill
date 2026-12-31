// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package check

import (
	"sort"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/gapdrill/gapdrill/internal/mirror"
)

// OverrideRegistry is the registry a registry override check points the
// charts' images at. The .invalid top-level domain never resolves (RFC
// 2606), so no image can name it by chance.
const OverrideRegistry = "registry.gapdrill.invalid"

// Override is what a registry override check found: whether the charts'
// values can move every image to the site's registry, the way a site that
// can't configure containerd mirrors installs them.
type Override struct {
	// Set lists the values set, as key=value.
	Set      []string `json:"set"`
	Registry string   `json:"registry"`
	// Configurations counts the configurations rendered with the override:
	// the default one, and with pairwise every one that renders.
	Configurations int `json:"configurations"`
	// Images counts the images the charts render with the override.
	Images int `json:"images"`
	// NotMoved lists the images that still name another registry.
	NotMoved []Image `json:"notMoved"`
	// Error says why the charts didn't render with the override.
	Error string `json:"error,omitempty"`
}

// RegistryValues returns the values in a chart's values.yaml that a site
// changes to pull images from its own registry, each with the value that
// points it at OverrideRegistry:
//
//   - registry values, named registry or registryUrl or ending in Registry
//     (such as global.imageRegistry), with a string or empty value that
//     isn't a URL, are set to the registry;
//   - repository and image values, named repository or image or ending in
//     Repository or Image, whose value is an image repository or reference,
//     keep their path, and any tag or digest, under the registry:
//     quay.io/acme/web becomes registry.gapdrill.invalid/acme/web.
//
// Values inside lists, and keys --set can't address plainly, are left out.
func RegistryValues(valuesYAML []byte) (map[string]string, error) {
	var values map[string]any
	if err := yaml.Unmarshal(valuesYAML, &values); err != nil {
		return nil, err
	}
	out := map[string]string{}
	var walk func(prefix string, m map[string]any)
	walk = func(prefix string, m map[string]any) {
		for k, v := range m {
			if strings.ContainsAny(k, ".[],=\\ ") {
				continue
			}
			path := k
			if prefix != "" {
				path = prefix + "." + k
			}
			if sub, ok := v.(map[string]any); ok {
				walk(path, sub)
				continue
			}
			s, isString := v.(string)
			switch {
			case isRegistryKey(k) && (v == nil || isString && !strings.Contains(s, "://")):
				out[path] = OverrideRegistry
			case (isRepositoryKey(k) || isImageKey(k)) && isString:
				if moved, ok := relocate(s); ok {
					out[path] = moved
				}
			}
		}
	}
	walk("", values)
	return out, nil
}

func isRegistryKey(k string) bool {
	return k == "registry" || strings.EqualFold(k, "registryUrl") || strings.HasSuffix(k, "Registry")
}

func isRepositoryKey(k string) bool {
	return k == "repository" || strings.HasSuffix(k, "Repository")
}

func isImageKey(k string) bool {
	return k == "image" || strings.HasSuffix(k, "Image")
}

// relocate moves an image repository or reference, such as
// quay.io/acme/web or quay.io/acme/web:1, to OverrideRegistry, keeping its
// path and any tag or digest.
func relocate(ref string) (string, bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.ContainsAny(ref, " {}$") || strings.Contains(ref, "://") {
		return "", false
	}
	img, err := mirror.Parse(ref)
	if err != nil {
		return "", false
	}
	moved := OverrideRegistry + "/" + img.Repository
	// Parse gives a bare repository the latest tag; keep only a tag the
	// value names.
	if last := ref[strings.LastIndex(ref, "/")+1:]; strings.Contains(strings.Split(last, "@")[0], ":") {
		moved += ":" + img.Tag
	}
	if img.Digest != "" {
		moved += "@" + img.Digest
	}
	return moved, true
}

// overrideSet gives the values to set: every one the charts have for
// "auto", or the named ones, each with the value RegistryValues gives it or,
// for a value the charts don't have, the registry.
func overrideSet(names []string, found map[string]string) map[string]string {
	set := map[string]string{}
	if len(names) == 1 && names[0] == "auto" {
		for k, v := range found {
			set[k] = v
		}
		return set
	}
	for _, n := range names {
		if v, ok := found[n]; ok {
			set[n] = v
		} else {
			set[n] = OverrideRegistry
		}
	}
	return set
}

// notMoved returns the images that don't name the override registry.
func notMoved(images map[string][]string) []Image {
	out := []Image{}
	for _, img := range sortedKeys(images) {
		if registryOf(img) != OverrideRegistry {
			out = append(out, Image{Image: img, Workloads: images[img]})
		}
	}
	return out
}

func registryOf(img string) string {
	if parsed, err := mirror.Parse(img); err == nil {
		return parsed.Registry
	}
	return ""
}

func settings(set map[string]string) []string {
	out := make([]string, 0, len(set))
	for k, v := range set {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}
