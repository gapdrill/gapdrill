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
