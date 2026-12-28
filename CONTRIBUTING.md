# Contributing

Thanks for helping out. Please open an issue before starting large changes.

## Setup

* Go (the version in `go.mod`) and Docker. Tests start MongoDB as a replica set
  with testcontainers, so Docker must be running. `TEST_MONGO_URI` points them at
  an existing replica set instead.

## Checks

CI runs these on every pull request; run them before opening one.

```sh
gofmt -l .          # must print nothing
go vet ./...
golangci-lint run   # v2.16.0, staticcheck is enabled in .golangci.yml
go test -race -count=1 ./...
npx @redocly/cli lint api/openapi.yaml
```

CI also builds the container image. When you change the Go version in `go.mod`,
update `GO_VERSION` in the `Dockerfile` too.

## API contract

* `api/openapi.yaml` is the contract. Change it in the same pull request as the
  behaviour: every endpoint, field, status code and error code.
* Test endpoints through `internal/testutil/apitest`, which validates requests
  and responses against the contract. A test fails when routes and operations do
  not match, or an operation is never called.

## Design rules

* Handlers check scopes through `internal/authz`, never role names. Each role is
  defined once, in its role table; roles only add up.
* Versioned resources take `If-Match`, and updates and deletes put the version in
  the write filter.
* There is no anonymous access. `GET /me` is the only endpoint that serves a
  signed-in caller without an allowed role.
* Documents store people as the token's `sub` only. Responses build names from
  the user snapshots, with one read per response.
* A write that depends on what is stored carries that condition in the write
  itself or runs in `store.RunTx`; several instances run at once, so never rely
  on read-then-write or an in-memory cache.
* `RunTx` runs its callback again on a write conflict, so the callback must read
  everything it depends on.

## Gotchas

* A user snapshot is replaced only by a newer token. A test that signs in twice
  and expects a change needs a later `iat`; `iat` has a resolution of one second.

## Repository rules

* Code, comments and repository documentation are in English.
* Do not add organization-specific hostnames, accounts or internal URLs to the repo.
* Workflows use `actions/*` by version tag and pin every other action to a commit
  SHA with the version in a comment.
* Releases are cut by publishing a GitHub Release that creates a `vX.Y.Z` tag
  (`vX.Y.Z-rc.N` for pre-releases). Breaking changes and upgrade notes go in the
  release description; there is no CHANGELOG file.
