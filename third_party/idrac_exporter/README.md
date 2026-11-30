# Qualified Fleet hardware collector overlay

This is an additive build overlay for upstream `idrac_exporter` v3.1.0,
commit `db4e371ea81fcb05b745b45944561025429c6b4b`. It reuses the upstream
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
create accounts, change roles, write Fleet objects or authorize custody. Known
staging credentials are Administrator; their existence does not satisfy this
gate. Account provisioning remains blocked on a durable authorized operation.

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
