// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package check

import (
	"reflect"
	"testing"
)

const manifests = `---
# Source: web/templates/configmap.yaml
apiVersion: v1
kind: ConfigMap
metadata: {name: web-config}
data: {image: "not-an-image:1"}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: web}
spec:
  template:
    spec:
      initContainers:
        - {name: migrate, image: ghcr.io/acme/migrate:1}
      containers:
        - {name: web, image: ghcr.io/acme/web:1}
        - {name: sidecar, image: ghcr.io/acme/web:1}
---
---
apiVersion: batch/v1
kind: CronJob
metadata: {name: cleanup}
spec:
  schedule: "0 3 * * *"
  jobTemplate:
    spec:
      template:
        spec:
          containers:
            - {name: cleanup, image: busybox:1.37.0}
---
apiVersion: v1
kind: Pod
metadata:
  name: web-test
  annotations: {"helm.sh/hook": test}
spec:
  containers:
    - {name: test, image: "busybox:1.36.1"}
---
apiVersion: v1
kind: List
items:
  - apiVersion: apps/v1
    kind: StatefulSet
    metadata: {name: db}
    spec: {template: {spec: {containers: [{name: db, image: postgres:16}]}}}
  - apiVersion: v1
    kind: Service
    metadata: {name: db}
`

func TestRenderedWorkloads(t *testing.T) {
	got, err := RenderedWorkloads(manifests)
	want := []Workload{
		{Name: "Deployment web", Images: []string{"ghcr.io/acme/migrate:1", "ghcr.io/acme/web:1"}},
		{Name: "CronJob cleanup", Images: []string{"busybox:1.37.0"}},
		{Name: "Pod web-test", Images: []string{"busybox:1.36.1"}},
		{Name: "StatefulSet db", Images: []string{"postgres:16"}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v\nwant %+v", got, err, want)
	}
	if _, err := RenderedWorkloads("kind: [unclosed"); err == nil {
		t.Error("invalid YAML should be an error")
	}
}

// Istio's gateway charts name the proxy's image "auto" in pods Istio
// injects, and the injector replaces it; elsewhere "auto" is an image.
func TestIstioInjectedImage(t *testing.T) {
	got, err := RenderedWorkloads(`kind: Deployment
metadata: {name: gateway}
spec:
  template:
    metadata: {annotations: {inject.istio.io/templates: gateway}}
    spec: {containers: [{name: istio-proxy, image: auto}]}
---
kind: Pod
metadata: {name: labelled, labels: {sidecar.istio.io/inject: "true"}}
spec: {containers: [{name: istio-proxy, image: auto}, {name: app, image: "web:1"}]}
---
kind: CronJob
metadata: {name: annotated}
spec: {jobTemplate: {spec: {template: {metadata: {annotations: {sidecar.istio.io/inject: "true"}}, spec: {containers: [{name: p, image: auto}]}}}}}
---
kind: Deployment
metadata: {name: opted-out}
spec:
  template:
    metadata: {labels: {sidecar.istio.io/inject: "false"}}
    spec: {containers: [{name: c, image: auto}]}
---
kind: Deployment
metadata: {name: plain, annotations: {inject.istio.io/templates: gateway}}
spec: {template: {spec: {containers: [{name: c, image: auto}]}}}
`)
	want := []Workload{
		{Name: "Deployment gateway"},
		{Name: "Pod labelled", Images: []string{"web:1"}},
		{Name: "CronJob annotated"},
		{Name: "Deployment opted-out", Images: []string{"auto"}},
		{Name: "Deployment plain", Images: []string{"auto"}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v\nwant %+v", got, err, want)
	}
}

func TestImagesOf(t *testing.T) {
	got := ImagesOf([]Workload{
		{Name: "Job b", Images: []string{"busybox:1"}},
		{Name: "Deployment a", Images: []string{"busybox:1", "web:2"}},
	})
	want := map[string][]string{"busybox:1": {"Deployment a", "Job b"}, "web:2": {"Deployment a"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// Images a container passes to its program in a variable or a flag named for
// an image count; other values, partial references and settings don't.
func TestPassedImages(t *testing.T) {
	got, err := RenderedWorkloads(`kind: Deployment
metadata: {name: csi}
spec:
  template:
    spec:
      containers:
        - name: deployer
          image: docker.io/acme/manager:1
          command: [manager, --manager-image=docker.io/acme/manager:1]
          args:
            - --engine-image=docker.io/acme/engine:1
            - --helper-image
            - ghcr.io/acme/helper:2
            - --image-pull-policy=IfNotPresent
            - --webhook-url=https://example.com/a:1
            - --tag=docker.io/acme/not-an-image-flag:1
            - --share-image={{ .Values.x }}
          env:
            - {name: CSI_ATTACHER_IMAGE, value: "registry.k8s.io/sig-storage/csi-attacher:v4"}
            - {name: SNAPSHOT_IMAGE, value: "quay.io/acme/snap@sha256:0000000000000000000000000000000000000000000000000000000000000001"}
            - {name: IMAGE_PULL_POLICY, value: Always}
            - {name: IMAGE_REPOSITORY, value: docker.io/acme/partial}
            - {name: NOT_ONE, value: "docker.io/acme/other:1"}
            - {name: FROM_SECRET_IMAGE, valueFrom: {secretKeyRef: {name: s, key: k}}}
        - name: sidecar
          image: docker.io/acme/sidecar:1
          env: [{name: CSI_ATTACHER_IMAGE, value: "registry.k8s.io/sig-storage/csi-attacher:v4"}]
`)
	if err != nil {
		t.Fatal(err)
	}
	want := []PassedImage{
		{Image: "registry.k8s.io/sig-storage/csi-attacher:v4", Via: "env CSI_ATTACHER_IMAGE"},
		{Image: "quay.io/acme/snap@sha256:0000000000000000000000000000000000000000000000000000000000000001", Via: "env SNAPSHOT_IMAGE"},
		{Image: "docker.io/acme/manager:1", Via: "flag --manager-image"},
		{Image: "docker.io/acme/engine:1", Via: "flag --engine-image"},
		{Image: "ghcr.io/acme/helper:2", Via: "flag --helper-image"},
	}
	if len(got) != 1 || !reflect.DeepEqual(got[0].Passed, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	// The images containers run, and separately the ones they pass, except
	// one a workload passes and runs itself.
	if images, want := ImagesOf(got), map[string][]string{
		"docker.io/acme/manager:1": {"Deployment csi"},
		"docker.io/acme/sidecar:1": {"Deployment csi"},
	}; !reflect.DeepEqual(images, want) {
		t.Errorf("ImagesOf: got %v\nwant %v", images, want)
	}
	wantPassed := map[string][]string{
		"docker.io/acme/engine:1":                     {"Deployment csi (flag --engine-image)"},
		"ghcr.io/acme/helper:2":                       {"Deployment csi (flag --helper-image)"},
		"registry.k8s.io/sig-storage/csi-attacher:v4": {"Deployment csi (env CSI_ATTACHER_IMAGE)"},
		"quay.io/acme/snap@sha256:0000000000000000000000000000000000000000000000000000000000000001": {"Deployment csi (env SNAPSHOT_IMAGE)"},
	}
	if passed := PassedOf(got); !reflect.DeepEqual(passed, wantPassed) {
		t.Errorf("PassedOf: got %v\nwant %v", passed, wantPassed)
	}
}
