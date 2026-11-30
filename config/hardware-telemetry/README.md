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

## Integration prerequisites

The existing operator scraper can collect explicitly configured targets and
remote-write to the shared operator metrics route. Preserve existing consumers,
selectors, credentials and destinations. The separate resource-metrics route
requires an explicit family allowlist and verified tenant authorization; an
operator-authenticated endpoint does not establish a customer query path.

Resolve actual cluster, Secret, gateway, inventory and GitOps identifiers from
restricted operational records at deployment time. The checked-in manifests are
inert templates, not an inventory of the live environment. Verify their selectors,
forward ports, DNS rules and ownership before enabling them. Do not silently adopt
an independently managed gateway or assume a local checkout matches live state.
No dedicated read-only account or authoritative tenant binding is established by
these templates. See [consumer integration](../../docs/enhancements/hardware-telemetry/consumer-integration.md)
for the remaining runtime and authorization gates.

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
