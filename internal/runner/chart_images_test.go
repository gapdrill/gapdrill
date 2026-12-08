// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package runner

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/gapdrill/gapdrill/internal/spec"
)

func TestChartRefsCoverEveryChartTheDrillInstalls(t *testing.T) {
	d := &spec.Drill{
		Release: spec.Release{Chart: "./v1"},
		Operations: []spec.Operation{
			{Name: "install", HelmInstall: &spec.HelmInstallOp{}},
			{Name: "upgrade", HelmUpgrade: &spec.HelmUpgradeOp{Chart: "./v2"}},
			{Name: "again", HelmUpgrade: &spec.HelmUpgradeOp{Chart: "./v2"}},
			{Name: "remote", HelmUpgrade: &spec.HelmUpgradeOp{Chart: "oci://registry.example/web", Version: "3.0.0"}},
		},
	}
	r := &run{drill: d}
	want := []chartRef{{chart: "./v1"}, {chart: "./v2"}, {chart: "oci://registry.example/web", version: "3.0.0"}}
	if got := r.chartRefs(); !reflect.DeepEqual(got, want) {
		t.Fatalf("chartRefs() = %+v, want %+v", got, want)
	}
}

func TestChartPathUsesTheChartOnDisk(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "charts", "web"), 0o700); err != nil {
		t.Fatal(err)
	}
	r := &run{drill: &spec.Drill{Dir: dir}}
	got, err := r.chartPath(t.Context(), chartRef{chart: "charts/web"}, 0)
	if err != nil || got != filepath.Join(dir, "charts", "web") {
		t.Fatalf("chartPath = %q, %v", got, err)
	}
	// A chart that isn't on disk needs Helm to pull it.
	if _, err := r.chartPath(t.Context(), chartRef{chart: "repo/web"}, 1); err == nil {
		t.Fatal("without helm, a remote chart can't be read")
	}
}
