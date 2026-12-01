# Authenticated qualified scrape listener

The [collector overlay](../../../third_party/idrac_exporter/README.md) implements
an optional, separate HTTPS listener for stock OpenTelemetry Prometheus receivers.
This is a synthetic-tested transport contract, not a staging deployment or live
hardware qualification. The existing `-listen` HTTP endpoint serves operator
`/scrape` and process `/healthz` only; `/scrape/qualified` is never registered there.
Keep raw diagnostics restricted to the operator network.

When `qualified` targets are configured, the source JSON must also contain:

```json
{
  "qualified_listener": {
    "listen": "0.0.0.0:9349",
    "certificate_file": "/run/fleet/source-server.pem",
    "key_file": "/run/fleet/source-server-key.pem",
    "client_ca_file": "/run/fleet/collector-ca.pem",
    "client_uri_san": "spiffe://telemetry.example/collector/staging"
  }
}
```

These are synthetic paths and identity. Configure both the listener and qualified
targets together or omit both. The listener accepts TLS 1.2 or newer and requires a
client certificate validated against the explicit client CA bundle. The client
leaf must have exactly one URI SAN equal to `client_uri_san`; common names and DNS
names do not authorize a caller. The identity authorizes scraping all configured
qualified targets on this listener; separate instances are required for distinct
target authorization sets. TLS session resumption is disabled. There is no static
bearer credential or plaintext qualified fallback.
Verified client-chain validity times are checked again on every request and
before sensor output, so an existing keep-alive connection cannot retain access
after its accepted certificate chain expires. These checks do not implement an
online certificate revocation service.

The stock Prometheus receiver uses `scheme: https` and `tls_config` with `ca_file`
for the source server trust, `cert_file` and `key_file` for its collector client
identity, and `server_name` matching the source server certificate. It must verify
the server certificate; never configure `insecure_skip_verify`. Continue sending
exact `target` and `revision` parameters and honoring source sample timestamps.
PKI issuance, file delivery, server DNS identity, firewall restrictions, and
collector scheduling remain deployment-owner responsibilities.

TLS certificate, key, and client CA files join the existing protected-input guard
alongside the source JSON, generation marker, qualification, inventory credentials
and trust. They must be restricted regular files (no group write/execute or other
permissions, at most 2 MiB). Changes detected before, during, or after a scrape
permanently close qualified publishing for that process, including requests on an
already authenticated keep-alive connection. Restoring bytes does not reopen it.
Rotation requires reviewed replacement inputs and an explicit process restart;
there is no file watcher or automatic reload. Authentication rejection occurs
before inventory or hardware access. Errors expose fixed messages, and server
handshake logging is suppressed so certificate identities and configuration data
are not logged.

The HTTPS `/healthz` requires the same client identity and returns 503 on existing
connections after a protected-input latch closes, without querying inventory or
hardware. New TLS handshakes fail once the latch closes. A 200 only
means the protected inputs remain unchanged: it does not certify fresh authority,
bundle validity, hardware readiness, or the success of the next scrape. Raw HTTP
`/healthz` remains a separate process signal and raw collection remains available.

Raw and qualified requests share a target collector and intentionally reject
overlap rather than queue it. A competing qualified request returns 503; an
operator collection cannot return sensor samples while qualified collection owns
the target. Offset operator and receiver schedules and leave room for the whole
scrape deadline. Cancellation still reaches inventory and BMC HTTP requests, and
cancelled or partially verified batches never emit qualified metrics. No health
response or overlap rejection clears the qualification latch.

Validate using the pinned-module build helper described in the collector overlay.
Tests use synthetic HTTPS inventory and hardware servers and ephemeral test PKI;
they cover missing, untrusted, and wrong-identity clients, authorized scraping,
raw-listener isolation, in-flight protected TLS changes, persistent latching,
keep-alive health, cancellation, and overlap. No live BMC access is needed.
Certificate expiry coverage injects an expired certificate into the handler's
accepted TLS state before a request or during collection; it is not a timed
network keep-alive expiry experiment. Intermediate-chain expiry is enforced by
the same validity check but has no separate end-to-end fixture yet.
