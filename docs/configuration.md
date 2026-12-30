# Configuration

work-orders is configured only through environment variables. An empty value is
treated as unset. At startup every setting is validated, all problems are printed
together to stderr, and the process exits with status 1. On success one `starting`
log line prints the effective configuration; passwords in `MONGO_URI` are masked.
`.env.example` lists every variable with example values.

Formats:

* **Duration**: Go syntax (`30s`, `5m`, `1h30m`) plus a `d` unit for days (`90d`).
* **List**: comma-separated; whitespace around entries is trimmed and empty entries are ignored.
* **Role list**: a list where an entry without a colon is a realm role and
  `client-id:role` is a client role. A token matches if it has any one entry.

| Variable | Default | Required | Format | Meaning |
| --- | --- | --- | --- | --- |
| `LISTEN_ADDR` | `:8080` | no | `host:port` | Address of the business API. |
| `METRICS_LISTEN_ADDR` | `:9090` | no | `host:port` or `off` | Address of the ops server (`/healthz`, `/readyz`, `/metrics`). `off` disables it. |
| `LOG_LEVEL` | `info` | no | `debug`, `info`, `warn`, `error` | Log level. Other values are rejected. |
| `SHUTDOWN_TIMEOUT` | `30s` | no | positive duration | How long in-flight requests may run after SIGTERM. |
| `MONGO_URI` | none | yes | `mongodb://` or `mongodb+srv://` URI with the database in the path | MongoDB connection string. MongoDB must run as a replica set because transactions are required. |
| `OIDC_ISSUER` | none | yes | `http(s)` URL | Issuer URL of the Keycloak realm. Discovery and JWKS are fetched lazily on the first token, so the service starts even if the identity provider is down. |
| `OIDC_AUDIENCE` | none | yes | string | Value the access token's `aud` must contain (`work-orders-api`). |
| `OIDC_CLOCK_SKEW` | `60s` | no | non-negative duration | Tolerance for `exp` and `nbf`. |
| `OIDC_GROUPS_CLAIM` | `groups` | no | claim name | Token claim holding group paths, used by role bindings on groups. The Keycloak mapper must emit full paths (for example `/example/mech`). |
| `ALLOWED_ROLES` | unset (no restriction) | no | role list | Roles that may use the service. Callers matching `ADMIN_ROLES` always pass. Others get 403 `missing_role`, except on `GET /api/v1/me`, which answers with `allowed` false. |
| `ADMIN_ROLES` | none | yes | role list with at least one entry | Server administrators: every scope on every workshop. |
| `INTAKE_ROLES` | unset (nobody) | no | role list | Roles of the service accounts that may submit orders with `POST /api/v1/intake/work-orders`, for example `work-orders-api:intake`. Unset: the service starts, logs that no system may submit orders, and the endpoint always answers 403. Neither `ADMIN_ROLES` nor role bindings grant it. |
| `TIMEZONE` | `Asia/Taipei` | no | IANA time zone name | Time zone that decides what day it is when telling whether work is overdue. An unknown name stops the start. The zone database is built into the program. |
| `PARTBOOK_BASE_URL` | unset (off) | no | `http(s)` URL | Root URL of partbook, without `/api/v1`, credentials, query or fragment. Unset: the service starts, logs that choosing stock parts is off, `stockPartsEnabled` is false, and searching or choosing a stock part is 503. |
| `PARTBOOK_TIMEOUT` | `5s` | no | positive duration | The total time one request may spend on partbook, the access token and every lookup included. It is not a limit per call. Running out is 504 `upstream_timeout`. |
| `PARTBOOK_STOCK_CATEGORY_ID` | unset (all) | no | partbook category id | The search of stock parts finds only this category and its subcategories. It does not limit which `stockPartId` may be chosen. |
| `OIDC_SERVICE_CLIENT_ID` | none | with `PARTBOOK_BASE_URL` | string | Client that reads partbook with the client credentials grant at the token endpoint of `OIDC_ISSUER`. |
| `OIDC_SERVICE_CLIENT_SECRET` | none | with `PARTBOOK_BASE_URL` | string | Its secret. Only whether it is set is logged. |
| `CORS_ALLOWED_ORIGINS` | unset (CORS off) | no | list of origins, each `https://host[:port]` style with no path | Exact-match allowed origins. Set only when the frontend is served from a different origin. |

## Notes

* The business API and the ops server are separate listeners. Do not expose the
  ops port through an ingress.
* `/readyz` checks MongoDB only, not the identity provider and not partbook.
* Responses carry `X-App-Version` and `X-App-Commit`; these come from the build
  (`-ldflags "-X main.version=... -X main.commit=..."`), not from the environment.
* Keycloak setup is described in [keycloak.md](keycloak.md).
