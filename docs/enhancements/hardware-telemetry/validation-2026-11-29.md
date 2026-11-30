# Hardware telemetry validation: 2026-11-29

[Hardware telemetry proposal](README.md)

## Outcome

Live Redfish reads and local exporter scrapes succeeded against three test
servers reached through a controlled management gateway. This does **not**
qualify the complete proposed metric set or the tenant delivery path. Fans
work; missing temperature and power values, incomplete PSU coverage, account
qualification, and undeployed integration remain blockers.

## Method and limits

- Built unmodified upstream `idrac_exporter` v3.1.0 at
  [`db4e371ea81fcb05b745b45944561025429c6b4b`](https://github.com/mrlhansen/idrac_exporter/tree/db4e371ea81fcb05b745b45944561025429c6b4b).
- Reached BMC HTTPS through existing gateway TCP forwards and a temporary,
  loopback-only Kubernetes port-forward. Verified each BMC against its existing
  SHA-256 public-key pin before sending credentials, including on each GET.
- A temporary local GET-only proxy supplied live Redfish responses to the
  exporter. The proxy held diagnostic credentials in memory; the
  exporter received only synthetic local credentials. The proxy rejected paths
  outside Redfish and supported no hardware writes.
- Enabled system, sensors, power, memory, storage, processors, and manager
  collection, with exporter concurrency one. Ran two independent exporter
  processes, each scraping every server once. No exporter was deployed to the
  cluster and no metrics were sent to either platform store by this test.
- This diagnostic does not validate a dedicated read-only telemetry account,
  exporter session authentication, credential rotation, or production exporter
  TLS configuration. No BMC account or setting was changed. Operational account
  details belong in restricted qualification records, not this document.
- Event logs, network metrics, Dell-specific extras, PDU collection, fault
  injection, long-term freshness, and tenant isolation were not tested.
- Raw payloads and secret-bearing configuration are not repository fixtures.
  The results below retain aggregate coverage and failure details only.

## Observed coverage

These observations apply only to the tested hardware/firmware combination.
Exact inventory and firmware identifiers are retained in restricted operational
records; they are not a compatibility claim for other hardware.

| Family | Live result | Qualification |
| --- | --- | --- |
| Fan speed | 16 RPM readings per server; exporter emits `idrac_sensors_fan_speed`. All 48 readings matched values, IDs, names, and units against the exact responses used by the repeat scrapes. | Working collection; physical sensor calibration and failure behavior untested. |
| Fan health | 16 `idrac_sensors_fan_health` series per server, all OK in this observation. | Healthy-state collection only; no failing fan was induced. |
| Temperature | 36 numeric readings per server. Additional enabled sensors lack readings on the first two servers. | Fails missing-value contract; see below. |
| System health and power state | `idrac_system_health` and `idrac_system_power_on` present on each server. | Healthy/on state observed only. |
| CPU | Health, model, core count, thread count, and maximum speed exported for one processor per server. | BMC reports 128 cores and 255 threads; exporter repeats this. Thread count needs independent inventory validation. |
| Memory | 12 module health, capacity, info, and speed series per server; aggregate memory is 1152 GiB. | Collection succeeds; error counters and fault transitions untested. |
| Storage | Each server exports nine drive-health/info series, six drive-capacity/life-left series, twelve controller-health series, and one volume-health/capacity series. | Inventory includes USB device entries as well as NVMe drives; do not equate the nine series with nine tenant data disks. |
| Drive wear | Six life-left readings per server, all 100 in these scrapes. A direct NVMe read confirms the BMC supplies `PredictedMediaLifeLeftPercent`. | Current readings available; no wear change observed. |
| BIOS and BMC firmware | `idrac_system_bios_info` and `idrac_manager_info` present. Storage-controller info also carries a firmware label. | Collection available; tenant allowlist still required. |
| PSU health, input power, capacity | No `idrac_power_supply_*` families emitted. | Not qualified; see alternate endpoints below. |
| Chassis power | Average/min/max supplied, but instantaneous power and capacity absent in raw response. | Exporter emits false zeros for the absent fields. Average accuracy/freshness unverified. |
| Exporter error counter | Zero during all initial scrapes despite the missing metrics and false zeros. | Successful scrape and zero errors do not establish complete coverage. |

The initial serialized local-proxy scrapes took approximately 35–38 seconds
per server. These include diagnostic proxy overhead and are not a production
latency benchmark or a BMC rate-limit qualification.

## Reproduced gaps

### Missing temperature readings become zero

The legacy Thermal resource reports some sensors as `State: Enabled` without
`ReadingCelsius`. The first server has 16 such entries; the second has 31;
the third has none. The first two include DIMM and RAID/battery temperature
names. The exporter produces 52, 67, and 36 temperature series respectively,
converting missing readings to zero. Raw numeric readings were nonzero.

This is a reproduced tenant-release blocker, not merely a possible exporter
issue. Preserve absent readings as absent even when State says Enabled.

### PSU and chassis power need hardware-specific investigation

On all three servers, `/redfish/v1/Chassis/Self/Power` contains no
`PowerSupplies` array. Its PowerControl entry omits `PowerConsumedWatts` and
`PowerCapacityWatts`, while supplying `PowerMetrics` averages/min/max. The
exporter produces zero instantaneous consumption and capacity.

The chassis also advertises PowerSubsystem, but the exporter prefers the
legacy Power endpoint whenever it exists. Direct PowerSubsystem inspection
returns 22 sensor-like members rather than a conventional pair of PSU
resources. Queried members lack capacity and Metrics links. Simply preferring
PowerSubsystem is not demonstrated to solve collection.

On the first server, direct reads of Sensors `103_0` and `119_0` return
`PSU0_Pin` and `PSU1_Pin`, numeric Reading values and `ReadingType: Power`,
but omit ReadingUnits. Do not publish these as watts solely from their names.
The exporter's unified sensor path skips entries without units. The Sensors
collection is also paginated: 122 members advertised, 50 on the initial page,
and a next link. Any alternative collector must handle pagination and verify
the expanded-query behavior rather than assuming a complete first page.

### Labels and hardware inventory need filtering

The exporter emits serial labels on machine, memory, and drive info; machine
info includes hostname and SKU; volume info includes a name. These raw series
are unsuitable for direct tenant exposure. Firmware availability does not
decide whether a firmware label belongs in the tenant contract.

## Existing telemetry integration

The inspected environment has an existing shared VMAgent route that selects
scrape resources and writes to local and authenticated platform metrics stores.
Deployment identifiers and credential references belong in restricted operational
records.
Inspection found zero queued bytes and zero dropped packets at that instant;
historical retry/error counters were nonzero. This establishes a configured
shared route, not successful ingestion of Fleet hardware metrics.

The BMC gateway contains discovery and VPN containers only. No Fleet/BMC
VMServiceScrape, VMPodScrape, or VMStaticScrape appeared in the inspected cell.
There is consequently no deployed hardware scrape to trace through the
platform. Allocation joins, label allowlisting, federation, project-scoped
queries, and export policies remain unverified for this feature.

## Required before qualification

1. Fix and test absent/null handling for temperature and power in upstream.
   Include enabled-but-missing and section-failure cases, not just healthy
   samples.
2. Establish MSI/AMI PSU mappings and units from vendor documentation and live
   validation, handle pagination, and compare BMC power against an independent
   source. Do not substitute the observed averages as an approved power signal.
3. Qualify a dedicated read-only account and direct exporter authentication,
   TLS, session limits, and cleanup through Fleet's account-operation contract.
4. Add the qualified exporter and scrape configuration to the existing cell
   VMAgent path. Verify actual samples in the operator store before enabling
   tenant attribution and allowlisted delivery.
5. Verify project isolation, allocation transitions, missing data, and release
   boundaries through the real tenant query/export path. Separately qualify
   event logs, extra firmware families, and PDU collection if included.
