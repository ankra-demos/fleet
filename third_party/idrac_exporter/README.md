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
- Opt-in `GET /scrape/qualified?target=asset-a&revision=<bundle-sha256>`:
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

The qualified source path is implemented in this same binary and covered by
synthetic tests, not live hardware qualification or rollout approval. The
[source-boundary design](../../docs/enhancements/hardware-telemetry/otel-source-boundary.md)
describes its rationale and observational limitations. Initial live acceptance,
if separately authorized, is **srv3 only**. Raw `/scrape` remains operator-only,
has no inventory dependency, retains its original diagnostics and implicit scrape
timestamps, and is never used as fallback for qualified output.

Add these fields alongside `targets` in the source JSON configuration:

```json
{
  "active_generation_file": "/run/telemetry/active-generation",
  "qualified": {
    "asset-a": {
      "bundle_file": "/run/telemetry/generation-one/qualification.json",
      "api_endpoint": "https://api.example.invalid",
      "api_ca_file": "/run/telemetry/generation-one/api-ca.pem",
      "api_token_file": "/run/telemetry/generation-one/api-token",
      "max_sample_age_seconds": 60
    }
  }
}
```

`qualified` keys must already exist in `targets`. `api_endpoint` is a root HTTPS
origin whose host, including any explicit port, equals `projectAuthority` below.
CA trust and hostname verification are mandatory for inventory. Use exactly one
API credential mode: `api_token_file`, or both `api_certificate_file` and
`api_key_file` (PEM client certificate/key). These are distinct from BMC Basic
credentials; no kubeconfig parser, executable auth, proxy inheritance, redirects,
discovery, list/watch, or write requests exist in the source reader. Its response
limit is 2 MiB and each request shares the request-derived scrape deadline.
`max_sample_age_seconds` is explicit, 1–600, and must match the approved freshness
policy; the limit is not a recommendation to widen that policy.

The marker's value is a nonempty opaque operator-issued generation identifier,
for example `generation-one\n`, **not** a filename, reload instruction, or bundle
digest. At startup the binary captures all exact bytes, file identities, modes,
and modification times for the source JSON, marker, bundle, referenced BMC CA,
and API CA/certificate/key/token files. Qualified startup requires restricted
regular files (no other-user permissions or group write; typically `0600` or
`0640`), at most 2 MiB each. BMC CA bytes must match those used to create the raw
collector. It rechecks these inputs before and after qualified collection and
before writing its buffered HTTP body. Any observed replacement, modification,
removal, or expired bundle latches **all qualified targets** unavailable until
restart, even if the old contents return. There is no hot reload. Raw collection
continues with its original startup configuration. The qualified route receives
only captured credentials: **rotating its API token requires replacing/restarting
the exporter with a complete accepted generation**. It does not reread a new
token for the next request. An observed token change during collection rejects
that response; restoring the old token does not clear the latch. The separate
legacy publisher adapter supports file-token rereads through the common reader;
that behavior does not apply to `/scrape/qualified`.

`TestQualifiedHTTPProtectedInputLatch/token` rotates the token during a Thermal
read and verifies no qualified samples escape, restoration does not recover the
latched route, and raw collection remains independent. Stage a complete credential
generation, quiesce the old qualified instance, then replace it and verify a fresh
qualified scrape. Do not remove the token from the guard or automatically restart
against an unreviewed generation to hide a rotation failure.

Use an immutable versioned directory plus a separately delivered active marker.
Create the complete generation before startup. A marker mounted through `subPath`
or another immutable object cannot revoke an old process by changing a different
object. Remove/quiesce old qualified instances and scrape reachability before
replacement. Observations cannot detect a change-and-restoration wholly between
checks, nor make projected-volume propagation synchronous.

### Exact non-secret bundle

Qualified scraping now requires the separate
[authenticated HTTPS listener](../../docs/enhancements/hardware-telemetry/qualified-https.md).
The raw HTTP listener never serves `/scrape/qualified`. Configure the dedicated
scraper client identity and guarded server TLS files before enabling qualified
targets; the bundle revision is not authentication. See that contract for the
required `qualified_listener` object and authenticated latch health signal.

The bundle schema is
[`hardwarequalification.Bundle`](../../internal/hardwarequalification/bundle.go).
This synthetic example is deliberately expired and must not be activated:

```json
{
  "target": "asset-a",
  "projectAuthority": "api.example.invalid",
  "project": "owner",
  "projectUID": "project-1",
  "projectRevision": "1",
  "namespace": "inventory",
  "device": "server-1",
  "deviceUID": "device-1",
  "deviceRevision": "2",
  "physicalID": "asset-a",
  "systemUUID": "00000000-0000-4000-8000-000000000001",
  "endpoint": "https://bmc.example.invalid:443",
  "systemPath": "/redfish/v1/Systems/Self",
  "chassisPath": "/redfish/v1/Chassis/Self",
  "thermalPath": "/redfish/v1/Chassis/Self/Thermal",
  "qualifiedAt": "2026-01-01T00:00:00Z",
  "expiresAt": "2026-01-02T00:00:00Z",
  "evidenceRef": "reviewed-physical-sensor-and-trust-qualification-1",
  "sensors": [
    {"family":"idrac_sensors_fan_speed","component":0,"id":"fan-1","name":"Fan","units":"rpm","context":""},
    {"family":"idrac_sensors_temperature","component":1,"id":"temp-1","name":"Inlet","units":"celsius","context":""}
  ]
}
```

Call `Bundle.Validate(now)` then `Bundle.Revision()`. The revision is lowercase
hex SHA-256 of `json.Marshal(Bundle)` using the struct's field order, explicit
empty fields, and Go's time encoding, not the original file's whitespace or a
password-derived hash. Sensors must be strictly sorted by `family + NUL + id`;
duplicate family/ID and family/component identities are forbidden. Components
must be explicit, including zero. Sensor names/context/unit tuples are exact.
The source and Collector owner must use the same struct/revision rather than
independently hash arbitrary JSON. No BMC endpoint, UUID, physical identity,
evidence reference, or credentials belong in Collector labels; only the digest
is needed for source selection. The evidence reference covers operator approval
of the physical System/Chassis/Thermal mapping, sensor units/missingness, and
source trust configuration. A digest does not authenticate that approval.

Project/Device `Revision` fields pin exact expected Kubernetes resourceVersions.
Every scrape performs uncached Project and scoped Device GETs before hardware
work and again after all sensor observations, requiring names, namespace, UIDs,
resourceVersions, no deletion, and matching inventory `spec.identity.systemUUID`.
Even unrelated inventory edits suppress output until the operator renders a new
bundle and matching Collector configuration. The root Project path is
`/apis/resourcemanager.miloapis.com/v1alpha1/projects/{project}`; the Device path is
that path plus
`/control-plane/apis/fleet.datumapis.com/v1alpha1/namespaces/{namespace}/devices/{device}`.

The selected live System UUID is checked before and after thermal reads. Only
canonical nonzero UUIDs are accepted; the BMC may vary hexadecimal letter case,
but there is no byte-order, serial, hostname, or address fallback. Inventory and
bundle UUIDs must be lowercase. Initially only a single advertised System is
supported. Present System→Chassis and Chassis→ComputerSystems associations must
be unambiguous and match the approved paths; absent associations rely on the
explicit operator-qualified mapping, not inferred physical affinity. Thermal
must resolve to the exact approved path. Unexpected/duplicate sensor identities
or changed tuples fail the whole qualified batch. Missing/disabled/null values
are absent, actual zero and negative Celsius survive, and negative RPM/nonfinite
values are omitted. Raw coverage diagnostics are not customer admission gates.

### Output and residual limits

Only `idrac_sensors_fan_speed` and `idrac_sensors_temperature`, with their raw
qualified tuples, are emitted. A stock Collector alone assigns the final names,
components and seven product labels. The shared validator enforces authority,
mapping, sample age and evidence ordering without formatting product output.
Both routes share the nonblocking per-target BMC gate, not cached observations.
Cancelled, overlapping, failed-authority and invalidated qualified requests
produce bounded errors with **no metric bytes**; a late failure cannot expose a
partial sensor response. The raw route does not become a customer escape hatch.

Every returned sensor includes an explicit millisecond timestamp from successful
decoding/validation of its Thermal response. This is **source observation time,
not BMC measurement time**. Validation uses that serialized instant, strictly
after both session start and qualification time, never future/stale, and no later
than every final inventory observation. Equality caused by millisecond truncation
omits the sample; no artificial time increment or backfill is applied. Expiry,
sample age, request cancellation and protected inputs are rechecked after HTTP
formatting. One legacy Thermal response is supported; all its sensors share its
observation instant. Other sensor APIs are not silently treated as equivalent.

Independent inventory GETs, BMC reads, file checks and output are not a
transaction. Changes after the final check remain possible; resourceVersions
are not ownership leases/epochs. No new fencing protocol is claimed. Accepted
samples subsequently queued by the Collector retain their original attribution
and timestamp; they are neither reauthorized at dequeue nor relabeled to a new
owner. Bound retention operationally. Historical Project-name authorization and
strict revocation remain separate unresolved concerns.

Synthetic coverage includes exact authenticated API paths, certificate/token
transport, root/UID/deletion/namespace/revision failures, malformed/trailing/
oversized bodies, redirects and deadlines; live UUID and association mismatch;
raw independence; late HTTP failures without partial sensor bytes; protected-file
invalidation/restoration; sensor tuple ambiguity/missingness; explicit timestamp
precision; cancellation and concurrent raw/qualified scrapes. These tests do not
establish live srv3 qualification, authenticated ingress, production Collector
acceptance, image deployment, or end-to-end customer query isolation.
