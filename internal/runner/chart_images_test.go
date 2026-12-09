// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"reflect"
	"testing"

	"github.com/gapdrill/gapdrill/internal/spec"
)

func TestUniqueChartsReadsEachChartOnce(t *testing.T) {
	refs := []spec.ChartRef{
		{Chart: "./v1"}, {Chart: "./v2"}, {Chart: "./v2", ValuesFiles: []string{"site.yaml"}},
		{Chart: "oci://registry.example/web", Version: "3.0.0"}, {Chart: "oci://registry.example/web", Version: "3.1.0"},
	}
	want := []spec.ChartRef{{Chart: "./v1"}, {Chart: "./v2"}, {Chart: "oci://registry.example/web", Version: "3.0.0"}, {Chart: "oci://registry.example/web", Version: "3.1.0"}}
	if got := uniqueCharts(refs); !reflect.DeepEqual(got, want) {
		t.Fatalf("uniqueCharts() = %+v, want %+v", got, want)
	}
}

func TestKubeVersionIsTheNodeImageTag(t *testing.T) {
	for _, tc := range []struct{ image, want string }{
		{"kindest/node:v1.35.2@sha256:abc", "v1.35.2"},
		{"registry.example:5000/kind/node:v1.36.0", "v1.36.0"},
		{"registry.example:5000/kind/node", ""},
	} {
		if got := KubeVersion(&spec.Drill{Cluster: spec.Cluster{NodeImage: tc.image}}); got != tc.want {
			t.Errorf("KubeVersion(%q) = %q, want %q", tc.image, got, tc.want)
		}
	}
	if got := KubeVersion(&spec.Drill{}); got == "" || got[0] != 'v' {
		t.Errorf("the default node image's version is %q", got)
	}
}
