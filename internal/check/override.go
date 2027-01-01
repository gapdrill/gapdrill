// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package check

import (
	"slices"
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
	// Doubled lists the images that name the registry twice, such as
	// registry.gapdrill.invalid/registry.gapdrill.invalid/acme/web, which no
	// registry serves. A chart that joins a registry value and a repository
	// value renders them when both are set.
	Doubled []Image `json:"doubled,omitempty"`
	// Joined lists the repository and image values "auto" left out because
	// the charts join them to a registry value: setting them too named the
	// registry twice.
	Joined []string `json:"joined,omitempty"`
	// Error says why the charts didn't render with the override.
	Error string `json:"error,omitempty"`

	rendered []string // every image rendered with the override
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
	// value names. A reference with a digest has no tag, and keeps only the
	// digest.
	if img.Tag != "" && tagged(ref) {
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
	if isAuto(names) {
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

// tagged reports whether a reference names a tag or a digest: a bare
// repository doesn't.
func tagged(ref string) bool { return strings.Contains(ref[strings.LastIndex(ref, "/")+1:], ":") }

// isAuto reports whether the override values are "auto": every one the
// charts have.
func isAuto(names []string) bool { return len(names) == 1 && names[0] == "auto" }

// notMoved returns the images that don't name the override registry, and
// those that name it twice.
func notMoved(images map[string][]string) (out, doubled []Image) {
	out = []Image{}
	for _, img := range sortedKeys(images) {
		parsed, err := mirror.Parse(img)
		switch {
		case err != nil || parsed.Registry != OverrideRegistry:
			out = append(out, Image{Image: img, Workloads: images[img]})
		case strings.HasPrefix(parsed.Repository, OverrideRegistry+"/"):
			doubled = append(doubled, Image{Image: img, Workloads: images[img]})
		}
	}
	return out, doubled
}

// joinedValues returns the repository and image values that the images
// naming the registry twice were built from: such an image ends with the
// value's moved reference, after a registry. The charts join these values to
// a registry value, so setting both names the registry twice.
func joinedValues(set map[string]string, doubled []Image) []string {
	var out []string
	for k, v := range set {
		if v == OverrideRegistry {
			continue // a registry value
		}
		for _, d := range doubled {
			if strings.HasSuffix(d.Image, "/"+v) || strings.HasSuffix(withoutTag(d.Image), "/"+v) {
				out = append(out, k)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// joinedAlike returns the repository and image values in set placed like a
// joined one: with the same name, next to a registry value of the same name.
// image.repository joined to image.registry makes metrics.image.repository,
// next to metrics.image.registry, alike. A registry value is one set points
// at the registry itself.
func joinedAlike(set map[string]string, joined []string) []string {
	type shape struct{ leaf, registry string }
	shapes := map[shape]bool{}
	for _, j := range joined {
		parent, leaf := splitKey(j)
		for k, v := range set {
			if p, l := splitKey(k); p == parent && v == OverrideRegistry {
				shapes[shape{leaf, l}] = true
			}
		}
	}
	var out []string
	for k := range set {
		if slices.Contains(joined, k) {
			continue
		}
		parent, leaf := splitKey(k)
		for sh := range shapes {
			if sh.leaf == leaf && set[join(parent, sh.registry)] == OverrideRegistry {
				out = append(out, k)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// splitKey splits a dotted values key into its parent and its last name.
func splitKey(k string) (parent, leaf string) {
	if i := strings.LastIndex(k, "."); i >= 0 {
		return k[:i], k[i+1:]
	}
	return "", k
}

func join(parent, leaf string) string {
	if parent == "" {
		return leaf
	}
	return parent + "." + leaf
}

// relocatedPath is a moved value's path under the registry, without its tag
// or digest: bitnami/web for registry.gapdrill.invalid/bitnami/web:1.
func relocatedPath(v string) string {
	return withoutTag(strings.TrimPrefix(v, OverrideRegistry+"/"))
}

// withoutTag drops a reference's tag and digest.
func withoutTag(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		return ref[:i]
	}
	return ref
}

func settings(set map[string]string) []string {
	out := make([]string, 0, len(set))
	for k, v := range set {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}
