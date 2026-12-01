# Optional Device resource metadata

This standalone Kustomization installs only Fleet's `ResourceMetricsPolicy` on
the resource-metrics management control plane. It is not included by Fleet's
default deployment. It neither installs nor upgrades resource-metrics.

Render and validate locally from the Fleet repository root:

```sh
kubectl kustomize config/components/resource-metrics
kubectl kustomize config/components/resource-metrics/project-reader
go test ./config/components/resource-metrics
```

The separately rendered `project-reader` role belongs on each authorized project
control plane, not automatically on the policy management cluster. It opts into
resource-metrics' reader aggregation, but creates no binding and is not evidence
of Milo authorization. It permits full Device reads (including private fields),
even though the policy exports only four allowlisted labels. Approve that reader
trust boundary explicitly. No Secret read, Fleet mutation, or sensor permission
is granted. Do not substitute the broad inventory viewer role or a privileged
control certificate to make a failed authorization check pass.

Deployment, exact principal/binding selection, project discovery, Fleet API
availability, ingestion, and tenant query isolation require separate
qualification. See [the metadata contract and rollout gates](../../../docs/enhancements/hardware-telemetry/resource-metadata.md).
