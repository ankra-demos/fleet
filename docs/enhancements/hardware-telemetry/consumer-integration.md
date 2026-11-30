# Consumer hardware metric projection

Status: implemented pure projection library, **not a deployed consumer path**.
See the [proposal](README.md) and [hardware validation](validation-2026-11-29.md).

## Existing infrastructure inspected

Source inspection establishes an existing federation and recording-rule pattern
for other consumer services. It does not prove deployed hardware ingestion.
The resource-metrics scraper selects explicitly opted-in scrape resources and
writes to the tenant metrics store; Fleet must not broaden existing selectors.

The telemetry-services operator adds an equality filter on
`resourcemanager_datumapis_com_project_name` to each ExportPolicy selector
branch, then exports through the platform's authenticated metrics route. Fleet
must preserve that label spelling for compatibility, but a label alone is never
proof of project authority. Project-name filtering also requires lifetime-safe
routing or additional UID enforcement before enabling hardware delivery.

An operator-authenticated query route is not evidence of a project-scoped
customer endpoint. Trace tenant query and export authorization independently.
Keep actual endpoints, deployment revisions, resource names and credential
references in restricted operational records.

## Implemented boundary

`internal/hardwaremetrics.ProjectReadings` is a side-effect-free, concurrent-read
safe projection of immutable caller-owned inputs. There is no HTTP endpoint,
Prometheus parser, Kubernetes reader, recording rule, or publisher in this
package. It is not registered in a production manager. A populated Go struct
is not a credential: only a trusted service adapter may construct its
`AuthoritySnapshot` and physical reading identity.

The caller supplies a complete, revision-identified authoritative snapshot,
with an observation time and exactly one binding per device. Every binding
must contain distinct physical-device, capacity, allocation and Machine UID
fields, the consumer's typed project lifetime and routing name, custody holder,
explicit active/nonreleasing state, and coordinator activation time. Missing,
ambiguous, stale or future authority produces no samples. The caller must keep
these inputs immutable during a call; concurrency tests do not authorize
concurrent mutation of a snapshot.

The sample must be fresh, no newer than the authoritative observation, and at
least one configured scrape interval after activation. Snapshot freshness expires
at the configured age, not one tick later. Collection must happen before the
final authority observation/revalidation. The result preserves the source
timestamp: publishing it with a new timestamp would violate this contract.
This is current-sample projection, **not** historical backfill. A release
suppresses new projection; reallocation cannot relabel an earlier reading.
Already stored history retains its original project/allocation labels.

Only numeric `idrac_sensors_fan_speed` (RPM) and `idrac_sensors_temperature`
(Celsius) are accepted. Output names are respectively
`datum_metal_hardware_fan_speed_rpm` and
`datum_metal_hardware_temperature_celsius`. These names are provisional.
Power, inventory, diagnostic, health-enumeration and unknown families are
excluded. Expanding this list requires a qualified value/unit contract and
tests. Nil, NaN, infinity and negative fan RPM are omitted, not replaced by
zero. Numeric zero remains valid. This library cannot recover missingness
once a collector has converted a missing reading into zero: the collector
must provide presence-preserving values from qualified endpoints.

No incoming metric labels are copied, including project, serial, hostname,
firmware, site, device address, sensor name, or exporter-injected labels.
Output labels are exclusively the established project-name label plus
`project_uid`, `project_authority`, `allocation_uid`, `machine_uid`,
`namespace`, `machine`, and `component`. Before any runtime publisher is enabled,
verify that `namespace` and `machine` identify tenant-visible consumer records,
not provider-side inventory or internal namespaces. An adapter must not populate
them from provider records; if tenant visibility cannot be established, do not
publish. This remains an unverified integration gate, not a guarantee established
by this library. Component is a bounded numeric identity assigned by the
trusted collector adapter; the adapter must maintain a stable, collision-free
mapping for each family/device and never truncate or guess a BMC identifier.
Duplicate reading identities reject the whole batch instead of silently
overwriting a series. No credentials or provider inventory labels are emitted.

## Required authoritative adapter and coordinator changes

Current private coordination records in `internal/controller/lifecycle.go`
already retain `AssetRecord.BindingID`, epoch, claim UID, consumer project
authority/UID/route, asset identity, and custody state. `ClaimCustodyRecord`
retains matching claim, project and asset authority. `AssetCommitted` records
allocation commitment, **not** successful customer activation.
`OperationSucceeded` alone is not a verified initial network/power handoff.
The public `MachineAllocation` phase/conditions and projected Ready/CompletedAt
are not an authoritative telemetry activation timestamp.

The minimum proposed additions and checks are:

1. Reserve a private coordinator-owned `AssetRecord.ActivatedAt *metav1.Time`
   (`activatedAt,omitempty`). Write it once per binding only after a verified
   initial installation **and actual activation gate**, or verified prepared
   allocate-only network/power handoff. Keep it absent for legacy records and
   unqualified paths; clear it on a new binding. Reinstall must not reset it.
   A generic successful Install operation must never synthesize activation.
2. An authenticated service reader must validate the exact current
   custody/asset binding, claim lifetime, capacity-to-Device UID mapping, and
   current Milo Project authority/UID. Resolve project lifetime through the
   same authoritative API used by `internal/manager/project_identity.go`, not
   from a scrape target, operator-provided tenant label, or public Ready bit.
   Adapt a nonnil activation to `Binding.ActivatedAt`; nil is ineligible.
3. Suppress an asset in `AssetReleasing`, `AssetCleanupVerified`, or
   `AssetReleased`, a custody record other than Bound, and a deleting or
   Releasing consumer Machine. A release timestamp is unnecessary for this
   no-backfill component; existing durable release state is sufficient to
   withdraw current eligibility. Disconnected, partial or conflicting reads
   must not extend a snapshot's expiry.
4. Fence the final authoritative read and emission against version changes.
   A ConfigMap list or informer cache is not an atomic cross-record custody
   snapshot. Recheck relevant resource versions after collection and reject
   inconsistent bindings. The deploying service must bound and document the
   residual release-to-emission race; this pure function cannot fence a writer.
5. Use authenticated physical target mapping to fill `Reading.DeviceUID`.
   The `/scrape?target=<opaque configured id>` endpoint alone grants no tenant
   authority. Do not join using a BMC IP address or arbitrary project label.

The actual activation/handoff gate and authoritative runtime reader remain
blockers. Reserving an optional field does not make existing allocations
eligible. No deployment should fabricate activation to unblock a demo.

## Deployment and authorization gates

- Supply a fenced adapter and sample publisher with original timestamps; limit
  write access to the projected families to that service. Isolate operator raw
  and tenant projected scrape jobs. Keep all raw `idrac_*` and
  `fleet_hardware_*` diagnostics out of tenant federation.
- Add an explicit exact-family federation allowlist and output label allowlist
  in infra, using the existing collector selection and resource-metrics store.
  Do not broaden an existing networking selector or permit arbitrary project
  labels from other raw scrape jobs. Confirm actual samples in both stores.
- Verify project-scoped query and ExportPolicy export against two projects.
  The inspected export code scopes by **project name**, not project lifetime.
  Extra `project_uid` labels alone do not secure historical reads when a project
  name is reused. Before enabling delivery, prove authoritative route-name
  nonreuse for the retention period, or enforce current project UID/authority
  in both query and export selectors. This library does neither.
- Old consumers may retain their own historical samples. New allocations must
  not receive another project's historical samples; Machine UID and allocation
  UID distinguish successive machine-name lifetimes. Staleness handling in a
  metrics store is not immediate deletion of already stored series.
- Test authority outages, duplicate bindings, release/reallocate during a
  scrape, project deletion/recreation, missing values and unknown families
  through the real authenticated query/export path. Passing library tests
  does not establish those runtime guarantees.

## Validation commands

From the Fleet repository root:

```sh
go test -race ./internal/hardwaremetrics
git diff --check
```

Synthetic tests cover forged labels, exact label allowlisting, stale/future/
missing authority, duplicate/conflicting ownership, missing identities,
release and reallocation, historical attribution, guard-window boundaries,
sample time limits, absent/nonfinite readings, genuine zero, unsupported power,
duplicate sample identities, and immutable concurrent projection calls.
