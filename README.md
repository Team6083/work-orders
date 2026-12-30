# work-orders

A Go API for manufacturing work orders, backed by MongoDB and Keycloak.

This repository contains only the API. The frontend lives in a separate repository.

People enter orders by hand and other systems submit them. A shop accepts or
returns each work order, records production and inspection, and the work order
completes by itself once enough parts have passed. Roles are bound to Keycloak
groups, realm roles, client roles or users. Accepted work can be grouped into
outsource jobs for a vendor, followed from the first drawing to the parts
received. Stock can be described in text or, when a partbook service is
configured, chosen from its parts.

## Try it locally

No Keycloak realm needed: the demo brings its own, with public credentials for
local use only.

```sh
docker compose -f examples/demo/docker-compose.yml up --build --wait
examples/demo/demo.sh   # needs curl and jq
```

See [examples/demo/README.md](examples/demo/README.md).

## Quick start

Requirements: Go (version in `go.mod`), Docker, and a Keycloak realm (see
[docs/keycloak.md](docs/keycloak.md)).

Run the service and a single-node MongoDB replica set with Docker Compose:

```sh
cd examples
OIDC_ISSUER=https://keycloak.example.com/realms/example \
ADMIN_ROLES=work-orders-admin \
  docker compose up --build
```

MongoDB is not published to the host; use `docker compose exec mongo mongosh`.
Put local changes, such as publishing a port, in
`examples/docker-compose.override.yml`: it is git-ignored and docker compose
merges it in automatically.

The API listens on `:8080` (`/api/v1`); `/healthz`, `/readyz` and `/metrics` are on
`:9090`.

To run from source against your own MongoDB replica set:

```sh
cp .env.example .env   # edit, then export the variables
go run ./cmd/work-orders
```

## Development

```sh
gofmt -l .
go vet ./...
go test -race ./...   # needs Docker: tests start MongoDB with testcontainers
```

Every request and response made through `internal/testutil/apitest` is validated
against `api/openapi.yaml`. `internal/api/contract_test.go` additionally fails when a
route and an OpenAPI operation do not match one to one, and the `internal/api` test
run fails when a documented operation was never called with a documented status
code (skipped with `-run` or `-short`). `docs/acceptance.md` maps behaviours to
tests.

## Documentation

* [docs/configuration.md](docs/configuration.md): environment variables.
* [docs/keycloak.md](docs/keycloak.md): Keycloak clients, mappers and roles.
* [api/openapi.yaml](api/openapi.yaml): the API contract (OpenAPI 3.1).
* [CONTRIBUTING.md](CONTRIBUTING.md), [SECURITY.md](SECURITY.md).

## License

Apache-2.0. See [LICENSE](LICENSE).
