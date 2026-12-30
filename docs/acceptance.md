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

## Submitting orders

| Behaviour | Tests (file) |
| --- | --- |
| One submission creates one order with one work order per item, in the order sent; the history names the service account and, as `onBehalfOf`, the requester | `TestIntake` (`internal/api/intake_test.go`) |
| A repeated `requestId` returns the order and writes nothing, also when names, part data or the order of the items changed, or the chosen process was retired since; a changed title or quantity is 409 `request_conflict` | `TestIntake` |
| Ten identical requests at once create one order | `TestIntakeConcurrentDuplicates` |
| Only a service account with a role of `INTAKE_ROLES` may submit; all field errors are reported and nothing is written; bad references are refused; ordering by hand with a `requester` is 403 | `TestIntakeRejects`, `TestIntakeWithoutRoles` |
| A requester who is unknown gets a snapshot, an existing one is not overwritten | `TestIntakeRequesterSnapshot` |
| Anyone allowed can order by hand; several processes per order; progress follows the work orders | `TestManualOrder` (`internal/api/orders_test.go`) |
| Field limits, fields only a manager may set, unknown workshop and process, retired process, no parts catalog | `TestManualOrderValidation` |
| Concurrent orders get distinct numbers without gaps | `TestConcurrentOrdersGetDistinctNumbers`, `TestReserveNumbers` (`internal/store/orders_test.go`), `TestRunTxRetryingOutlastsConflicts` |
| Order list filters and paging, open orders included | `TestListOrders` |
| Renaming an order: permission, `If-Match`, no-op, audit record | `TestUpdateOrder` |

## Work orders

| Behaviour | Tests (file) |
| --- | --- |
| Every action in every state by requester, manager, maker and others | `TestStatesAndPermissions` (`internal/api/workorders_test.go`) |
| Return, change, resubmit, accept what was read, start, cancel; reasons; history content and paging; audit records | `TestWorkOrderLifecycle` |
| Who may change which field when; no-op; stock text and keys; retired processes | `TestPatchWorkOrder` |
| List filters, sorting by number and due date, paging, cursors | `TestListWorkOrders` |
| Overdue changes at midnight in `TIMEZONE`; finished work is never overdue | `TestOverdueFollowsTheTimeZone` |
| A field sent with its current value is no change in any state; the state is checked before a new process or stock part | `TestPatchOnlyRealChanges` |
| Count formulas and stock keys | `TestComputeCounts`, `TestStockKey` (`internal/store/orders_test.go`) |

## Records, completion and totals

| Behaviour | Tests (file) |
| --- | --- |
| From intake to automatic completion, with the counts of every step; voiding resumes the work; record list and single record; history with automatic changes | `TestRecordsFromIntakeToCompletion` (`internal/api/records_test.go`) |
| Parts awaiting inspection hold back completion; completion after a void; surplus production | `TestCompletionFollowsTheRecords` |
| The first production record starts accepted work; outsourced work and work without a process are refused | `TestFirstProductionRecord` |
| Field limits, fields of the other kind, order of checks | `TestRecordValidation` |
| Who may report and void; a reporter without the role; records of another work order | `TestRecordPermissions` |
| `If-Match` and reason of a void; repeated void; cancelled work; audit record | `TestVoidRecord` |
| Closing short and reopening, their refusals and audit records | `TestCloseShortAndReopen` |
| Fifty inspections at once never overdraw the parts awaiting inspection; production reported at once all counts | `TestConcurrentInspections`, `TestConcurrentProduction` |
| Totals per item and revision; manual orders excluded; finished, cancelled and unfinished work | `TestWorkOrderTotals` |

## Outsource jobs

| Behaviour | Tests (file) |
| --- | --- |
| Creating a job with and without work orders: defaults, field limits, history and audit record | `TestOutsourceJobCreate` (`internal/api/outsource_jobs_test.go`) |
| Changing vendor, expected date, assignee and note; no-op; what cannot change once confirmed or over | `TestOutsourceJobPatch` |
| Adding and removing work orders, their refusals and history | `TestOutsourceJobMembers` |
| Who may do what, the assignee without `work_orders:manage` included | `TestOutsourceJobPermissions` |
| Job list filters, sort orders, paging and progress; a job is overdue from midnight in `TIMEZONE` until everything is received | `TestListOutsourceJobs`, `TestOutsourceJobOverdue` |
| Changing, returning and cancelling work orders that are in a job | `TestOutsourceWorkOrderActions` |
| Work order list filters by job and stage, and the job shown on a work order | `TestOutsourceWorkOrderFilters` |
| From a draft to a closed job | `TestOutsourceFromDraftToClosed` (`internal/api/outsource_flow_test.go`) |
| Every stage that can be set, stage times and the refused moves | `TestOutsourceEveryStage`, `TestOutsourceStageRules` |
| Confirming needs work orders with a process, and starts them | `TestOutsourceConfirmChecks` |
| Going back before confirmation takes the start back; refused once parts were recorded | `TestOutsourceRevert` |
| Receiving parts, all or nothing, and rework after inspection | `TestOutsourceReceiveAndRework`, `TestOutsourceReceiveRefusals` |
| Voiding a record moves the stage back | `TestOutsourceVoidMovesStage` |
| Cancelling a job releases its unfinished work orders | `TestOutsourceCancel` |
| Receiving at once counts everything and leaves the stage consistent | `TestOutsourceConcurrentReceive` |

## Batch changes

| Behaviour | Tests (file) |
| --- | --- |
| Setting the same values on several work orders: one history entry each, no audit record, the answer in request order | `TestBatchUpdateAssigns` (`internal/api/batch_test.go`) |
| A work order that already has the values is not written and keeps its version | `TestBatchUpdateLeavesUnchangedWork` |
| Accepting several work orders, with and without values to set; one audit record each | `TestBatchAccept` |
| One stale version or one finished work order stops the whole batch | `TestBatchAllOrNothing` |
| Every problem item is listed, and the answer is the strongest of the problems | `TestBatchProblemPrecedence` |
| Item count, ids, the fields that can be set and their values | `TestBatchValidation` |
| `work_orders:manage` in the workshop of every work order | `TestBatchPermissions` |
| A retired process can be kept but not newly chosen | `TestBatchProcesses` |
| Choosing a stock part without a parts catalog writes nothing | `TestBatchWithoutCatalog` |
| Of two batches on the same work orders exactly one is written | `TestConcurrentBatches` |

## Scheduling

| Behaviour | Tests (file) |
| --- | --- |
| `sort=urgent`: overdue work first, then priority, due date and number; only unfinished work without `status`; pages without gaps or repeats | `TestUrgentSort` (`internal/api/scheduling_test.go`) |
| Pages of an urgent list keep the date of the first page; unusable cursors are 400 | `TestUrgentSortKeepsItsDate`, `TestUrgentCursorIsChecked` |
| Groups by process and stock: spellings of one stock, listing a group, `none`, default and given statuses, order | `TestWorkOrderGroups`, `TestWorkOrderGroupOrder` |
| Workload follows assignment, completion and cancelling; unassigned work | `TestAssigneeWorkload` |
| Stock text suggestions: normalised prefix, special characters, newest spelling, order, limit, catalog parts left out | `TestStockSpecs`, `TestStockSpecsLimit` |

## Stock parts

| Behaviour | Tests (file) |
| --- | --- |
| A chosen part gives `stockSpec` its name and keeps it when partbook changes; other text replaces it, the same text changes nothing; the current part is not read again; each part of a submission is read once; a repeated intake reads none | `TestChooseStockPart` (`internal/api/stock_test.go`) |
| Unknown is 400 `not_found`, inactive 409 `stock_unavailable`, both id and text 400, and nothing is written | `TestStockPartRefused` |
| While partbook fails or is slow, searching and choosing are 503 or 504 and other work goes on; no secret or upstream text is passed on or logged | `TestStockPartsWhilePartbookFails` |
| Search, paging, cursors, query limits and the category setting | `TestListStockParts`, `TestStockCategory`, `TestSearch` (`internal/partbook/client_test.go`) |
| Without `PARTBOOK_BASE_URL` the service starts, `stockPartsEnabled` is false and choosing is 503 | `TestStockPartsSwitch`, `TestPartbookSettings` (`internal/config/config_test.go`) |
| One time limit for a whole call, one token for concurrent calls, a 401 drops it, lookups stop at the first failure, no redirects | `TestTimeoutIsForTheWholeCall`, `TestSilentTokenEndpointIsATimeout`, `TestConcurrentCallsShareOneToken`, `TestToken`, `TestFailureCancelsTheOtherLookups`, `TestRedirectsAreNotFollowed`, `TestErrors` (`client_test.go`) |

## Service

| Behaviour | Tests (file) |
| --- | --- |
| `INTAKE_ROLES` and `TIMEZONE` defaults and refusals | `TestIntakeRolesAndTimezone` (`internal/config/config_test.go`) |
| Configuration problems are reported together, the process exits 1, and passwords are masked | `TestAllErrorsCollected`, `TestMaskedAttrs` (`internal/config/config_test.go`), `TestInvalidConfigExitsOneNamingEveryProblem` (`cmd/work-orders/main_test.go`) |
| Routes and OpenAPI operations match one to one | `TestOpenAPIMatchesRoutes` (`internal/api/contract_test.go`) |
| Health, readiness, metrics and graceful shutdown | `internal/ops/ops_test.go` |
| Error envelope, request ids, CORS | `internal/httpx/httpx_test.go` |
