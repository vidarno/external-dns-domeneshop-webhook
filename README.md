# Domeneshop Webhook for external-dns

ExternalDNS is a Kubernetes add-on for automatically managing Domain Name System (DNS) records for Kubernetes services by using different DNS providers. By default, Kubernetes manages DNS records internally, but ExternalDNS takes this functionality a step further by delegating the management of DNS records to an external DNS provider such as Domeneshop. Therefore, the Domeneshop webhook allows to manage your Domeneshop domains inside your kubernetes cluster with ExternalDNS.

To use ExternalDNS with Domeneshop, you need to create a token and a secret for the account managing your domains. See the Domeneshop API documentation for details - https://api.domeneshop.no/docs/


## Compatibility

| Webhook version | external-dns | Helm chart |
|---|---|---|
| 0.3.x (current) | v0.24.0 | official chart 1.24.0 |
| 0.2.x | v0.24.0 | official chart 1.24.0 |
| 0.1.x | v0.14.0 | Bitnami |

Upgrading from external-dns v0.21 or older? Read [Upgrading to external-dns v0.24](#upgrading-to-external-dns-v024) first.

## Features

| Feature | Supported |
|---|---|
| Create, update and delete records | Yes |
| Record types A, AAAA, CNAME, TXT | Yes (live-tested with A, CNAME and TXT) |
| MX | Yes (targets are `"<priority> <host>"`, e.g. `10 mx.example.com`; several MX targets per name work; live-tested against the Domeneshop API) |
| SRV, CAA and other types | No (existing records are read, but not managed) |
| Several targets per name | Yes |
| Apex (root) records | Yes |
| Several domains on one Domeneshop account | Yes (the longest matching domain is used) |
| TXT ownership registry | Yes |
| Limit which domains are managed | Via external-dns `domainFilters` (the webhook itself covers every domain on the account) |
| TTL | Yes (values of 1-59 seconds become 60, the Domeneshop minimum; unset defaults to 3600) |
| Image platform | linux/amd64 |

# Kubernetes Deployment

kubectl create secret generic external-dns-domeneshop-webhook \
  --from-literal=TOKEN=value1 \
  --from-literal=SECRET=value2

Install external-dns with the official chart (https://kubernetes-sigs.github.io/external-dns/) and use the values-file to configure domeneshop-webhook as the webhook provider. Edit `txtOwnerId` (unique per cluster) and preferably set `domainFilters` first:

helm repo add external-dns https://kubernetes-sigs.github.io/external-dns/

helm install external-dns external-dns/external-dns -f external-dns-domeneshop-webhook-values.yaml

If you want external-dns to also allow deletion of records add --set policy=sync (see the upgrade section below before doing this):

helm upgrade external-dns external-dns/external-dns -f external-dns-domeneshop-webhook-values.yaml --set policy=sync


# Logging

The webhook logs structured lines to stderr. Two environment variables on the webhook container control it:

| Variable | Values | Default |
|---|---|---|
| `LOG_LEVEL` | `debug`, `info`, `warn`, `error` | `info` |
| `LOG_FORMAT` | `text`, `json` | `text` |

Every request from external-dns gets a `request_id` (an incoming `X-Request-Id` header is reused), and all lines logged while handling it carry `request_id`, `method` and `path`, so one sync can be followed end to end. At `info` you see one line per request plus one per record created, updated or deleted. `debug` adds adjusted TTLs and unchanged records. The health endpoint on port 8080 is not logged. An invalid value makes the webhook exit at startup. API credentials are never logged.

# API usage and domain cache

Domeneshop invalidates API tokens and blocks IPs that call its API too often. The webhook therefore caches the list of your domains and reuses it for `DOMAIN_CACHE_TTL` (default `3600`, i.e. one hour) instead of fetching it for every lookup. Set it as whole seconds (`600`) or a duration (`30m`). `0` turns the cache off and is not recommended: the domain list is then fetched many times per sync. If the list cannot be refreshed, the last known list is used and a warning is logged.

The consequence is that a domain you add to the Domeneshop account is not seen by the webhook until the cache expires or the webhook restarts. Records themselves are always read live on each sync.

# Timeouts

The webhook never waits forever on a stalled connection. These variables take whole seconds (`45`) or a duration (`45s`, `2m`); `0` removes the limit and logs a warning. An invalid value makes the webhook exit at startup.

| Variable | Applies to | Default |
|---|---|---|
| `API_TIMEOUT` | Each request from the webhook to the Domeneshop API | `30s` |
| `READ_TIMEOUT` | Reading a request from external-dns (webhook and health servers) | `30s` |
| `WRITE_TIMEOUT` | Writing the response, i.e. the longest a request such as a large `ApplyChanges` may take | `5m` |

Applying changes makes several sequential API calls per record, so keep `WRITE_TIMEOUT` well above what your largest sync needs. Requests to the API are tied to the request from external-dns, so if external-dns gives up and disconnects, calls still in flight to Domeneshop are cancelled. Note that the names match the `cloudless-no` webhook, but this webhook reads seconds or durations, not milliseconds.

# Dry run

Set `DRY_RUN=true` on the webhook container to make it log every record it would create, update or delete (`dry run: would create record ...`) without changing anything at Domeneshop. Reading records still works. This is separate from external-dns's own `--dry-run` flag: use the webhook setting to see exactly which Domeneshop changes a sync would make while external-dns runs normally. external-dns will keep asking for the same changes on every sync until you turn dry run off. Accepts `true` or `false`; anything else makes the webhook exit at startup. The webhook logs a warning at startup when dry run is on.

# Upgrading to external-dns v0.24

This version is tested with external-dns v0.24.0. Upgrading from v0.21 or older crosses breaking changes in external-dns itself (v0.22 and v0.23 release notes):

1. **Annotation prefix.** The default prefix is now `external-dns.kubernetes.io/`; the old `external-dns.alpha.kubernetes.io/` is no longer read. Resources that only have old-prefix annotations stop producing records. With `policy=sync` external-dns then **deletes the records it owns for them**; with `upsert-only` they are left unmaintained. The values file enables `enable-legacy-annotation-prefix` so both prefixes work during migration. Migrate the annotations, then remove the flag (upstream will remove it).
2. **`--policy` has no default.** Set it explicitly. Use `upsert-only` for the first rollout and move to `sync` only when the sync log shows no unexpected deletions.
3. **Owner id.** external-dns only changes records whose TXT ownership record has its own `txt-owner-id`. Give each cluster that shares a domain a unique `txtOwnerId`. Clusters sharing the default id (`default`) treat each other's records as their own, and with `sync` can delete them. Changing the id later orphans existing records.
4. **TXT format.** The ownership TXT record format changed between v0.14 and v0.24. v0.24 still reads the old format, but watch the first sync in a test cluster.

Suggested rollout per cluster: set `policy=upsert-only`, a unique `txtOwnerId` and the legacy-prefix flag, upgrade, check the external-dns log for unexpected "Desired change" lines, migrate annotations, remove the legacy flag, and only then consider `sync`.

# Domeneshop API

The Domeneshop API client is based on cert-manager-webhook-domeneshop made by Domeneshop, but extended with helper-functions and support for records other than TXT-records.

Domeneshop enforces the RFCs (RFC 1034 section 3.6.2, RFC 1912 section 2.4), it not permissible for a CNAME record to co-exist with any other records, even TXT records. Using --txt-prefix might be a workaround (https://github.com/kubernetes-sigs/external-dns/issues/262)

# Design

main.go - Base application, starting webserver and adding routes

pkg/webhook/webhook.go - Routes for webserver, uses provider-package to talk to Domeneshop API via domeneshop client-package

internal/client/domeneshop.go - client for Domeneshop API

internal/provider/domeneshop.go - Functions that use Domeneshop API for calls from the webserver-routes

# Local test in kind

`dev/kind-test.sh` builds the image from the current checkout, loads it into a local kind cluster and installs the official external-dns chart with the webhook as sidecar, against the real Domeneshop API.

Requires docker or podman, kind, kubectl, helm and jq.

    cp dev/secret.env.example dev/secret.env   # gitignored; fill in TOKEN, SECRET and a test DOMAIN
    chmod 600 dev/secret.env
    dev/kind-test.sh all                       # or: up, create, check, delete, logs, down

Only records named `ed-kind-test.<DOMAIN>` (plus their TXT ownership records) are created and deleted. external-dns runs with `policy=sync`, restricted by `--domain-filter=<DOMAIN>` and TXT owner id `kind-test`, so use a domain where that is acceptable.

# Development

While developing the webhook, point external-dns to the Docker gateway IP-address on the host ( 172.17.0.1 )

Install external-dns via Helm: 

  helm upgrade --install external-dns external-dns/external-dns -f external-dns-domeneshop-webhook-values.yaml

Edit deployment to pass these args to use a locally-running webhook:

- --provider=webhook
- --webhook-provider-url=http://172.17.0.1:8888

Might be useful:

webhook-provider-read-timeout

webhook-provider-write-timeout

Webhook documentation: https://github.com/kubernetes-sigs/external-dns/blob/master/docs/tutorials/webhook-provider.md

Domeneshop API documentation: https://api.domeneshop.no/docs/

Domeneshop cert-manager webhook: https://github.com/domeneshop/cert-manager-webhook-domeneshop