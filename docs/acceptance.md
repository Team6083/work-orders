# Acceptance mapping

Maps each behaviour of the service to the automated tests that cover it.

Run: `go test -race -count=1 ./...` (needs Docker; MongoDB is started with testcontainers).
Tokens come from an in-process OIDC issuer (`internal/testutil/oidc.go`), and every
request and response of the API tests is validated against `api/openapi.yaml`.

## Sign-in and `/me`

| Behaviour | Tests (file) |
| --- | --- |
| No token, an expired token, a token issued in the future or a bad token is 401 | `TestMe` (`internal/api/me_test.go`), `TestRejections`, `TestAuthenticateHeader` (`internal/auth/verifier_test.go`) |
| `/me` of a user and of a server admin | `TestMe` |
| A caller without an `ALLOWED_ROLES` role gets 200 from `/me` with `allowed` false and is not stored; the failure carries the identity and maps to 403 `missing_role` | `TestMe`, `TestRoles`, `TestMissingRoleCarriesPrincipal` (`verifier_test.go`) |
| A service account is named after its client and has no profile | `TestServiceAccountNaming` (`verifier_test.go`) |
| Signing keys are fetched lazily, rotated keys are picked up, and cached keys keep working while the identity provider is down (503 without any) | `TestUnknownKidRefetchAndRotation`, `TestIdPDownWithCache`, `TestIdPDownWithoutCache` (`verifier_test.go`) |

## User snapshots

| Behaviour | Tests (file) |
| --- | --- |
| A token that is not newer does not overwrite a snapshot; a newer one advances `tokenIat` even with the same content | `TestOlderTokenDoesNotOverwrite`, `TestSameContentAdvancesTokenIat` (`internal/auth/users_test.go`) |
| Concurrent requests at several instances end with the newest token | `TestConcurrentTouchKeepsNewest` |
| A snapshot with a null `tokenIat` is replaced; a token without `iat` only creates a missing one | `TestNullTokenIatIsReplaced`, `TestTokenWithoutIatOnlyCreates` |
| Name claims are kept as the profile, without empty ones | `TestNameProfileFromToken` |
| A failed snapshot write does not fail the request | `TestFailedSnapshotWriteDoesNotFailRequest` |
| Search by the start of the email or a name | `TestUsersSearch` |
| People in responses are built from snapshots; an unknown or unreadable one is named by its id | `TestActorsFromSnapshots` (`internal/api/actors_test.go`) |

## Workshops, roles and bindings

| Behaviour | Tests (file) |
| --- | --- |
| A new install has one default workshop `main`; concurrent and repeated creation leave exactly one and change nothing | `TestEnsureDefaultWorkshop` (`internal/store/store_test.go`) |
| Without a binding a caller holds view and create; a server admin holds everything | `TestListWorkshops` (`internal/api/workshops_test.go`), `TestGrantsPerWorkshop` (`internal/authz/authz_test.go`) |
| Roles from several bindings add up, in `/workshops` and `/me` | `TestRolesAddUp` |
| Matching by user, realm role, client role and group; a parent group covers its subgroups but not longer names; groups without `/` match by equality only | `TestSubjectsThroughTheAPI`, `TestSubjectMatching` (`authz_test.go`) |
| `GET /roles` lists what each role really grants; unknown role keys grant nothing | `TestRoleList`, `TestUnknownRoleKeyGrantsNothing` |
| A role on one workshop grants nothing on another, and its resources are 404 there | `TestRolesStayOnTheirWorkshop` |
| 401 without a token and 403 `missing_role` without an allowed role, whatever the bindings say | `TestWhoMayCall` |
| Creating, changing and deleting bindings, with `If-Match`, paging, names that follow renames and audit records | `TestBindingLifecycle` (`internal/api/bindings_test.go`) |
| Invalid subjects and role lists are 400; a user who never signed in is `not_found` | `TestBindingValidation` |
| Bindings need `workshop:manage_members` | `TestBindingPermissions` |
| Of two changes with the same `ETag` one wins | `TestConcurrentBindingPatch` |

## Processes and users

| Behaviour | Tests (file) |
| --- | --- |
| A new install has no process; create, sort, rename, retire, reactivate, names unique ignoring case, no-op and `If-Match` | `TestProcessLifecycle` (`internal/api/processes_test.go`) |
| Field limits | `TestProcessValidation` |
| Changes need `workshop:manage_settings`; an unknown workshop is 404 first | `TestProcessPermissions` |
| User search needs `work_orders:manage` or `workshop:manage_members` | `TestSearchUsers` (`internal/api/users_test.go`), `TestUsersSearch` (`internal/auth/users_test.go`) |

## Service

| Behaviour | Tests (file) |
| --- | --- |
| Configuration problems are reported together, the process exits 1, and passwords are masked | `TestAllErrorsCollected`, `TestMaskedAttrs` (`internal/config/config_test.go`), `TestInvalidConfigExitsOneNamingEveryProblem` (`cmd/work-orders/main_test.go`) |
| Routes and OpenAPI operations match one to one | `TestOpenAPIMatchesRoutes` (`internal/api/contract_test.go`) |
| Health, readiness, metrics and graceful shutdown | `internal/ops/ops_test.go` |
| Error envelope, request ids, CORS | `internal/httpx/httpx_test.go` |
