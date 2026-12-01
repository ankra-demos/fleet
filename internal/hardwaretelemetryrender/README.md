# Shared hardware telemetry configuration composition

This package implements the pure configuration-composition portion of the
[revised architecture](../../docs/enhancements/hardware-telemetry/architecture.md).
It emits protected files for an **existing shared exporter and stock Collector**.
It emits no Kubernetes objects, workloads, Services, federation resources, or
ownership leases. Successful rendering is not deployment, delivery, or readiness.

## Contract

```go
type Config struct {
    Namespace, ControllerID, GenerationName string
    SourceURL string
    ServerTLSSecret, ClientTLSSecret string
    ServerName, ClientURISAN string
    RemoteWriteURL, RemoteWriteExporter string
    MaxSampleAgeSeconds int
}
type Credential struct { Username, Password, SPKISHA256 string }
type Target struct {
    Assignment hardwarequalification.Assignment
    Credential Credential
}
type Inputs struct {
    SourceConfig, CollectorConfig []byte
    Files map[string][]byte
}
type Resources struct {
    Name, Revision string
    Files map[string][]byte
}
func Render(Config, Inputs, []Target) (Resources, error)
```

`Name` is the supplied stable `GenerationName`. `Revision` is the complete
64-character SHA-256 digest of the versioned configuration and all output file
names/bytes. TLS Secret names participate in the digest; their live contents are
not read. The delivery owner must use immutable/versioned Secret references or
independently reconcile TLS content rotation. Targets are sorted before
composition, so enumeration order does not affect the digest. Input objects and
file bytes are not mutated or aliased. All failures return empty resources and a
single generic error that does not expose protected baseline inputs.

`Inputs` must come from the immutable, protected **operator baseline**, never the
last rendered generation. Source and Collector documents accept single-document
JSON or YAML mappings; output is normalized JSON. Duplicate mapping keys are
rejected. Source configuration must include at least one existing raw target in
its `targets` mapping, even when desired qualified targets are present. Sites
containing only dynamically generated qualified targets are unsupported by this
scoped integration. Existing raw credentials, targets, qualified entries, and arbitrary
unrelated Collector settings are preserved semantically. Opaque `Files` bytes
are preserved exactly. Comments and original document formatting are not kept.
The caller is responsible for providing a valid, trusted baseline; composition
is not a full source or Collector schema validator.

Every desired assignment passes `CompileAssignmentMTLS`. Each contributes one
uniquely named scrape job in `prometheus/fleet_hardware`; compiler-provided
revision binding, source timestamps, mTLS, metric allowlisting, and exact
Project/Device/component attribution remain unchanged. The source does not
perform attribution. The dedicated `metrics/fleet_hardware` pipeline uses
`filter/fleet_hardware` and `transform/fleet_hardware` before remote write.
Unrelated receivers, processors, exporters, pipelines, extensions and service
telemetry are not replaced.

## Delivery and mount contract

| Output or dependency | Required location |
| --- | --- |
| Exporter configuration `config.json` | `/run/telemetry/config.json` |
| Collector configuration `collector.json` | `/run/telemetry/collector.json` |
| Generated assignment files | `/run/telemetry/assignment-<full target SHA-256>.json` |
| Baseline `Files` | `/run/telemetry/<original safe filename>` |
| `ServerTLSSecret` certificate, key, client CA | `/run/telemetry-server/{tls.crt,tls.key,ca.crt}` |
| `ClientTLSSecret` certificate, key, server CA | `/run/telemetry-client/{tls.crt,tls.key,ca.crt}` |

Mount these as protected read-only files (for example mode `0440` with the proper
reader group), not public ConfigMaps. The exporter requires restricted regular
files. The delivery owner may project only the files required by each process;
the Collector does not need BMC credentials or assignment files. Baseline file
references outside these mounts remain the operator's responsibility.

`SourceURL` must be an explicit HTTPS origin with a port and no path. New
qualified listeners bind `0.0.0.0:<that port>` and require the configured client
URI SAN and mTLS files above. Provision routing, a matching server certificate,
and network restrictions separately. Existing qualified listeners are retained
only when their security references and port match; conflicting listener
configuration fails rather than overwriting an operator-owned surface. The
existing raw listener and raw targets are not reconfigured.

`RemoteWriteURL` is an explicit operator-supplied Platform Telemetry **Prometheus
remote-write metrics ingress**, never an inferred URL or a logs OTLP gateway.
Known OTLP `/v1/logs` and `/v1/metrics` paths are rejected, but string validation
cannot prove that a destination implements remote write or reaches Project
queries. With empty `RemoteWriteExporter`, a dedicated
`prometheusremotewrite/fleet_hardware` exporter is created without invented
authentication. If the ingress needs authentication or custom TLS, specify an
existing baseline PRW exporter in `RemoteWriteExporter`; its endpoint must exactly
match `RemoteWriteURL`. All its auth, TLS, headers, queue and extension references
are retained. To prevent shared exporter options from changing metric identity,
reuse requires explicit `UnderscoreEscapingWithoutSuffixes` translation,
`target_info.enabled: false`, `disable_scope_info: true`, and
`resource_to_telemetry_conversion.enabled: false`; nonempty `external_labels` or
`namespace` are rejected, not overwritten. Extensions and file dependencies must
already be configured in the baseline and deployment.

## Ownership, removal and limits

Generated names are reserved. A baseline collision on a generated target,
qualified target, receiver, processor, pipeline, exporter or filename fails
closed. Explicit existing-exporter reuse is the only exporter exception.
Prior generated receivers/processors/pipelines and reserved assignment references
are rejected as baseline inputs, including when the desired set is empty.
No prefix-based deletion is performed against operator configuration.

Removal means recomposing from the same immutable baseline with a smaller desired
set, then replacing the previous **whole generation** through its single delivery
owner. Removed assignment files, qualified targets and jobs are absent from the
new output; the caller must not merge them back from the old generation. With no
desired targets, only the baseline source, Collector configuration and files
remain. A valid baseline raw collection path therefore survives withdrawal.
An empty source baseline is rejected before any generation is returned: the
exporter requires at least one target, so withdrawal must never knowingly produce
an unusable zero-target source configuration. No stop/start or workload policy is
implemented here.

Duplicate targets, Project/Device identities, physical IDs, System UUIDs and BMC
endpoints within the desired set fail closed. Generated filenames use hashes,
not user-selected paths. Input files must be safe single-component keys.
The combined source target count is bounded at the exporter's current 256-target
limit. Aggregate input bytes and aggregate output file bytes are each bounded at
1 MiB, including opaque baseline files and JSON escaping expansion. Oversize
results fail as a whole; no partial generation or automatic sharding is emitted.

The renderer does not persist assignments, perform discovery, read credentials,
apply revisions, restart processes, retry partial applies, or validate BMCs.
The caller must retain exact inputs and operation authority before effects and
verify coordinated adoption of a generation. Updating shared processes can
interrupt other targets. Removal does not purge queued or historical samples.
Platform Telemetry owns any linkage from ingress storage to the Project query
and export store. Removing an old fixed-device federation bridge before that
linkage is verified can lose visibility even when remote write succeeds; this
package intentionally emits no replacement bridge or federation rule.

## Validation

```sh
go test -race ./internal/hardwaretelemetryrender ./internal/hardwareotelconfig ./internal/hardwarequalification
FLEET_TEST_OTELCOL_BINARY=/private/tmp/fleet-otel-pipeline-lab/otelcol-contrib go test -count=1 -run TestStockCollectorConfigurationValidation -v ./internal/hardwaretelemetryrender
git diff --check
```

Unit tests cover multi-target composition, unchanged assignment compiler output,
raw baseline preservation, unrelated metrics/logs pipelines and extensions,
protected exporter options, concurrent determinism, immutable input/output
isolation, generation rotation, withdrawal, namespace collisions, malformed
inputs and exact aggregate size bounds. All credentials and endpoints are
synthetic. The opt-in integration test validates a composed two-target pipeline
using a locally reviewed **stock contrib 0.164.0** binary. It changes only scrape
TLS file paths to temporary synthetic fixtures before `validate`; it does not
start collection or contact any service. This passed locally, but does not
establish live source scraping, remote-write delivery, or Project visibility.
