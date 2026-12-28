#!/usr/bin/env bash
# Walks one order through work-orders against the local demo stack in this
# directory. Needs curl (7.84 or newer) and jq. The credentials are public:
# local use only. Safe to run repeatedly; each run creates new orders.
set -euo pipefail

API=${API:-http://localhost:${API_PORT:-8080}/api/v1}
OPS=${OPS:-http://localhost:${OPS_PORT:-9090}}
ISSUER=${ISSUER:-http://localhost:${KEYCLOAK_PORT:-8081}/realms/demo}

STATUS= BODY= ETAG=

step() { printf '\n==> %s\n' "$*"; }
info() { printf '    %s\n' "$*"; }
die() { printf 'ERROR: %s\n' "$*" >&2; exit 1; }

for tool in curl jq; do
  command -v "$tool" >/dev/null || die "$tool is required"
done

# http EXPECTED CURL_ARGS...: sets STATUS, BODY and ETAG; stops with the body
# unless the status is one of the space-separated EXPECTED.
http() {
  local expected=$1 out
  shift
  out=$(curl -sS --max-time 30 -w '\n%header{etag}\n%{http_code}' "$@") ||
    die "request failed: ${*: -1} (is the stack up?)"
  STATUS=${out##*$'\n'}
  out=${out%$'\n'*}
  ETAG=${out##*$'\n'}
  BODY=${out%$'\n'*}
  if [[ " $expected " != *" $STATUS "* ]]; then
    printf 'ERROR: expected HTTP %s, got %s: %s\n%s\n' "$expected" "$STATUS" "${*: -1}" "$BODY" >&2
    exit 1
  fi
}

# api TOKEN METHOD PATH EXPECTED [JSON_BODY] [IF_MATCH]
api() {
  local args=(-X "$2" -H "Authorization: Bearer $1")
  if [[ -n ${5:-} ]]; then args+=(-H 'Content-Type: application/json' --data "$5"); fi
  if [[ -n ${6:-} ]]; then args+=(-H "If-Match: $6"); fi
  http "$4" "${args[@]}" "$API$3"
}

field() { jq -r "$1" <<<"$BODY"; }

token() {
  http 200 "$ISSUER/protocol/openid-connect/token" "$@"
  field .access_token
}

show_wo() {
  field '(.workOrder // .) | "WO-\(.no) \(.status): quantity \(.quantity), produced \(.counts.produced), passed \(.counts.passed), rework \(.counts.rework), awaiting inspection \(.counts.awaitingInspection), remaining \(.counts.remaining)"' |
    sed 's/^/    /'
}

# act TOKEN WORK_ORDER_ID METHOD SUFFIX [JSON_BODY]: a change that needs
# If-Match, using the ETag of the work order as it is now.
act() {
  api "$1" GET "/work-orders/$2" 200
  [[ -n $ETAG ]] || die "work order $2 came without an ETag"
  api "$1" "$3" "/work-orders/$2$4" 200 "${5:-}" "$ETAG"
  show_wo
}

record() { # TOKEN WORK_ORDER_ID JSON_BODY
  api "$1" POST "/work-orders/$2/records" 201 "$3"
  show_wo
}

step "Waiting for the API"
for _ in $(seq 60); do
  if curl -fsS --max-time 5 "$OPS/readyz" >/dev/null 2>&1; then break; fi
  sleep 2
done
http 200 "$OPS/readyz"
info "ready"

step "Getting tokens"
for u in admin manager maker inspector designer; do
  t=$(token --data-urlencode grant_type=password --data-urlencode client_id=demo-cli \
    --data-urlencode "username=$u" --data-urlencode "password=$u")
  printf -v "TOKEN_$u" '%s' "$t"
  info "$u"
done
TOKEN_intake=$(token --data-urlencode grant_type=client_credentials \
  --data-urlencode client_id=demo-intake --data-urlencode client_secret=demo-intake-secret)
info "demo-intake (service account)"

step "Signing everyone in (GET /me records them as users)"
for u in admin manager maker inspector designer; do
  t=TOKEN_$u
  api "${!t}" GET /me 200
  printf -v "SUB_$u" '%s' "$(field .sub)"
  if [[ $u == designer ]]; then
    REQUESTER=$(jq -c '{id: .sub, name: .name} + (if .profile then {profile: .profile} else {} end)' <<<"$BODY")
  fi
  info "$(field '"\(.name) <\(.email)> admin=\(.isAdmin)"')"
done

step "Admin: process"
PROCESS_NAME="CNC milling"
api "$TOKEN_admin" POST /workshops/main/processes "201 409" "$(jq -nc --arg n "$PROCESS_NAME" '{name: $n}')"
if [[ $STATUS == 201 ]]; then
  PROCESS_ID=$(field .id)
  info "created '$PROCESS_NAME'"
else
  [[ $(field .error.code) == process_exists ]] || die "unexpected conflict: $BODY"
  api "$TOKEN_admin" GET /workshops/main/processes 200
  PROCESS_ID=$(jq -r --arg n "$PROCESS_NAME" \
    '.items[] | select((.name | ascii_downcase) == ($n | ascii_downcase)) | .id' <<<"$BODY")
  [[ -n $PROCESS_ID ]] || die "process '$PROCESS_NAME' not found"
  info "'$PROCESS_NAME' already exists"
fi

# bind SUBJECT_TYPE SUBJECT ROLE: create the binding, or make sure the existing
# one has the role.
bind() {
  local found version
  api "$TOKEN_admin" POST /workshops/main/bindings "201 409" \
    "$(jq -nc --arg t "$1" --arg s "$2" --arg r "$3" '{subjectType: $t, subject: $s, roles: [$r]}')"
  if [[ $STATUS == 201 ]]; then
    info "bound $1 $2 = $3"
    return
  fi
  [[ $(field .error.code) == binding_exists ]] || die "unexpected conflict: $BODY"
  api "$TOKEN_admin" GET "/workshops/main/bindings?limit=100" 200
  found=$(jq -c --arg t "$1" --arg s "$2" '.items[] | select(.subjectType == $t and .subject == $s)' <<<"$BODY")
  [[ -n $found ]] || die "existing binding for $1 $2 not found"
  if jq -e --arg r "$3" '.roles | index($r)' <<<"$found" >/dev/null; then
    info "already bound $1 $2 = $3"
    return
  fi
  version=$(jq -r .version <<<"$found")
  api "$TOKEN_admin" PATCH "/workshops/main/bindings/$(jq -r .id <<<"$found")" 200 \
    "$(jq -c --arg r "$3" '{roles: (.roles + [$r])}' <<<"$found")" "\"$version\""
  info "added $3 to $1 $2"
}

step "Admin: role bindings"
bind user "$SUB_manager" production_manager
bind group /makers maker
bind user "$SUB_inspector" inspector

step "Designer: order with two items"
api "$TOKEN_designer" POST /orders 201 "$(jq -nc --arg title "Demo order $(date '+%Y-%m-%d %H:%M:%S')" '{
  title: $title,
  items: [
    {part: {name: "Bearing block", material: "PC"}, quantity: 10},
    {part: {name: "Spacer", material: "Aluminium"}, quantity: 4}
  ]
}')"
ORDER_ID=$(field .id)
WO1=$(field '.workOrders[0].id')
WO2=$(field '.workOrders[1].id')
info "$(field '"order #\(.no) \(.title): " + ([.workOrders[] | "WO-\(.no) \(.part.name) x\(.quantity)"] | join(", "))')"

step "Manager: accept the first item with a process and an assignee"
act "$TOKEN_manager" "$WO1" POST /accept \
  "$(jq -nc --arg p "$PROCESS_ID" --arg a "$SUB_maker" '{processId: $p, assigneeId: $a}')"

step "Maker: start and record production"
act "$TOKEN_maker" "$WO1" POST /start
record "$TOKEN_maker" "$WO1" '{"kind":"production","quantity":10,"note":"first run"}'

step "Inspector: inspect, some need rework"
record "$TOKEN_inspector" "$WO1" '{"kind":"inspection","passed":7,"rework":3,"scrapped":0,"note":"burrs on three"}'

step "Maker: record the reworked parts"
record "$TOKEN_maker" "$WO1" '{"kind":"production","quantity":3,"note":"deburred"}'

step "Inspector: pass the rest, the work order completes by itself"
record "$TOKEN_inspector" "$WO1" '{"kind":"inspection","passed":3,"rework":0,"scrapped":0}'
[[ $(field .workOrder.status) == completed ]] || die "expected the work order to be completed: $BODY"

step "Manager: return the second item"
act "$TOKEN_manager" "$WO2" POST /return '{"reason":"Please confirm the quantity"}'

step "Designer: change the quantity and resubmit"
act "$TOKEN_designer" "$WO2" PATCH "" '{"quantity":6}'
act "$TOKEN_designer" "$WO2" POST /resubmit

step "demo-intake: submit an order, then the same request again"
PROJECT_KEY=DEMO/26
REQUEST_ID=$(printf '%04x%04x-%04x-4%03x-a%03x-%04x%04x%04x' "$RANDOM" "$RANDOM" "$RANDOM" \
  $((RANDOM % 4096)) $((RANDOM % 4096)) "$RANDOM" "$RANDOM" "$RANDOM")
INTAKE=$(jq -nc --arg id "$REQUEST_ID" --arg key "$PROJECT_KEY" --arg p "$PROCESS_ID" \
  --argjson requester "$REQUESTER" '{
  requestId: $id, system: "part-numbers", title: "Demo intake", requester: $requester, projectKey: $key,
  items: [
    {itemId: "demo-item-1", partNumber: "DEMO-26-P-0001", name: "Side plate", revision: "1",
     material: "Aluminium", fileLocation: "DEMO-26-A-0000", quantity: 2, processId: $p},
    {itemId: "demo-item-2", partNumber: "DEMO-26-P-0002", name: "Shaft", revision: "1",
     material: "Steel", fileLocation: "DEMO-26-A-0000", quantity: 3}
  ]
}')
api "$TOKEN_intake" POST /intake/work-orders 201 "$INTAKE"
INTAKE_ORDER=$(field .id)
info "201: order #$(field .no) created"
api "$TOKEN_intake" POST /intake/work-orders 200 "$INTAKE"
[[ $(field .id) == "$INTAKE_ORDER" ]] || die "the repeated request returned another order: $BODY"
info "200: same order #$(field .no), nothing created"

step "History"
for wo in "$WO1" "$WO2"; do
  api "$TOKEN_designer" GET "/work-orders/$wo" 200
  info "WO-$(field .no) $(field .part.name)"
  api "$TOKEN_designer" GET "/work-orders/$wo/events?limit=100" 200
  field '.items | reverse | .[] | "      \(.at)  \(.action)  \(.actor.name)" + (if .automatic then " (automatic)" else "" end) + (if (.reason // "") != "" then ": \(.reason)" else "" end)'
done

step "Totals"
api "$TOKEN_designer" GET "/orders/$ORDER_ID" 200
info "$(field '"order #\(.no): \(.progress.completed) of \(.progress.total) work orders completed, \(.progress.cancelled) cancelled"')"
field '.workOrders[] | "      WO-\(.no) \(.part.name): \(.status), \(.counts.passed)/\(.quantity) passed"'
api "$TOKEN_designer" GET "/work-order-totals?projectKey=$(jq -rn --arg k "$PROJECT_KEY" '$k | @uri')" 200
info "project $PROJECT_KEY, all intake orders so far:"
field '.items[] | "      \(.itemId) rev \(.revision): ordered \(.ordered), passed \(.passed)"'

step "Done"
