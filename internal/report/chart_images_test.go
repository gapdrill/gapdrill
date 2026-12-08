// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/gapdrill/gapdrill/internal/chartimages"
)

func TestChartImagesMarkdown(t *testing.T) {
	used := []UsedImage{
		{Image: "docker.io/library/busybox:1.36.1", Workloads: []string{"Deployment web"}},
		{Image: "docker.io/library/busybox:1.37.0", Workloads: []string{"CronJob cleanup", "Job migrate (Helm pre-upgrade hook)"}},
	}
	for _, tc := range []struct {
		name  string
		c     ChartImages
		want  []string
		avoid []string
	}{
		{"no annotation", ChartImages{Used: used}, []string{"doesn't list its images in a `helm.sh/images` annotation", "the 2 images the release used"}, []string{"Warning"}},
		{"complete", ChartImages{Annotated: true, Used: used}, []string{"Every image the release used is in the `helm.sh/images` annotation"}, []string{"doesn't list"}},
		{"gaps both ways", ChartImages{Annotated: true, Used: used, Undeclared: used[1:], NotUsed: []string{"ghcr.io/acme/migrate:2"}, Problems: []string{"chart web/charts/db: bad list"}},
			[]string{
				"doesn't list 1 image the release used:\n\n- `docker.io/library/busybox:1.37.0` · CronJob cleanup, Job migrate (Helm pre-upgrade hook)",
				"No workload used 1 image the annotation lists",
				"- `ghcr.io/acme/migrate:2`",
				"- Warning: chart web/charts/db: bad list",
			}, []string{"Every image"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &Report{Drill: "demo", Verdict: Passed, ChartImages: &tc.c}
			md := r.Markdown()
			for _, want := range append(tc.want, "## Images the chart declares", HIP0015) {
				if !strings.Contains(md, want) {
					t.Errorf("Markdown lacks %q:\n%s", want, md)
				}
			}
			for _, avoid := range tc.avoid {
				if strings.Contains(md, avoid) {
					t.Errorf("Markdown has %q:\n%s", avoid, md)
				}
			}
		})
	}
	ah := &Report{Drill: "demo", Verdict: Passed, ChartImages: &ChartImages{Annotated: true, Annotations: []string{"artifacthub.io/images"}, Used: used, Undeclared: used[1:]}}
	if md := ah.Markdown(); !strings.Contains(md, "The `artifacthub.io/images` annotation") {
		t.Errorf("the report should name the annotation the chart uses:\n%s", md)
	}
	if md := (&Report{Drill: "demo", Verdict: Passed}).Markdown(); strings.Contains(md, "Images the chart declares") {
		t.Errorf("a report without the check shows its section:\n%s", md)
	}
}

func TestChartImagesFileIsAnAnnotation(t *testing.T) {
	c := &ChartImages{Used: []UsedImage{
		{Image: "docker.io/library/busybox:1.37.0", Workloads: []string{"CronJob cleanup"}},
		{Image: "ghcr.io/acme/web:1", Workloads: []string{"Deployment web"}},
	}}
	var chart struct {
		Annotations map[string]string `json:"annotations"`
	}
	if err := yaml.Unmarshal(c.File("demo", "v0.3.0"), &chart); err != nil {
		t.Fatal(err)
	}
	images, err := chartimages.Parse(chart.Annotations[chartimages.Annotation])
	if err != nil || len(images) != 2 || images[0].Image != "docker.io/library/busybox:1.37.0" || images[1].Name != "web" {
		t.Fatalf("chart-images.yaml parses as %+v, %v:\n%s", images, err, c.File("demo", "v0.3.0"))
	}
}
