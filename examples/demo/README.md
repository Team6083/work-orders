# Local demo

MongoDB, Keycloak with a ready-made `demo` realm and work-orders built from this
repository. Needs Docker with Compose; the script also needs `curl` (7.84 or
newer) and `jq`.

**All credentials here are public, for local use only.** Ports are bound to
127.0.0.1; do not expose this stack or copy `realm.json` to a real server.

Run from the repository root.

## Start

```sh
docker compose -f examples/demo/docker-compose.yml up --build --wait
```

Ports 8080 (API, under `/api/v1`), 9090 (ops) and 8081 (Keycloak) must be free.
To use others, export `API_PORT`, `OPS_PORT` or `KEYCLOAK_PORT` before running
Compose and the script. `KEYCLOAK_PORT` cannot be 8080, 9000 or 9090.

## Run the demo

```sh
examples/demo/demo.sh
```

It takes an order from submission through production and inspection, returns and
resubmits an item, submits an order as another system and prints the history.
It can be run again; each run adds new orders.

## Sign-ins

| User | Password | Role in the demo |
| --- | --- | --- |
| `admin` | `admin` | server admin (realm role `work-orders-admin`) |
| `manager` | `manager` | bound to `production_manager` by the script |
| `maker` | `maker` | in group `/makers`, bound to `maker` by the script |
| `inspector` | `inspector` | bound to `inspector` by the script |
| `designer` | `designer` | no binding; creates orders |

The service account `demo-intake` (secret `demo-intake-secret`) has the role
`work-orders-api:intake`. The Keycloak admin console at <http://localhost:8081>
uses `admin` / `admin`.

The client `demo-cli` allows the password grant only to keep this demo scriptable.
Real clients are set up as in [docs/keycloak.md](../../docs/keycloak.md).

## A token by hand

```sh
TOKEN=$(curl -s http://localhost:8081/realms/demo/protocol/openid-connect/token \
  -d grant_type=password -d client_id=demo-cli -d username=admin -d password=admin | jq -r .access_token)
curl -s -H "Authorization: Bearer $TOKEN" http://localhost:8080/api/v1/me
```

## Stop

```sh
docker compose -f examples/demo/docker-compose.yml down      # keeps the MongoDB data
docker compose -f examples/demo/docker-compose.yml down -v   # deletes it
```

`down` also discards Keycloak's data, so `realm.json` is imported afresh on the
next start. User ids are fixed in that file and stay the same.
