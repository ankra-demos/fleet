# Fleet-owned resource metadata

## Implemented packaging, not a deployed service

The optional [policy bundle](../../../config/components/resource-metrics/README.md)
adds a control-plane metadata feed alongside, not inside, the
[Device sensor publisher](device-owner-publisher.md). Fleet owns policy content;
resource-metrics owns object observation, CEL evaluation, and OTLP emission.
The sensor publisher remains an independent direct inventory reader. Neither
feed synchronously depends on the other, and no metrics join supplies authority.
No sensor samples enter Device status, and no external Prometheus query extension
is added to resource-metrics. Shared telemetry still owns ingestion and access.

Compatibility was inspected against the local `milo-os/resource-metrics` source
at `79dfc204b62f924d96760105af391895af937ebe`, specifically
`api/v1alpha1/custom_resource_metrics_types.go`, `internal/policy/cel.go`,
`internal/metrics/naming.go`, `internal/otel/runtime.go`, and the sample policy.
This is a source compatibility observation, not a dependency upgrade or proof of
the deployed version. Fleet's actual [Device API](../../../internal/api/inventory/v1alpha1/types.go)
and [CRD](../../../config/components/inventory/crds/fleet.datumapis.com.yaml)
are authoritative over illustrative proposal fields.

## Narrow metric contract

`fleet_device_info` is a gauge of `1.0` for each observed namespaced Device.
The explicit `fleet` policy prefix avoids dependence on the controller default.
Its only policy labels are:

| Label | Source | Meaning |
| --- | --- | --- |
| `device` | `metadata.name` | API record name, not a physical serial |
| `namespace` | `metadata.namespace` | Namespace inside the observed control plane |
| `device_uid` | `metadata.uid` | Device record incarnation, not Project identity |
| `lifecycle` | `spec.lifecycle` | Declared asset service state |

Lifecycle is `Active`, `Decommissioning`, or `Retired`. Missing or empty lifecycle
means `Active`, matching the CRD default and `LifecycleOf`; an unexpected string
maps to `Unknown`, never readiness. Device status is empty. There is no status
phase, condition, sensor measurement, capacity availability, allocation, custody,
installation, managed node, or health inference in this policy. An Active record
is not proof of verification, spare capacity, ownership transfer, or permission
to operate hardware. Retired records remain observable until deleted.

No serial, asset tag, BMC address/reference, MAC, provider identifier, placement,
display name, arbitrary annotation, or arbitrary label is exported. API record
names must themselves follow the operator's safe naming policy. Reader access
still exposes the full object; label filtering is not an API access boundary.
UID changes distinguish Device recreation. A lifecycle change changes the series
labels; deletion stops new observations rather than emitting a zero/tombstone.
Stored historical series and backend staleness remain telemetry concerns.

## Actual Project attributes and transforms

At the inspected revision, `attrsFor` adds **`milo.project.name`** using
`strings.TrimPrefix(clusterName, "/")` and **`milo.control_plane.type`** using
`root` only for cluster name `root`, otherwise `project`. It does **not** attach
Project UID. The upstream architecture prose claiming automatic Project UID
attachment does not match this runtime. Policies evaluate the Device object,
not a Project object; no fabricated UID or annotation lookup fills the gap.

The upstream `test/e2e/metrics-emission/chainsaw-test.yaml` and
`test/e2e/root-metrics-emission/chainsaw-test.yaml` assert the remote-write path's
dot-to-underscore label normalization: `milo_project_name` and
`milo_control_plane_type`. These fixtures were inspected, not run here. The
runtime emits dotted OTLP keys; the deployment's downstream collector/exporter
determines final stored label spelling. Do not assume that every OTLP backend
uses the fixture transform, or confuse the sensor publisher's explicit
`project_uid` with an attribute available on this metadata feed.

Before using a query, capture a real OTLP data point and its stored series and
verify both identity and label transformation in that environment. Name-based
Project query grants remain the initial boundary; this work does not implement
UID-pinned grants or Project-recreation isolation. A label is never a grant.

## Authorization and rollout gates

1. Confirm the installed ResourceMetricsPolicy CRD/runtime supports the inspected
   contract and the Fleet Device API exists in the intended project control planes.
   Policies are cluster-scoped on the management plane and apply to all discovered
   project control planes; this API has no per-project policy selector.
2. Approve and identify the exact resource-metrics principal independently of the
   sensor publisher. Upstream `config/rbac/README.md` describes a per-project
   aggregated reader role and a bootstrap binding; the optional Fleet
   `project-reader` supplies only a narrow Devices reader role. Determine whether
   the actual Milo authorization path honors that RBAC, requires IAM grants, or
   requires another qualified binding. Existing Fleet IAM Role definitions are
   not proof of effective access. The upstream Milo example's `system:masters`
   client certificate is not least-privilege qualification.
3. Verify discovery and get/list/watch as that principal in each intended project,
   and denial for unapproved projects/resources and all mutations. Verify missing
   permissions are reported and informer/cache failures cannot masquerade as
   healthy zero inventory. No binding, credential, or live authorization test is
   supplied here. Root collection requires separate explicit RBAC and review;
   this project reader package does not enable or authorize it.
4. Validate OTLP delivery, exact labels, deletion/staleness, Device recreation,
   Project-name routing, and cross-Project query/export denial. Existing shared
   ingestion credentials and name-based grants must be qualified independently.
5. Opt in to the policy only after those gates. Do not enable a Fleet or sensor
   deployment merely to install metadata. Roll back by removing this optional
   policy and its separately installed reader role, preserving unrelated readers
   and publisher operation. Historical data retention is unchanged.

## Local evidence and limits

The bundle's Go tests use Fleet's existing CEL and YAML dependencies and real
Device structs serialized to JSON. They compile/evaluate the shipped expressions
for default and explicit lifecycle states, unexpected lifecycle, missing identity,
Device recreation, and private-field exclusion. Local Kustomize rendering checks
the independent policy/reader packages. These tests do not execute upstream
controller informers, upstream sanitization, CRD admission, transport, aggregation,
IAM, or customer query enforcement. Those remain rollout prerequisites, not
implemented or verified deployment behavior.
