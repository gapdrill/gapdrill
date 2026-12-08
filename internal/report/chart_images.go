// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"fmt"
	"strings"

	"github.com/gapdrill/gapdrill/internal/chartimages"
)

// HIP0015 is the Helm proposal that defines the helm.sh/images annotation.
const HIP0015 = "https://github.com/helm/community/blob/main/hips/hip-0015.md"

// ChartImages compares the images the release's charts declare in the
// helm.sh/images annotation (HIP-0015), or Artifact Hub's
// artifacthub.io/images, with the images its workloads used.
type ChartImages struct {
	// Annotated is true when at least one of the charts has an annotation.
	Annotated bool `json:"annotated"`
	// Annotations names the annotations the declared images came from.
	Annotations []string `json:"annotations,omitempty"`
	// Declared lists the image references the annotations declare.
	Declared []string `json:"declared"`
	// Used lists every image the release's workloads named, with the
	// workloads, whether or not it could be pulled.
	Used []UsedImage `json:"used"`
	// Undeclared lists the used images no annotation declares.
	Undeclared []UsedImage `json:"undeclared,omitempty"`
	// NotUsed lists declared images no workload used during the drill.
	// Operations the drill didn't run may still need them.
	NotUsed []string `json:"notUsed,omitempty"`
	// Problems are charts or annotations that couldn't be read.
	Problems []string `json:"problems,omitempty"`
}

// UsedImage is an image and the workloads that used it.
type UsedImage struct {
	Image     string   `json:"image"`
	Workloads []string `json:"workloads"`
}

func (c *ChartImages) markdown(b *strings.Builder) {
	p := func(format string, args ...any) { fmt.Fprintf(b, format, args...) }
	p("## Images the chart declares\n\n")
	name := c.annotationName()
	switch {
	case !c.Annotated:
		p("The chart doesn't list its images in a `helm.sh/images` annotation ([HIP-0015](%s)) or Artifact Hub's `artifacthub.io/images`. `chart-images.yaml` has one for the %d image%s the release used during this drill.\n\n", HIP0015, len(c.Used), plural(len(c.Used)))
	case len(c.Undeclared) == 0 && len(c.NotUsed) == 0:
		p("Every image the release used is in the %s annotation ([HIP-0015](%s)), and every image it lists was used.\n\n", name, HIP0015)
	default:
		if n := len(c.Undeclared); n > 0 {
			p("The %s annotation ([HIP-0015](%s)) doesn't list %d image%s the release used:\n\n", name, HIP0015, n, plural(n))
			for _, u := range c.Undeclared {
				p("- `%s` · %s\n", u.Image, strings.Join(u.Workloads, ", "))
			}
			p("\n")
		}
		if n := len(c.NotUsed); n > 0 {
			p("No workload used %d image%s the annotation lists. Operations this drill didn't run may need them:\n\n", n, plural(n))
			for _, img := range c.NotUsed {
				p("- `%s`\n", img)
			}
			p("\n")
		}
		p("`chart-images.yaml` has the annotation for every image the release used.\n\n")
	}
	for _, problem := range c.Problems {
		p("- Warning: %s\n", problem)
	}
	if len(c.Problems) > 0 {
		p("\n")
	}
}

// File renders the images the release used as a helm.sh/images annotation,
// ready to paste into Chart.yaml.
func (c *ChartImages) File(drill, version string) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "# The images drill %q saw the release use (gapdrill %s), as a\n", drill, version)
	fmt.Fprintf(&b, "# helm.sh/images annotation (HIP-0015). Add it to Chart.yaml's annotations.\n")
	images := make([]string, len(c.Used))
	for i, u := range c.Used {
		images[i] = u.Image
	}
	b.WriteString(chartimages.AnnotationFor(images))
	return []byte(b.String())
}

// CheckDeclaredImages returns the ways the report's chart image check fails
// a release that must declare every image it uses.
func (r *Report) CheckDeclaredImages() []string {
	c := r.ChartImages
	if c == nil {
		return []string{"The report has no chart image check. gapdrill v0.3.0 and later record one."}
	}
	var failures []string
	if !c.Annotated {
		failures = append(failures, "The chart doesn't declare its images in a helm.sh/images (or artifacthub.io/images) annotation.")
	}
	name := strings.ReplaceAll(c.annotationName(), "`", "")
	for _, u := range c.Undeclared {
		failures = append(failures, fmt.Sprintf("%s doesn't list %s, used by %s.", name, u.Image, strings.Join(u.Workloads, ", ")))
	}
	for _, problem := range c.Problems {
		failures = append(failures, "The chart image check is incomplete: "+problem)
	}
	return failures
}

// annotationName names the annotations the images came from, for messages.
func (c *ChartImages) annotationName() string {
	if len(c.Annotations) == 0 {
		return "`helm.sh/images`"
	}
	return "`" + strings.Join(c.Annotations, "` and `") + "`"
}
