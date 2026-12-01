# Inventory-owner Device hardware metrics

Status: **implemented pure projection with synthetic tests**. A separate
[independent publisher](device-owner-publisher.md) now provides the runtime
adapter and internal endpoint; neither is a deployed customer path. This is a separate product contract
from the [Metal allocation projection](consumer-integration.md), which remains
disabled. It does not manufacture a Machine, allocation, or activation time.
The [inventory proposal](../../proposals/fleet-management/inventory.md) and
[allocation proposal](../../proposals/fleet-management/bare-metal-hardware.md)
retain their separate identities and authorities.

## Scope and output contract

The current inventory-owning **Project** receives qualified fan RPM and
temperature readings for its Device irrespective of allocation or custody state.
Allocation, release, service holds, recovery, and unverified custody do not change
inventory ownership or suppress these readings. Unknown ownership, deleting
identities, or unqualified physical mapping still fail closed. This grants
observation only; it neither verifies custody nor publishes capacity.

The separate Metal Machine product projects readings to consumers only under
its activation and release authorization. An inventory owner and a Metal
consumer can receive separate series for the same physical asset, each under
its own identity and visibility contract.

Reserve `datum_fleet_device_hardware_*` for this product. The implemented families
are exactly:

| Qualified source family | Output family | Unit |
| --- | --- | --- |
| `idrac_sensors_fan_speed` | `datum_fleet_device_hardware_fan_speed_rpm` | RPM |
| `idrac_sensors_temperature` | `datum_fleet_device_hardware_temperature_celsius` | Celsius |

The output label set is exactly:

| Label | Meaning |
| --- | --- |
| `resourcemanager_datumapis_com_project_name` | Existing exact project routing name, read from current authoritative Project identity |
| `project_uid` | Immutable Project lifetime UID |
| `project_authority` | Authority identifying the Project identity domain |
| `device` | Bounded, sanitized name of the inventory Device visible to that owner |
| `device_uid` | Exact Device incarnation UID |
| `component` | Stable decimal identity in `0..4095`, assigned by the qualified adapter per Device and family |
| `visibility` | Literal `inventory_owner` |

The projection sanitizes by rejecting names outside its bounded lowercase
alphanumeric/dot/hyphen allowlist, rather than transforming two names into the
same label. Identity fields are bounded ASCII tokens. These checks do not prove
that a name is safe to expose: the inventory authority must supply the owner's
visible Device name, never a BMC hostname, address, serial, or provider alias.
UIDs disambiguate name reuse. No allocation, Machine, namespace, address, serial,
site, raw sensor name, credential, or incoming metric label is emitted.
Forged incoming project/device/component/visibility labels are ignored; all
output labels are constructed from validated trusted inputs.

Every output retains the **original sample timestamp**. Missing/nonfinite values
and negative RPM are omitted; numeric zero and negative Celsius are valid.
Power, health enumerations, inventory, and diagnostic families are excluded.
Each exact sensor must appear in a qualified physical mapping. Stable component
identities must not be inferred from scrape order, truncated raw names, or a
collision-prone hash, and must not be reused for a replacement sensor within a
Device lifetime. Exhausting the component bound suppresses new identities until
the contract is revised. Mapping changes invalidate in-flight samples.

## Implemented component boundary

`internal/devicehardwaremetrics.ProjectReadings` accepts immutable `Snapshot`,
`Policy`, and `Reading` inputs and returns independent series. It has no network,
Kubernetes, Prometheus parsing, manager registration, or publication code. It does
not import or weaken the Metal projection. Concurrent reads are safe; concurrent
mutation of inputs is unsupported.

A binding requires fresh revision-bearing observations of the Device, Project,
and physical mapping. The snapshot assembly must follow those reads. Every final
read must follow collection. Age limits are strict: evidence at its maximum age
is expired; future and zero times fail. Missing/deleting identities, malformed or
conflicting authority, incomplete snapshots, duplicate Devices/physical targets,
ambiguous project routes, and duplicate qualified sensors reject the whole batch.
Missing bindings emit nothing. Duplicate reading identities reject the entire
batch even if one copy has an invalid value or old ownership token.

The collector binds every sample **before collection** to Project authority/UID,
Device UID, ownership period, and mapping revision. The final observation must
match those exact identities. Samples must be strictly after ownership and
mapping start times; equality is rejected to avoid attributing samples on an
ambiguous transition timestamp. Tokens and times are adapter evidence, not new
public API fields. There is no eligibility window, custody read, operation fence,
or allocation coordination requirement in this Device projection.

Caller-populated evidence and `Snapshot.Complete` are **not production proof**.
The library validates structure and consistency under a trusted-adapter
assumption. Never expose this function as an endpoint accepting authority from
a tenant, operator scrape labels, or an arbitrary configuration file.

## Runtime interface and adapter obligations

The concrete library input is:

- `Binding{Device, Project, Mapping}`.
- `Project{AuthorityID, Name, UID, Evidence, Deleting}`.
- `Device{Name, UID, Evidence, Deleting, OwnershipID, OwnedSince}`.
- `Mapping{Evidence, DeviceUID, PhysicalID, TargetID, ValidSince, Sensors}`.
- `Reading{DeviceUID, OwnershipID, MappingRevision, ProjectUID,
  ProjectAuthority, Sensor, Value, ObservedAt, Labels}`.

The checkout has
[`manager.ResolveProjectIdentity`](../../../internal/manager/project_identity.go),
which reads an active Milo Project through `client.Reader` and returns
`controller.ProjectIdentity{AuthorityID, RouteName, UID}`. It does not retain
Project resourceVersion or observation time. An independent publisher must use
an authenticated uncached Milo reader, a trusted authority configuration tied to
that endpoint, and a project-scoped uncached Device reader. It must retain both
reads' resourceVersions, UID, and deletion state. Project name is a lookup route,
not proof of ownership.

The current [Device API](../../../internal/api/inventory/v1alpha1/types.go) is
project-scoped and has Kubernetes identity metadata, immutable chassis identity,
and a BMC endpoint. It has no ownership-transition epoch or qualified telemetry
sensor mapping. Its serial/SystemUUID are matching evidence, explicitly not
authenticators. Device BMC addresses and raw labels cannot establish authenticated
physical mapping, firmware/unit/missingness qualification, or stable bounded
sensor identities. The [independent publisher](device-owner-publisher.md) consumes explicit protected
operator qualification records for this mapping. The repository does not supply
real physical qualification evidence; an arbitrary UID relabel remains insufficient.

A runtime integration must:

1. Resolve the current Project lifetime and read the Device in that authenticated
   project context before collection. Establish ownership continuity for the
   observation session. A session may conservatively start a new ownership token
   and time at a successful read, discarding older samples; it must never reuse
   tokens after loss of continuity or an ownership transition, including A → B → A.
2. Obtain the exact authenticated physical mapping and qualified sensor identities.
   Pin its revision before collection and preserve original sample timestamps.
   A raw query result or a freely chosen target parameter is insufficient.
3. Re-read Project, Device, and mapping after collection. Reject deletion,
   replacement, changed ownership, missing authority, or changed mapping.
   Revalidate Project identity independently even when a Device or route name
   appears unchanged. Assemble the snapshot only after successful final reads.
4. Publish only the two allowlisted families and exact label set, preserving
   original timestamps. Restrict ingestion to the authenticated publisher and
   bind queued writes/retries to the original Project and Device lifetime.
   Current reads alone do not provide an atomic ownership-to-publication handoff;
   the eventual ownership transition/publication contract must address that race.
   Allocation and custody transitions require no telemetry publication barrier.

Prefer an independent telemetry publisher deployment. The reported staging
manager revision
[`2f8ea74bcb6a81c8e841e844c8aafcbe4b6306f1`](https://github.com/datum-cloud/fleet/tree/2f8ea74bcb6a81c8e841e844c8aafcbe4b6306f1)
diverges from this checkout; this library does not justify replacing that manager.
Qualified raw readings have been reported for three DFW3 Devices in the
datum-cloud Project, but this component has performed no live validation or
customer ingestion. Telemetry performs no provisioning, hardware writes,
custody verification, cleanup, or capacity publication.

## Historical visibility and query/export isolation

This is current-sample projection, not historical backfill. Allocation and
custody changes do not interrupt owner samples or create a new observation window.
An ownership transition changes the ownership token even for A → B → A.
Project deletion/recreation changes Project UID. Hardware replacement changes
Device UID. Neither reused Project names nor reused Device names may relabel old
samples.

Previously stored samples retain their original Project authority/UID, Device UID,
and visibility. An owner can retain history it received during its own ownership
period; samples are not rewritten for a later owner. If the same
Project lifetime later owns the Device again, its own earlier history remains
attributed to it. A Device detail query must select its exact Device UID, never
name alone; a newly created Device with the same name is not the old Device.
Project-wide authorized history may include that Project's retired Devices, but
must not present those readings as belonging to a replacement.

This release uses the existing customer query/export authorization by Project
**name**. It does not change IAM, add UID-pinned queries, or migrate the query or
export services. Federation must allow exactly the two families and the label
set above, including visibility, and exclude raw metrics. Existing Project-name
isolation must remain effective across queries, metadata/discovery, and exports.

**Deferred known limitation:** no durable Project route-name nonreuse guarantee
has been established. If a Project name is reused, the current authorization may
expose retained history from its previous lifetime, including through aggregates,
metadata, or exports. The `project_uid` and `project_authority` labels preserve
provenance but do not enforce lifetime isolation. Current inventory UID checks
reject publication under a replaced identity; they cannot revoke access to
already stored samples. Device UID selectors distinguish replacement Devices in
detail views but are not an authorization boundary. Recreation-aware query/export
controls and their rollout are deferred, not activation prerequisites for this
release. A future lifetime-isolation contract would need authority/UID enforcement
before query evaluation and export, with recreation and historical-range tests.
This component implements none of those query controls and makes no claim that
same-name Project recreation is isolated.

## Validation

From the repository root:

```sh
go test -count=1 -race ./internal/devicehardwaremetrics ./internal/hardwaremetrics
bash hack/validate-doc-links.sh
git diff --check
```

Synthetic regressions cover exact families/labels/timestamps, forged labels,
missing/nonfinite readings, valid zero/negative temperature, strict freshness,
invalid/deleting/stale authority, ambiguous identities/routes, duplicate sensors,
ownership/mapping transitions, Project recreation and authority changes, Device
replacement, preserved history, two Projects, and concurrent immutable calls.
They validate the library contract, not authenticated API provenance or live
publication fencing. The existing Metal projection race tests run separately
and its activation/release authorization remains unchanged.
