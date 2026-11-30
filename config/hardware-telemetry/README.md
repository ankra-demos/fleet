# Disabled staging hardware telemetry

This is an operator-only staging template, not a deployed or qualified service.
The [proposal](../../docs/enhancements/hardware-telemetry/README.md),
[validation](../../docs/enhancements/hardware-telemetry/validation-2026-11-29.md),
and [collector contract](../../third_party/idrac_exporter/README.md) describe its
limits. No production root includes this directory. `staging` renders a
zero-replica Deployment, ClusterIP Service, and two NetworkPolicies; it creates
no Secret, namespace, account, target mapping, scrape resource, or tenant labels.
The intentionally unusable image is a rollout interlock, not a published image.

```sh
kubectl kustomize config/hardware-telemetry/staging
go test ./config/hardware-telemetry
```

## Observed staging wiring (2026-11-29)

GET-only inspection of `us-central-1-staging-lab` found:

- `telemetry-system/gke-remote-write` has `selectAllByDefault: true`; service,
  pod, and static scrape selectors and namespace selectors are absent. No label
  is needed for a new VMStaticScrape. Its default interval is 30s; this template
  explicitly uses 60s with a 55s scrape timeout for the collector's 45s deadline.
  Do not narrow its global selectors or replace its remote-write list: existing
  consumers depend on them. `etcd-local` has `selectAllByDefault: false`.
- The shared agent writes to
  `http://vmsingle-edge-metrics.telemetry-system.svc.cluster.local:8429/api/v1/write`
  and `https://telemetry-system.staging.env.datum.net/metrics/api/v1/write`.
  The latter references `remote-write-basic-auth` keys `username` and `password`.
  No Secret values were read for this investigation. Authentication is configured;
  hardware ingestion has not been verified.
- Flux `flux-system/monitoring-infrastructure` owns the agent via infra path
  `infrastructure/monitoring/victoria-metrics/edge/staging`, source
  `GitRepository/flux-system` (`datum-cloud/infra`, `main`). Its observed revision
  was `440d3479a55483d424160a074027a52659d8f95a`.
- Flux `fleet-bmc-gateway-milo` points at
  `apps/fleet-system/bmc-gateway/staging`. That exact revision's kustomization
  includes only `namespace.yaml`, `milo-client-cert.yaml`, and
  `milo-kubeconfig.yaml`. The gateway Deployment's managed fields instead name
  `kubectl-client-side-apply`, `kubectl-patch`, and `kube-controller-manager`.
  This is **not** evidence that Flux owns the gateway Deployment or Service.
- The gateway Service exposes TCP 10077, 10078, and 10079. Existing ingress permits
  `fleet-site/fleet-site-worker`. The additive policy here permits only this
  collector on those same ports and does not replace the existing policy or VPN.
- Namespace Secret metadata lists three existing `bmc-srv*-rk01-dfw3` records,
  the discovery Milo client certificate, and the VPN Secret. No dedicated
  telemetry account Secret was identified. Metadata cannot establish BMC roles;
  existing discovery credentials were previously observed as Administrator.
- Discovery configuration identifies Milo project `datum-cloud`, Device namespace
  `default`, and its mounted Milo kubeconfig. No Fleet/Metal CRDs appeared in the
  cell. The cell's resources and discovery configuration are not authoritative
  allocation or activation records.

The local infra checkout was older (`eb2f95cdf48aeb68c78ee8980f14791ba6bedabb`).
Do not confuse those source files with the live revision. Its operator ingest
route rewrites `/metrics` to VMInsert `/insert/0/prometheus/` and uses Envoy basic
authentication. Its separate resource-metrics collector selects
`telemetry.miloapis.com/resource-metrics-collector: "true"` scrape resources and
writes to the tenant/resource VMSingle. Existing federation selects networking
families, not hardware. The staging resource query route uses JWT plus an
operator email allowlist, not demonstrated project authorization. See
[consumer integration](../../docs/enhancements/hardware-telemetry/consumer-integration.md)
for the separately blocked tenant publisher, authoritative activation, label
allowlist, authenticated query, export-policy, and isolation requirements.

## Required before enabling

1. Establish a dedicated, qualified read-only BMC credential for each approved
   Device through the account-operation authority contract. Do not copy discovery
   Administrator credentials or create accounts to make this overlay work.
   Metadata absence is not proof that no such account exists outside this namespace.
2. Resolve Device UID, site, system/chassis paths, BMC endpoint and public-key pin
   from authenticated inventory. The gateway forward mapping needs independent
   validation; a TCP port or opaque target ID is not physical ownership proof.
   Provision `fleet-hardware-telemetry-config` outside Git with `config.json`
   matching the collector contract. Set `read_only_qualified` only after actual
   qualification. The Secret is mounted read-only with mode 0440 and group 65532;
   no Kubernetes API token or Secret-reader RBAC is granted to the collector.
3. Build and test `build/hardware-telemetry.Dockerfile`, publish the actual image,
   then pin the reviewed `repository@sha256:<digest>` in an environment overlay.
   Preserve its source commit, upstream pin, patch/test evidence and provenance.
   No digest is supplied here because no image has been published or verified.
4. Add a separately owned infra Flux reconciliation for this overlay. Do not
   silently adopt the manually managed gateway or put a collector sidecar into
   it. Review NetworkPolicy enforcement, DNS destination labels (including any
   NodeLocal DNS), Service translation, and forward reachability in the actual
   CNI before enabling. Preserve existing discovery and site-worker access.
5. Copy `operator-scrape.yaml.example` into that reviewed environment overlay,
   substitute authenticated physical labels and exactly configured opaque IDs,
   and add one endpoint per target. Keep tenant/project labels absent. The
   sample is intentionally excluded from the kustomization. Set replicas to
   exactly one only after these gates. `/healthz` reports process health, not
   successful BMC collection, full coverage, or allocation readiness.
6. Verify admitted target configuration, successful current samples, missing-value
   behavior, collection diagnostics and operator-store ingestion before declaring
   operator telemetry available. The family allowlist excludes power, PSU,
   inventory, firmware and other unqualified upstream families. This is not a
   tenant label sanitizer; raw hardware series must remain operator-only.

Configuration is loaded once. Rotate/remove targets by replacing the externally
managed Secret and rolling the single collector with Recreate so no old replica
keeps the removed credential. Coordinate immutable target snapshots and scrape
labels; never relabel an old target ID to a different Device. Authentication
failure blocks the target until restart; do not automate repeated restarts to
bypass lockout protection. Disabling means removing only this scrape and setting
this Deployment to zero, not disabling the shared agent, gateway, or other users.
Retained operator history is not removed by stopping collection.

## Reviewer identity evidence

Evan Vetere maps to GitHub `ecv`: Fleet PR 228 is authored by `ecv`, with head
`bee02d738bc0014b840ff528e18eb9be0b564908`; that local commit identifies Evan
Vetere (`ecv@datum.net`). The reviewed PR's approval is by `kevwilliams`, not
Evan. This establishes author identity, not a telemetry review or approval.
