// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package ops

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/gapdrill/gapdrill/internal/spec"
)

func TestRunHelmRevisionOperations(t *testing.T) {
	// The fake helm prints its working directory. On macOS the temporary
	// directory is under /var, a symlink to /private/var, and the shell can
	// report either form, so compare the resolved path.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	helm := filepath.Join(dir, "helm")
	if err := os.WriteFile(helm, []byte("#!/bin/sh\npwd\nprintf '%s\\n' \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := Env{
		HelmBin: helm, Dir: dir, Release: "ledger", Namespace: "offline", Kubeconfig: "/tmp/drill config",
		ChartRef: "installed", ValuesFiles: []string{"old.yaml"}, Set: map[string]string{"old": "value"},
	}
	timeout := spec.Duration(90 * time.Second)
	for _, tc := range []struct {
		name   string
		op     spec.Operation
		want   []string
		target string
	}{
		{"candidate values", spec.Operation{HelmUpgrade: &spec.HelmUpgradeOp{
			Chart: "./candidate chart", Version: "2.0.1", ValuesFiles: []string{"one.yaml", "two files.yaml"},
			Set: map[string]string{"z": "3", "a": "2"}, Timeout: &timeout,
		}}, []string{"upgrade", "--version", "2.0.1", "--values", "one.yaml", "--values", "two files.yaml", "--set", "a=2", "--set", "z=3"}, "./candidate chart"},
		{"remote chart", spec.Operation{HelmUpgrade: &spec.HelmUpgradeOp{Chart: "oci://registry.example/chart"}}, []string{"upgrade"}, "oci://registry.example/chart"},
		{"chart resembling a flag", spec.Operation{HelmUpgrade: &spec.HelmUpgradeOp{Chart: "--help"}}, []string{"upgrade"}, "--help"},
		{"explicit revision", spec.Operation{HelmRollback: &spec.HelmRollbackOp{Revision: 3}}, []string{"rollback"}, "3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Run(t.Context(), env, tc.op)
			if r.Err != nil {
				t.Fatal(r.Err)
			}
			want := append([]string{dir}, tc.want...)
			want = append(want, "--namespace", "offline", "--kubeconfig", env.Kubeconfig, "--wait", "--timeout", tc.op.Timeout().String())
			want = append(want, "--", "ledger", tc.target)
			if got := strings.Split(strings.TrimSpace(r.Output), "\n"); !slices.Equal(got, want) {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}

	// A registry override drill's values come after an upgrade's own, so
	// they win; a rollback takes no values.
	env.Override = map[string]string{"global.imageRegistry": "registry.gapdrill.invalid", "a": "site"}
	for _, tc := range []struct {
		name   string
		op     spec.Operation
		want   []string
		target string
	}{
		{"upgrade with the override", spec.Operation{HelmUpgrade: &spec.HelmUpgradeOp{Chart: "./candidate", Set: map[string]string{"a": "2"}}},
			[]string{"upgrade", "--set", "a=2", "--set", "a=site", "--set", "global.imageRegistry=registry.gapdrill.invalid"}, "./candidate"},
		{"rollback with the override", spec.Operation{HelmRollback: &spec.HelmRollbackOp{Revision: 1}}, []string{"rollback"}, "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Run(t.Context(), env, tc.op)
			if r.Err != nil {
				t.Fatal(r.Err)
			}
			want := append([]string{dir}, tc.want...)
			want = append(want, "--namespace", "offline", "--kubeconfig", env.Kubeconfig, "--wait", "--timeout", tc.op.Timeout().String())
			want = append(want, "--", "ledger", tc.target)
			if got := strings.Split(strings.TrimSpace(r.Output), "\n"); !slices.Equal(got, want) {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

func TestHelmInstallArgsAreDeterministic(t *testing.T) {
	env := Env{
		Kubeconfig: "/tmp/kc", ChartRef: "/drill/chart", Release: "demo", Namespace: "demo",
		ValuesFiles: []string{"/drill/a.yaml", "/drill/b.yaml"},
		Set:         map[string]string{"z": "1", "a": "2"},
	}
	got := strings.Join(HelmInstallArgs(env, 3*time.Minute), " ")
	want := "upgrade --install demo /drill/chart --namespace demo --create-namespace --wait --timeout 3m0s --kubeconfig /tmp/kc --values /drill/a.yaml --values /drill/b.yaml --set a=2 --set z=1"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	env.Override = map[string]string{"z": "site", "image.registry": "registry.gapdrill.invalid"}
	if got := strings.Join(HelmInstallArgs(env, 3*time.Minute), " "); got != want+" --set image.registry=registry.gapdrill.invalid --set z=site" {
		t.Errorf("with the override: %s", got)
	}
}

func TestJobFromCronJob(t *testing.T) {
	cj := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: strings.Repeat("a", 60), Namespace: "demo", UID: "cj-uid"},
		Spec: batchv1.CronJobSpec{JobTemplate: batchv1.JobTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "demo"}, Annotations: map[string]string{"team": "x"}},
		}},
	}
	j := JobFromCronJob(cj, time.Unix(1764000000, 0))
	if len(j.Name) > 63 || !strings.Contains(j.Name, "-gapdrill-") {
		t.Errorf("name %q must fit 63 characters and keep the gapdrill suffix", j.Name)
	}
	if j.Annotations["cronjob.kubernetes.io/instantiate"] != "manual" || j.Annotations["team"] != "x" {
		t.Errorf("annotations = %v", j.Annotations)
	}
	if ref := metav1.GetControllerOf(j); ref == nil || ref.Kind != "CronJob" || ref.UID != "cj-uid" {
		t.Errorf("the CronJob must own the Job, got %+v", ref)
	}
}

func TestErrorLinePrefersHelmErrors(t *testing.T) {
	out := "Release \"demo\" does not exist. Installing it now.\nError: INSTALLATION FAILED: failed post-install: 1 error occurred:\n\t* job demo-post-install failed: BackoffLimitExceeded\n"
	if got := errorLine(out, nil); got != "INSTALLATION FAILED: failed post-install: 1 error occurred: * job demo-post-install failed: BackoffLimitExceeded" {
		t.Errorf("got %q", got)
	}
}

func TestTail(t *testing.T) {
	if got := Tail("1\n2\n3\n4\n", 2); got != "3\n4" {
		t.Errorf("got %q", got)
	}
}
