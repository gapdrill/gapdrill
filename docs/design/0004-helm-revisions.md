# 0004. Helm upgrade and rollback operations

## Problem

A disconnected site can install a chart successfully and still hit a
missing migration image on its next upgrade. After the failure the operator
needs to know whether the previous configuration works. The existing
`exec` operation can invoke Helm, but each drill must construct the upgrade,
rollback, namespace, working directory and timeouts itself.

## Drill format

Two optional operation types extend `gapdrill/v1alpha1`. The original
chart and release settings describe the install. Each upgrade supplies the
candidate chart and any values to pass to Helm. A rollback names a revision
from this release's Helm history. Both require an earlier `helmInstall`.

```yaml
operations:
  - name: install
    helmInstall: {}
  - name: migrate
    helmUpgrade:
      chart: ./charts/candidate
      valuesFiles: [site.yaml]
      timeout: 3m
  - name: restore
    helmRollback: {revision: 1}
  - name: test-restored-service
    helmTest: {}
```

`helmUpgrade` also accepts `version` for a repository or OCI chart and
`set` for individual values. Helm resolves chart and values paths from
the drill directory. It receives values files in order, followed by
`--set` overrides in sorted key order. Helm applies its usual upgrade
value rules, including its handling of previous values when no overrides
are supplied. The drill's install arguments belong to the install step.

## Execution and evidence

Both commands use the drill's kubeconfig, release name and namespace.
Helm's five-minute default applies to each hook or resource wait. The
overall drill deadline still bounds the command. Helm gets time to
record a failed upgrade before a later operation tries to roll it back.
Its exit status determines the operation result. The runner continues
after an operation failure so it can test recovery, and the final verdict
still includes the failed operation.

An explicit positive revision makes the rollback target unambiguous after
failed or repeated upgrades. Helm determines whether that revision exists.
Restoring chart-managed resources does not undo application data migrations.
A following application test can exercise data compatibility.

Each operation gets its own report window and type. Install, upgrades and
rollbacks use the same site image inventory and node cache for the entire
run. Strict runs keep upstream image pulls disabled. The host running Helm
can fetch a remote chart, so use local chart packages to test a staged
delivery. The existing `--chart` quick start continues to generate its
install, CronJob and chart-test operations.
