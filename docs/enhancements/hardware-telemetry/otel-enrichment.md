# Collector-based Device hardware enrichment

> **Superseded qualified-path design:** The current exporter uses
> [trusted static assignments](trusted-assignment.md). It has no inventory reads,
> bundle expiry, or active-generation marker. The authority/lease requirements
> and old qualified compiler APIs below are historical, not current rollout
> requirements. Standalone publisher contracts remain separate.


Status: **receiver configuration and opt-in source qualification with synthetic
tests; not an enabled customer pipeline**. The
[source contract](../../../third_party/idrac_exporter/README.md#opt-in-inventory-owner-source-boundary)
implements authority checks inside the existing exporter; compilation alone
does not replace them.
The direction is Fleet-owned authenticated target configuration, followed by a
stock OpenTelemetry Collector scrape/enrichment/export pipeline. There is no new
sensor publisher, Prometheus query loop, re-exposition endpoint, custom OTel
processor, controller, or deployment in this change.

## Ownership and unchanged product contract

Fleet remains the authority for authenticated physical asset-to-Device binding,
qualified source sensor identities, and the inventory-owning Project. Allocation,
custody, installation, managed Node identity, and readiness do not select that
owner. Collector configuration labels are the *result* of those decisions, never
proof that the decisions were authorized. Source-supplied Project, Device,
component, or visibility labels are untrusted.

The [inventory-owner contract](device-owner-integration.md) remains exactly two
families and seven labels:

| Source family | Output family |
| --- | --- |
| `idrac_sensors_fan_speed` | `datum_fleet_device_hardware_fan_speed_rpm` |
| `idrac_sensors_temperature` | `datum_fleet_device_hardware_temperature_celsius` |

Labels: `resourcemanager_datumapis_com_project_name`, `project_uid`,
`project_authority`, `device`, `device_uid`, `component`, and
`visibility="inventory_owner"`. No BMC name, raw sensor name, serial, address,
provider identity, allocation, or transport label belongs in customer output.
Component assignments remain stable within a Device/family lifetime and must not
be recycled for replacement sensors. This compiler cannot prove historical
non-reuse from a single snapshot; the qualification owner must retain that history.

[Resource metadata policies](resource-metadata.md) remain an independent feed,
not a sensor ownership join or enrichment dependency. Sensor samples are never
written to Kubernetes status. The existing Project-name query/export authorization
continues unchanged; retaining UID/authority labels does not add a UID-based query
grant or solve historical access after Project-name reuse.

## Implemented compiler

[`internal/hardwareotelconfig`](../../../internal/hardwareotelconfig/config.go)
exports `Compile(now, policy, snapshot, target)`. Inputs are immutable:

- `devicehardwaremetrics.Snapshot` and `Policy` represent freshly authenticated
  inventory observations with ownership period, Project/Device incarnations,
  revisions, mapping validity, and complete coverage. The existing
  `ProjectReadings` validator validates these inputs without manufacturing sensor
  readings. This is structural/freshness validation, **not authentication**.
- `Target` carries the independently qualified physical/target/mapping tuple,
  qualification time and evidence reference, raw sensor tuples, and protected
  exporter service origin. Every mapped family/component must match the snapshot
  exactly. The evidence reference is an audit reference, not a signature.
- The current prototype accepts exactly one binding/target. This fits the initial
  srv3-only rollout scope, without contacting or qualifying that Device. The
  caller must explicitly restrict actual input to the approved Device; the
  compiler is not a rollout authorization mechanism.

The result is deterministic JSON, also valid YAML, containing only a
`receivers.prometheus/fleet_hardware_candidate` section. There is no `service`
pipeline or exporter; this fragment cannot publish by itself. A
[synthetic generated fixture](../../../internal/hardwareotelconfig/testdata/receiver.json)
is checked against the compiler in tests.

Exactly one job scrapes one target per interval, irrespective of sensor count:
`GET /scrape?target=<qualified-target>`, interval 60 seconds, timeout 55 seconds.
This is direct scraping of the [qualified raw collector](../../../third_party/idrac_exporter/README.md),
not querying stored Prometheus samples. Redirects are disabled; HTTPS uses normal
certificate verification. HTTP requires a protected cluster path. The compiler
does not establish source authentication, network placement, or endpoint-to-asset
trust. Those remain Fleet qualification and infrastructure deployment obligations.

### Authenticated qualified transport

`CompileQualifiedMTLS(now, policy, snapshot, target, bundle, transport)` wraps
the revision-bound `CompileQualified` compiler for the separate qualified HTTPS
listener. It requires an HTTPS exporter origin and explicit `MTLS` values:
`CAFile`, `CertFile`, `KeyFile`, and `ServerName`. The resulting Prometheus
`tls_config` verifies the server, requires TLS 1.2 or newer, and supplies the
dedicated scraper client certificate. Redirects remain disabled. File paths must
be distinct, absolute, canonical literals; environment/capture interpolation is
not accepted. ServerName must be a literal DNS name or IP address.

The compiler neither reads those files nor issues certificates. Deployment must
deliver the reviewed CA and scraper credentials with restricted permissions,
match the source's exact allowed client URI SAN, and qualify rotation/replacement.
These are scraper credentials, not inventory API or BMC credentials. No secret
bytes enter the compiled receiver. The earlier `Compile` and `CompileQualified`
functions remain unauthenticated receiver prototypes and are not deployment
alternatives to the authenticated qualified listener.

`TestCompileQualifiedMTLS` verifies explicit transport settings and rejects
plaintext, missing/relative/ambiguous file paths, interpolation, wildcard server
names and empty verification names. These synthetic checks are not evidence of
live certificate issuance, Collector file access, or customer delivery.

The generated metric relabel sequence:

1. Removes any incoming `component` before qualification.
2. Matches the exact family, MemberId, raw name, units, and context to a constant
   qualified component. Regex metacharacters are escaped; sensor order is not an
   identity. Fan context is empty and units are `rpm`; temperature units are
   `celsius`.
3. Keeps only matched sensors, renames the two families, and overwrites all six
   trusted identity labels from the validated snapshot.
4. Retains only the metric name and seven approved labels.

Raw source strings are limited to printable ASCII, 256 bytes, without semicolons
or dollar signs. This is a deliberately narrower supported mapping grammar than
the publisher configuration: separators cannot create ambiguous tuple matching,
and Collector environment expansion cannot interpret qualified sensor text.
Unsupported mappings fail compilation rather than being sanitized or silently
aliased. Family/component uniqueness and complete mapping validation reuse the
projection contract; small raw-tuple/endpoint checks do not import the publisher
server or couple the compiler to its Prometheus-query configuration.

The Go tests interpret only the emitted subset of relabel operations to check
the generator's intent. They are not execution of Prometheus relabel code or the
Collector binary, and do not validate OTTL, receiver-generated metrics, resource
translation, remote write, or downstream federation.

## Revision-bound source configuration

`CompileQualified` is the candidate integration with the
[source-bound qualification design](otel-source-boundary.md). It consumes the
shared `hardwarequalification.Bundle`, validates it at compilation, and uses
its canonical `Revision()` digest rather than independently hashing another
representation. Both the target mapping revision and snapshot mapping revision
must match that digest. Project and Device names, UIDs, resource versions,
authority, namespace, qualification time, evidence reference, physical target,
and the complete sensor mapping must agree with the bundle.

The resulting job selects `/scrape/qualified` with exactly the configured target
and revision. Only the digest is exposed: BMC endpoint, System UUID, physical ID,
and evidence reference are not rendered into Collector configuration. Synthetic
tests cover matching inputs, stale/mismatched bundles, exact route parameters,
deterministic sensor ordering, and private-source-field exclusion.

This compiler extension does not itself implement or qualify the source endpoint.
Its source implementation, authenticated reader, expiry and invalidation behavior,
and actual Collector integration require separate validation. The original
`Compile` raw-source fixture remains an explicitly non-activatable experiment;
neither function creates a running customer pipeline.

A subsequent isolated experiment ran actual `CompileQualified` output through
the pinned contrib `0.164.0` Prometheus remote-write exporter into a local
Snappy/protobuf-decoding sink. It decoded 15 requests containing 24 samples and
verified the two exact names, seven labels, original explicit timestamps and
values, missingness, valid zero/negative Celsius, negative-fan rejection,
NaN/+Inf/-Inf filtering, spoof removal, and unqualified-sensor exclusion.
The source remained synthetic; no live inventory or BMC was exercised.

That exporter configuration used `UnderscoreEscapingWithoutSuffixes`, disabled
`target_info` and scope metadata, and explicitly disabled its queue and retries.
Evidence and rerun scripts remain outside Git at
`/private/tmp/fleet-otel-remotewrite-lab/RESULTS.txt`. This proves local remote-write
encoding, not vmagent buffering behavior, federation, deployed source
qualification, or customer query isolation. Disabling this exporter queue does
not disable downstream queues.

## Required stock pipeline work

The integration target reported by infrastructure assessment is contrib image
`0.164.0`, whose distribution manifest pins the relevant contrib modules at
`0.164.1`. Runtime qualification must use that exact image, not a newer local
binary. This compiler does not embed distribution-dependent processors.

The separate 2026-11-30 synthetic stock-Collector experiment executed the generated
receiver fixture with unchanged relabel rules, shortening only the interval and
timeout to 1 second and 800 milliseconds. With a downstream filtering and
resource/scope-cleanup wrapper, all twelve scenarios matched expectations:
exact seven labels, components 0/7, escaped sensor names, spoofed-label removal,
failed HTTP and missing sensor suppression, numeric-zero/negative-Celsius
retention, and negative-RPM, NaN, and +Inf filtering. The wrapper configures
-Inf filtering, but no distinct runtime fixture exercises it. No real Device
was contacted.
The wrapper is not generated by this package. The local experiment retained its
collector configuration, captured samples, and results outside Git under
`/private/tmp/fleet-otel-pipeline-lab/generated-*`; the checked-in golden fixture
and Go tests are not a replacement for that runtime test.

The same experiment accepted a ten-minute-old explicit source timestamp and
contradictory success=0 plus sensor samples with a stale collection-start marker.
Those results demonstrate why relabel correctness is not freshness or collection
authority. In that pinned binary, `IsNaN` is unavailable
and converting nonfinite values through `String` raises a runtime error; the lab
uses numeric self-inequality for NaN and comparisons with `Double("+Inf")` and
`Double("-Inf")` instead. These are reported lab observations, not processor
configuration generated or executed by the Go tests in this package.

The receiver fragment is insufficient for customer output:

- Prometheus receivers can generate `up` and scrape diagnostics independently of
  scraped metric relabel rules. Downstream filtering must allow only the two
  exact product families and require all seven expected labels.
- Relabeling cannot inspect numeric values. The pipeline must drop nonfinite
  readings and negative RPM, while retaining zero RPM, zero Celsius, and negative
  Celsius. Exact pinned-version behavior requires executable tests.
- Receiver-added resource/scope metadata and exporter-generated `target_info`,
  scope metadata, suffix translation, and resource conversion can add families
  or labels. They must be explicitly controlled and verified at the remote-write
  sink, not inferred from this receiver fragment.
- Downstream transport can add cluster/environment labels. Narrow federation
  must remove those before customer publication and preserve the two families,
  seven labels, and original sample timestamps. Existing customer authorization
  and cross-Project isolation need end-to-end acceptance.

A dedicated singleton is the candidate placement; adding the same scrape to an
existing per-node daemonset would duplicate every collection. Source network
policy, source credentials, an authenticated export path, and a narrow federation
rule are infrastructure responsibilities, not implemented here.

## Lifecycle and semantic gaps: activation remains blocked

The [previous publisher](device-owner-publisher.md) rereads authority and its
configuration around collection, resets its no-backfill session on uncertainty,
and retains no local sample queue. A static Collector fragment has none of those
properties. Compilation at time T does not authorize collection at time T+1.

| Boundary | What this prototype does | Missing guarantee |
| --- | --- | --- |
| Authenticated inventory | Validates supplied snapshot at compilation | No authenticated API reader or coherent snapshot assembly in this package |
| Configuration writer | Produces a candidate fragment in memory | One protected Fleet writer, atomic publication, provenance, and applied-generation acknowledgement |
| Refresh and expiry | Rejects already stale observations | No runtime expiry, clock guard, watchdog, or automatic removal when refresh fails |
| Ownership or Device replacement | Rejects mismatched input incarnations | No pre/post-scrape authority check or fencing of in-flight old-generation collection |
| Mapping change/removal | Rejects mismatched revision/time at compilation | Existing Collector can continue scraping its old loaded config indefinitely |
| Failed collection | Drops diagnostic families from customer candidate data | Cannot cross-check another series' success/coverage/start timestamp |
| Unexpected sensor | Drops unmatched series | Unlike the publisher, does not reject the entire scrape for an unqualified sensor |
| Duplicate sensor identity | Rejects duplicate configured identities | No proven whole-batch rejection of duplicate incoming samples after label reduction |
| Queues and retries | Contains no exporter configuration | No authority revalidation of queued/retried data at Collector, agent, gateway, or storage |

The raw overlay promises no hardware metrics on failed collection, making it a
potential qualified boundary for success handling; that assumption is not an
independent cross-series gate. A synthetic source can emit success=0 alongside
valid sensor families, which this fragment still accepts. Coverage=0 may retain
valid qualified readings from a partially covered source; it must not become a
blanket suppression gate. Missing sensors are not filled with zero, but that
alone does not prove source freshness or qualified coverage.
`honor_timestamps: true` preserves explicit source timestamps. The current raw
overlay does not emit explicit timestamps on sensor samples: the receiver assigns
scrape timestamps, not BMC measurement or collection-start times. Its separate
collection-start diagnostic is dropped by this fragment and is not joined back
to the readings. The old stored-source publisher's session, collection-start,
and age checks are not reproduced.

A production writer would have to observe API failures, deletion, Project
changes, Device replacement, and mapping changes; stop the old generation;
invalidate its work and queues; remove its target; and acknowledge fencing before
starting the replacement. Removing a target file or ConfigMap does not prove a
running Collector reloaded it, and process restart alone does not clear downstream
queues. Ordinary config refresh without a proven hard expiry still allows stale
ownership indefinitely. An OTTL time predicate, even if validated for this pinned
version, would only check at processor execution, not after exporter buffering.

Disabling a Collector sending queue or retry mechanism reduces some delayed
delivery but cannot revoke an already forwarded request or a downstream agent's
persisted queue. Queued samples must retain their original owner and timestamp,
never be relabeled to the next owner. Whether previously authorized samples may
arrive after ownership ends is a product decision; this prototype does not grant
that relaxation. A tested generation/expiry and downstream fencing contract, or
an explicitly approved weaker publication contract, is required before rollout.

Therefore there is intentionally **no CLI, config-writing controller, live
configuration, deployment, or claim of equivalent fail-closed publication**.
Static labels plus eventual refresh are not a substitute for the missing
lifecycle. Do not connect this candidate receiver to customer export until the
gaps are resolved and accepted; no existing publisher or manager path is changed.

## Synthetic validation

```sh
go test -count=1 -race ./internal/hardwareotelconfig ./internal/devicehardwaremetrics
go vet ./internal/hardwareotelconfig
bash hack/validate-doc-links.sh
git diff --check
```

To intentionally regenerate the checked synthetic receiver fixture after a
compiler change:

```sh
go test ./internal/hardwareotelconfig -run TestCompileGolden -update
```

Tests cover deterministic generation, one target/job, exact label and family
selection, spoofed labels, literal sensor regex handling, component zero,
stale/future/deleting authority, mapping and physical-target mismatch, duplicate
components, invalid units, unsupported input interpolation, and concurrent
immutable compilation. They use only synthetic identities and a loopback source
address; they do not contact real Devices or read protected configuration.
