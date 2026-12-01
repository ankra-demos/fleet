# Qualified Fleet hardware collector overlay

This is an additive build overlay for upstream `idrac_exporter` v3.1.0,
pinned by [REVISION](REVISION). See [NOTICE](NOTICE) for attribution. It reuses the upstream
Redfish resource models, metric descriptors, health mapping and metric emission
methods. It does not vendor a second general-purpose Redfish exporter, modify
upstream source files, or run the unrestricted upstream HTTP entrypoint.
Upstream's MIT license is retained in the runtime image.

The [proposal](../../docs/enhancements/hardware-telemetry/README.md) selects
upstream, and the [validation](../../docs/enhancements/hardware-telemetry/validation-2026-11-29.md)
reproduces false zeros, incomplete coverage and unsafe tenant labels. The additive
entrypoint avoids upstream session creation/deletion, HEAD probes, raw debug
payload logs, partial-success behavior and cached collection. Missing readings
use pointer fields over the upstream models, without changing upstream APIs.
These changes are local, not upstream contributions or a production qualification.

## Build and synthetic validation

Run from the repository root, with Go 1.27.4, Git and a C toolchain for the race
detector. The helper exports exactly the pinned revision, ignores working-copy
modifications, overlays the reviewed sources, checks formatting, runs synthetic
tests with the race detector, and builds the binary:

```sh
sh hack/build-hardware-telemetry.sh /tmp/fleet-hardware-telemetry
# Optional existing checkout containing the pinned commit, avoiding a fetch:
sh hack/build-hardware-telemetry.sh /tmp/fleet-hardware-telemetry /tmp/fleet-telemetry-idrac-v3.1.0
docker build -f build/hardware-telemetry.Dockerfile -t fleet-hardware-telemetry:local .
```

The container uses repository-root context, digest-pinned Go/runtime images,
the exact upstream Git commit, upstream's module checksums, and `-mod=readonly`.
The overlay uses `.go.txt` suffixes so Fleet's own Go module never imports
upstream's internal packages; the helper and Dockerfile materialize ordinary
`.go` sources inside the upstream module. To format changes, run `gofmt -w` on
the changed `.go.txt` files. No Fleet module dependency changes are needed.

Both builds also stage the canonical standard-library-only
[`internal/hardwarequalification`](../../internal/hardwarequalification/validation.go)
sources and tests, without rewriting their imports. Build-time dependency checks
reject nonstandard dependencies in that package. Fleet's existing publisher uses
the same exact-GET reader; its projection retains product naming/labels over the
same validator. The upstream overlay never imports Fleet's module. Run the Fleet
side regression checks with:

```sh
go test -race ./internal/hardwarequalification ./internal/devicehardwaremetrics ./internal/devicehardwarepublisher
```

## Runtime contract

Entrypoint: `/fleet-hardware-telemetry`. Flags:

```sh
/fleet-hardware-telemetry --config=/run/telemetry/config.json \
  --listen=127.0.0.1:9348 --timeout=45s
```

The default bind is loopback. Only deliberately protected staging packaging
should bind `0.0.0.0:9348`; this HTTP server has no ingress authentication.
Network policy must restrict it to the trusted scraper. The timeout covers the
entire live target scrape, is positive and at most two minutes; configure the
scraper timeout above it. There is no background polling or automatic discovery.

- `GET /healthz`: process health only, never BMC or hardware readiness.
- `GET /scrape?target=asset-a`: Prometheus text for one exact configured opaque
  ID. URLs, groups, multiple selections and unconfigured IDs are not accepted.
- Opt-in `GET /scrape/qualified?target=asset-a&revision=<assignment-sha256>`:
  inventory-owner-qualified sensor tuples with source observation timestamps.
  This route is served only by the separate mTLS HTTPS listener when `qualified`
  and `qualified_listener` are configured together, never by raw HTTP. Its digest
  is not a credential; the validated scraper certificate and exact URI SAN
  authorize access. See the [listener contract](../../docs/enhancements/hardware-telemetry/qualified-https.md).
- No `/metrics`, reload endpoint, discovery output, session writes, management
  operations or default/fallback target.

The JSON file must be a regular restricted file, with no world permissions
(for example `0600` or `0440`), on memory-backed storage provided by deployment.
The executable cannot prove that a filesystem is memory-backed. Mount only a
dedicated telemetry Secret; never reuse administrator discovery or operations
credentials. This synthetic shape is not an approved live target:

```json
{
  "targets": {
    "asset-a": {
      "endpoint": "https://bmc.example.invalid:443",
      "username": "synthetic-read-only-user",
      "password": "synthetic-not-a-secret",
      "read_only_qualified": false,
      "system_path": "/redfish/v1/Systems/Self",
      "chassis_path": "/redfish/v1/Chassis/Self",
      "spki_sha256": "0000000000000000000000000000000000000000000000000000000000000000"
    }
  }
}
```

`read_only_qualified` MUST be true to start. It is an explicit attestation by
the operator-owned renderer after a dedicated read-only account is qualified,
not a BMC role check or account-operation authority. This program does not
create accounts, change roles, write Fleet objects or authorize custody. Existing diagnostic credentials do not satisfy this gate. Account provisioning
requires a durable authorized operation.

`endpoint` is HTTPS origin only. Use either `ca_file` (PEM trust roots), system
roots when omitted, or `spki_sha256` (64 hexadecimal characters, SHA-256 of the
certificate's SubjectPublicKeyInfo). Pin mode validates the exact key and
certificate validity period before sending Basic authentication; it deliberately
substitutes the independently recorded pin for CA/hostname validation, allowing
existing gateway forwards. CA and pin modes cannot be combined in configuration.
There is no unverified TLS option and no environment proxy inheritance.

Configuration is immutable until restart. Stop/restart the old instance when
removing targets or rotating credentials/pins; no reload silently retains old
targets. An HTTP 401 or 403 permanently blocks that target in this process,
until operator remediation and restart. There are no automatic authentication
retries, session creation, password logs, target URL logs or raw-body logs.

The configured system and chassis paths are explicit physical selection inputs;
both must occur in their current advertised Redfish collections. No first-member
guessing or allocation/installation/node identity inference is performed.
The scraper owns trusted asset/site labels and any later allocation join; they
must not come from BMC hostnames, serials or the opaque target parameter alone.

## Metrics and failure semantics

Only these upstream metric families are emitted:

| Family | Labels | Value contract |
| --- | --- | --- |
| `idrac_system_health` | `status` | OK=0, Warning=1, Critical=2; unknown omitted |
| `idrac_sensors_fan_health` | `id`, `name`, `status` | Same health mapping; enabled fans only |
| `idrac_sensors_fan_speed` | `id`, `name`, `units` | Numeric reading with explicit RPM units; zero is valid |
| `idrac_sensors_temperature` | `id`, `name`, `units`, `context` | Numeric legacy Thermal ReadingCelsius; zero and negative values valid |

Only legacy Thermal is in this qualified subset. No PSU watts, PowerSubsystem
mapping, unified Sensors reading, average-power substitution, inventory/serial,
firmware, CPU, memory or storage family is exposed. Names/context are BMC data,
not trusted tenant attribution; delivery still requires a tenant label allowlist.
Sensor IDs require explicit MemberId and duplicates fail the whole scrape.

- `fleet_hardware_collection_success`: 1 only when all required resource reads
  finish within the deadline; otherwise 0 and **no hardware metrics**. A 200
  scrape response is not success by itself.
- `fleet_hardware_coverage_complete`: 1 only with known system health, nonempty
  fans/temperatures, and a usable reading/health for every returned sensor in the
  selected subset. Missing/null/disabled/unknown entries make it 0. Numeric
  values from other valid entries still appear; no absent value becomes zero.
- `fleet_hardware_collection_started_timestamp_seconds`: emitted only for a
  successful current read, using the start of that scrape, never a cached last
  success. This establishes collection age, NOT BMC sensor measurement freshness.

Coverage is structural, not proof that a BMC silently omitted a physical sensor
or that its measurement is current. Hardware inventory baselines, firmware
qualification and independent freshness/calibration remain external gates.
Neither diagnostic opens allocation/readiness gates or claims full hardware
qualification. Consumers must evaluate success, coverage and age independently.

All requests are GET-only, redirect-free and same HTTPS origin under
`/redfish/v1/`. Collection membership follows relative or absolute same-origin
next links, rejects cycles/duplicates/count mismatches, and fetches members
explicitly rather than trusting `$expand`. Bounds are 16 pages per collection,
1024 members/sensors, 128 requests per scrape, 2 MiB per response, and the whole
scrape deadline. Concurrent scrapes do not share cached results or queue more
BMC work: the HTTP adapter rejects overlap, and the collector fails it closed.
Legacy Thermal arrays with next links or mismatched advertised counts are
unsupported and fail closed; they are never reported as complete coverage.

Synthetic tests exercise missing/null/zero/negative readings, unhealthy and
unknown status, missing sections after success, identity selection, pagination,
cycles/count mismatch, same-origin restrictions, TLS roots/pins, redirects,
authentication blocking, bounds, deadline cancellation, concurrent scrapes,
configuration permissions and error/label filtering. No test contacts hardware.

Container execution, real read-only credentials, the platform ingestion path,
tenant attribution/isolation and live sensor comparison are deployment-owner
acceptance work, not established by these unit tests.

## Opt-in inventory-owner source boundary

The qualified path trusts control-plane supplied targets, owner labels, and sensor
mappings. It performs no inventory API reads and has no qualification expiry.
Stale ownership is a control-plane configuration issue. The control plane must
register, update, and remove targets; that controller is subsequent work and is
not implemented here. See the [current assignment contract](../../docs/enhancements/hardware-telemetry/trusted-assignment.md).
The older [source-boundary proposal](../../docs/enhancements/hardware-telemetry/otel-source-boundary.md)
is superseded for this path. The standalone publisher remains a separate library.

Configure these fields alongside `targets` and the
[authenticated HTTPS listener](../../docs/enhancements/hardware-telemetry/qualified-https.md):

```json
{
  "qualified": {
    "asset-a": {
      "assignment_file": "/run/telemetry/assignment.json",
      "max_sample_age_seconds": 60
    }
  }
}
```

Qualified keys must already exist in `targets`. Sample age is explicit, 1–600
seconds. There are no API credentials or active-generation marker. Old settings
are rejected as unknown fields. The listener still requires a verified scraper
certificate and exact URI SAN; raw HTTP never serves the qualified route.

### Exact non-secret assignment

The schema is [`hardwarequalification.Assignment`](../../internal/hardwarequalification/assignment.go).
This example uses synthetic identities and is not a live hardware qualification:

```json
{
  "target": "asset-a",
  "projectAuthority": "api.example.invalid",
  "project": "owner",
  "projectUID": "project-1",
  "namespace": "inventory",
  "device": "server-1",
  "deviceUID": "device-1",
  "physicalID": "asset-a",
  "systemUUID": "00000000-0000-4000-8000-000000000001",
  "endpoint": "https://bmc.example.invalid:443",
  "systemPath": "/redfish/v1/Systems/Self",
  "chassisPath": "/redfish/v1/Chassis/Self",
  "thermalPath": "/redfish/v1/Chassis/Self/Thermal",
  "sensors": [
    {"family":"idrac_sensors_fan_speed","component":0,"id":"fan-1","name":"Fan","units":"rpm","context":""},
    {"family":"idrac_sensors_temperature","component":1,"id":"temp-1","name":"Inlet","units":"celsius","context":""}
  ]
}
```

Call `Assignment.Validate()` then `Assignment.Revision()`. The revision is
lowercase hex SHA-256 of `json.Marshal(Assignment)`, using the struct field order
and explicit empty fields, independent of source JSON whitespace. Sensors must
be strictly sorted by `family + NUL + id`; duplicate family/ID and
family/component identities are forbidden. Components must be explicit, including
zero. Sensor names, units, and context are exact. The digest binds exporter and
Collector configuration; it is neither an ownership lease nor authentication.
Use `CompileAssignmentMTLS(assignment, exporterURL, transport)` to generate the
receiver and deterministic label transforms without inventory snapshots or a clock.

Source JSON, assignment, BMC CA (when configured), and listener TLS files must be
restricted regular files (no group write/execute or other permissions, at most
2 MiB each). Their accepted bytes and file identities are immutable until restart.
The guard checks before and after collection and before output; an observed
replacement, modification, or removal latches qualified serving unavailable until
restart, even if old bytes return. This is configuration consistency, not an
ownership check. Raw collection remains independent with its startup inputs.
Control-plane rollout must replace/restart affected exporters and matching
Collector configuration, and stop removed targets. Updating another ConfigMap
cannot change an existing process; no lease or inventory polling compensates for
missed control-plane updates.

### Source checks and output

Verified BMC TLS/pinning and dedicated read-only credentials remain mandatory.
The live selected System UUID must match the assignment before and after Thermal
collection. Canonical nonzero UUIDs are required (BMC hexadecimal case may vary).
Only one advertised System is supported. Present System/Chassis associations
must be unambiguous and match assigned paths; Thermal must resolve to the assigned
path. Missing associations rely on the explicit physical mapping. Unexpected or
duplicate sensor identities and changed tuples reject the whole qualified batch.
Missing, disabled, null, negative RPM, and nonfinite readings are absent; actual
zero and negative Celsius remain valid.

Only assigned `idrac_sensors_fan_speed` and `idrac_sensors_temperature` tuples
are emitted. The stock Collector assigns the two final names, stable components,
and seven product labels. Raw diagnostics never enter this response. Each sample
keeps its explicit millisecond timestamp from decoding the Thermal response.
This is source observation time, not BMC measurement time. Future or stale
samples are omitted; sample age is rechecked before HTTP output. No fabricated
authority timestamps, qualification window, or final-read timestamp is used.

Both routes share the nonblocking BMC gate, not cached batches. Cancellation,
identity failures, input changes, and overlap return bounded errors without
partial metric bytes. Qualified failure never falls back to raw output. Tests
cover these cases, mTLS caller identity, verified BMC transport, timestamps,
missingness, and static assignment operation without inventory access.
The pinned build helper runs these tests with the race detector.

Already accepted samples queued downstream retain their original labels and
timestamps. The exporter does not reauthorize queued data or fence history.
Control-plane registration/removal, live hardware qualification, transport
acceptance, and customer query isolation remain separate rollout work.
