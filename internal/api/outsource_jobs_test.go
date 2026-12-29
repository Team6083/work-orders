package api_test

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/team6083/work-orders/internal/api"
	"github.com/team6083/work-orders/internal/testutil/apitest"
)

var jobStageTimes = []string{
	"designSentAt", "quotedAt", "confirmedAt", "materialSentAt", "startedAt", "readyAt", "receivedAt",
}

func vendor(name string) m { return m{"name": name} }

// refusedItems reads details.items of an error response as "id code".
func refusedItems(t *testing.T, r *apitest.Resp) []string {
	t.Helper()
	var out struct {
		Error struct {
			Details struct {
				Items []struct {
					ID   string `json:"id"`
					Code string `json:"code"`
				} `json:"items"`
			} `json:"details"`
		} `json:"error"`
	}
	r.Decode(t, &out)
	var items []string
	for _, x := range out.Error.Details.Items {
		items = append(items, x.ID+" "+x.Code)
	}
	slices.Sort(items)
	return items
}

func sortedStrings(s ...string) []string {
	slices.Sort(s)
	return s
}

// eventChanges lists the changes of an event as "field from to".
func eventChanges(e event) []string {
	var out []string
	for _, c := range e.Changes {
		from, _ := json.Marshal(c.From)
		to, _ := json.Marshal(c.To)
		out = append(out, c.Field+" "+string(from)+" "+string(to))
	}
	slices.Sort(out)
	return out
}

func quoted(s string) string { return `"` + s + `"` }

func memberAdded(id string) string { return "workOrderIds null " + quoted(id) }

func memberRemoved(id string) string { return "workOrderIds " + quoted(id) + " null" }

func memberIDs(j outsourceJob) []string {
	out := []string{}
	for _, w := range j.WorkOrders {
		out = append(out, w.ID)
	}
	slices.Sort(out)
	return out
}

// patchJob changes a job with the current ETag.
func patchJob(s *shop, token, id string, body m, opts ...apitest.CallOption) *apitest.Resp {
	s.t.Helper()
	_, tag := s.job(id)
	return s.do("PATCH", jobsPath+"/"+id, token, body, append(opts, apitest.IfMatch(tag))...)
}

type jobLink struct {
	ID         string  `json:"id"`
	No         int     `json:"no"`
	Stage      string  `json:"stage"`
	VendorName string  `json:"vendorName"`
	ExpectedAt *string `json:"expectedAt"`
}

// linkOf returns the outsourceJob of a work order response, nil when null.
func linkOf(s *shop, id string) *jobLink {
	s.t.Helper()
	r := s.status(s.do("GET", "/work-orders/"+id, s.admin, nil), 200)
	raw, ok := r.JSON(s.t)["outsourceJob"]
	if !ok {
		s.t.Fatalf("no outsourceJob: %s", r.Body)
	}
	if raw == nil {
		return nil
	}
	var out struct {
		OutsourceJob *jobLink `json:"outsourceJob"`
	}
	r.Decode(s.t, &out)
	return out.OutsourceJob
}

func TestOutsourceJobCreate(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	ids := s.acceptedItems(3)

	// Defaults.
	r := s.status(s.do("POST", jobsPath, s.boss, m{"vendor": vendor("Acme")}), 201)
	var empty outsourceJob
	r.Decode(t, &empty)
	if r.Header.Get("Location") != "/api/v1/outsource-jobs/"+empty.ID || etag(r) != `"1"` || empty.Version != 1 ||
		empty.Workshop != "main" || empty.Stage != "draft" || empty.Vendor.Name != "Acme" || empty.Vendor.Contact != "" ||
		empty.ExpectedAt != nil || empty.Note != "" || empty.Overdue || empty.Assignee == nil || empty.Assignee.ID != "boss" ||
		empty.Assignee.Name != "Test boss" || empty.CreatedBy.ID != "boss" || empty.Progress.Total != 0 ||
		empty.Progress.Remaining != 0 {
		t.Fatalf("%v %s", r.Header, r.Body)
	}
	for _, key := range jobStageTimes {
		if at, ok := empty.StageTimes[key]; !ok || at != nil {
			t.Errorf("stageTimes.%s: %s", key, r.Body)
		}
	}
	if list, ok := r.JSON(t)["workOrders"].([]any); !ok || len(list) != 0 {
		t.Errorf("workOrders: %s", r.Body)
	}
	g := s.status(s.do("GET", jobsPath+"/"+empty.ID, s.alice, nil), 200)
	if list, ok := g.JSON(t)["workOrders"].([]any); !ok || len(list) != 0 || etag(g) != `"1"` {
		t.Errorf("%v %s", g.Header, g.Body)
	}
	s.code(s.do("GET", jobsPath+"/nope", s.alice, nil), 404, "not_found")
	s.code(s.do("GET", jobsPath+"/nope/events", s.alice, nil), 404, "not_found")

	// Everything given, two work orders.
	_, before := s.get(ids[0])
	r = s.status(s.do("POST", jobsPath, s.boss, m{
		"vendor": m{"name": "Bolt Works", "contact": "bolt@example.test"}, "workOrderIds": []string{ids[0], ids[1]},
		"expectedAt": "2099-03-01", "assigneeId": "mia", "note": "urgent", "workshop": "main",
	}), 201)
	var full outsourceJob
	r.Decode(t, &full)
	if full.No != empty.No+1 || full.Vendor.Contact != "bolt@example.test" || full.ExpectedAt == nil ||
		*full.ExpectedAt != "2099-03-01" || full.Assignee == nil || full.Assignee.ID != "mia" || full.Note != "urgent" ||
		full.Progress.Total != 2 || full.Progress.Completed != 0 || full.Progress.Cancelled != 0 ||
		full.Progress.Remaining != 4 || full.Version != 1 {
		t.Fatalf("%s", r.Body)
	}
	s.wantStrings("members", memberIDs(full), sortedStrings(ids[0], ids[1])...)
	if len(full.WorkOrders) == 2 && full.WorkOrders[0].No > full.WorkOrders[1].No {
		t.Errorf("work orders are not by number: %s", r.Body)
	}
	for _, id := range ids[:2] {
		w, tag := s.get(id)
		if w.Status != "accepted" || w.Fulfillment != "outsourced" || tag == before {
			t.Errorf("%+v %s", w, tag)
		}
		if e := s.events(id)[0]; e.Action != "update" || !e.Automatic || e.Actor.ID != "boss" {
			t.Errorf("work order event: %+v", e)
		} else {
			s.wantStrings("work order changes", eventChanges(e),
				`fulfillment "in_house" "outsourced"`, "outsourceJobId null "+quoted(full.ID))
		}
	}

	events := s.jobEvents(full.ID)
	if len(events) != 1 {
		t.Fatalf("%+v", events)
	}
	create := events[0]
	if create.Action != "create" || create.ObjectType != "outsource_job" || create.ObjectID != full.ID ||
		create.Actor.ID != "boss" || create.Automatic {
		t.Errorf("create: %+v", create)
	}
	changes := eventChanges(create)
	for _, want := range []string{`vendor.name null "Bolt Works"`, memberAdded(ids[0]), memberAdded(ids[1])} {
		if !slices.Contains(changes, want) {
			t.Errorf("create lacks %q: %v", want, changes)
		}
	}
	var fields []string
	for _, c := range create.Changes {
		fields = append(fields, c.Field)
	}
	for _, field := range []string{"vendor.contact", "expectedAt", "assigneeId", "note"} {
		if !slices.Contains(fields, field) {
			t.Errorf("create lacks %s: %v", field, fields)
		}
	}
	if n := len(s.auditLines(`"action":"outsource_job_create"`, `"actor":"boss"`, full.ID)); n != 1 {
		t.Errorf("audit: %d records", n)
	}

	// Null means nobody.
	var nobody outsourceJob
	s.status(s.do("POST", jobsPath, s.boss, m{"vendor": vendor("Acme"), "assigneeId": nil, "expectedAt": nil}), 201).
		Decode(t, &nobody)
	if nobody.Assignee != nil || nobody.No != full.No+1 {
		t.Fatalf("%+v", nobody)
	}

	// Nothing is written by a refused request.
	jobs, jobEvents, woEvents := s.count("outsourceJobs"), s.count("outsourceJobEvents"), s.count("workOrderEvents")
	bad := func(body m, field, code string) {
		t.Helper()
		s.fieldError(s.do("POST", jobsPath, s.boss, body, apitest.InvalidRequest()), field, code)
	}
	for _, body := range []m{{}, {"vendor": nil}} {
		r := s.code(s.do("POST", jobsPath, s.boss, body, apitest.InvalidRequest()), 400, "invalid_request")
		if f := r.FieldErrors(); f["vendor"] == "" && f["vendor.name"] == "" {
			t.Errorf("%v: %s", body, r.Body)
		}
	}
	bad(m{"vendor": m{}}, "vendor.name", "required")
	bad(m{"vendor": vendor("")}, "vendor.name", "required")
	bad(m{"vendor": vendor(" Acme")}, "vendor.name", "surrounding_whitespace")
	bad(m{"vendor": vendor(strings.Repeat("x", 101))}, "vendor.name", "too_long")
	bad(m{"vendor": m{"name": "Acme", "contact": strings.Repeat("x", 201)}}, "vendor.contact", "too_long")
	bad(m{"vendor": vendor("Acme"), "note": strings.Repeat("x", 2001)}, "note", "too_long")
	bad(m{"vendor": vendor("Acme"), "note": nil}, "note", "invalid")
	bad(m{"vendor": vendor("Acme"), "expectedAt": "2027-13-01"}, "expectedAt", "invalid")
	bad(m{"vendor": vendor("Acme"), "assigneeId": "stranger"}, "assigneeId", "not_found")
	bad(m{"vendor": vendor("Acme"), "workshop": "nope"}, "workshop", "not_found")
	bad(m{"vendor": vendor("Acme"), "color": "red"}, "color", "unknown_field")
	bad(m{"vendor": vendor("Acme"), "workOrderIds": []string{ids[2], "nope"}}, "workOrderIds[1]", "not_found")
	bad(m{"vendor": vendor("Acme"), "workOrderIds": []string{ids[2], ids[2]}}, "workOrderIds[1]", "duplicate")
	s.code(s.do("POST", jobsPath, s.boss, m{"vendor": vendor("Acme"), "workOrderIds": nil}, apitest.InvalidRequest()),
		400, "invalid_request")

	submitted := s.order(s.alice, "s", item("Plate")).WorkOrders[0].ID
	woEvents = s.count("workOrderEvents")
	r = s.code(s.do("POST", jobsPath, s.boss,
		m{"vendor": vendor("Acme"), "workOrderIds": []string{ids[2], submitted, ids[0]}}), 409, "invalid_transition")
	s.wantStrings("refused", refusedItems(t, r),
		sortedStrings(submitted+" invalid_transition", ids[0]+" invalid_transition")...)

	if s.count("outsourceJobs") != jobs || s.count("outsourceJobEvents") != jobEvents ||
		s.count("workOrderEvents") != woEvents {
		t.Error("a refused request wrote something")
	}
	if w, _ := s.get(ids[2]); w.Fulfillment != "in_house" || linkOf(s, ids[2]) != nil {
		t.Errorf("%+v", w)
	}
}

func TestOutsourceJobPatch(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	max := s.signIn("max")
	s.bind("user", "max", "maker")
	ids := s.acceptedItems(2)
	id := s.newJob(ids[0]).ID

	// Every field, the vendor replaced as a whole.
	r := s.status(patchJob(s, s.boss, id, m{
		"vendor": m{"name": "Bolt Works", "contact": "bolt@example.test"}, "expectedAt": "2099-03-01",
		"assigneeId": "mia", "note": "first",
	}), 200)
	var j outsourceJob
	r.Decode(t, &j)
	if etag(r) != `"2"` || j.Version != 2 || j.Vendor.Name != "Bolt Works" || j.Vendor.Contact != "bolt@example.test" ||
		*j.ExpectedAt != "2099-03-01" || j.Assignee.ID != "mia" || j.Note != "first" || len(j.WorkOrders) != 1 {
		t.Fatalf("%s", r.Body)
	}
	update := s.jobEvents(id)[0]
	if update.Action != "update" || update.Actor.ID != "boss" {
		t.Errorf("%+v", update)
	}
	s.wantStrings("changes", eventChanges(update), sortedStrings(
		`vendor.name "Acme" "Bolt Works"`, `vendor.contact "" "bolt@example.test"`, `expectedAt null "2099-03-01"`,
		`assigneeId "boss" "mia"`, `note "" "first"`)...)
	var replaced outsourceJob
	s.status(patchJob(s, s.boss, id, m{"vendor": vendor("Bolt Works")}), 200).Decode(t, &replaced)
	if replaced.Vendor.Contact != "" || replaced.Version != 3 {
		t.Fatalf("%+v", replaced)
	}
	var cleared outsourceJob
	s.status(patchJob(s, s.boss, id, m{"assigneeId": nil, "expectedAt": nil}), 200).Decode(t, &cleared)
	if cleared.Assignee != nil || cleared.ExpectedAt != nil || cleared.Version != 4 {
		t.Fatalf("%+v", cleared)
	}

	// Nothing changes: nothing is written.
	_, tag := s.job(id)
	events := s.count("outsourceJobEvents")
	for _, body := range []m{{}, {"vendor": vendor("Bolt Works"), "assigneeId": nil, "expectedAt": nil, "note": "first"}} {
		if r := s.status(patchJob(s, s.boss, id, body), 200); etag(r) != tag {
			t.Errorf("%v: %s, want %s", body, etag(r), tag)
		}
	}
	if s.count("outsourceJobEvents") != events {
		t.Error("a no-op was recorded")
	}

	s.code(s.do("PATCH", jobsPath+"/"+id, s.boss, m{}, apitest.IfMatch(`"1"`)), 412, "version_conflict")
	s.code(s.do("PATCH", jobsPath+"/"+id, s.boss, m{"note": "x"}, apitest.IfMatch(`"1"`)), 412, "version_conflict")
	s.code(s.do("PATCH", jobsPath+"/"+id, s.boss, m{"note": "x"}, apitest.InvalidRequest()), 428, "if_match_required")
	s.code(s.do("PATCH", jobsPath+"/nope", s.boss, m{}, apitest.IfMatch(`"1"`)), 404, "not_found")

	bad := func(body m, field, code string) {
		t.Helper()
		s.fieldError(patchJob(s, s.boss, id, body, apitest.InvalidRequest()), field, code)
	}
	bad(m{"vendor": nil}, "vendor", "invalid")
	bad(m{"vendor": m{}}, "vendor.name", "required")
	bad(m{"vendor": vendor("Acme ")}, "vendor.name", "surrounding_whitespace")
	bad(m{"note": nil}, "note", "invalid")
	bad(m{"expectedAt": "soon"}, "expectedAt", "invalid")
	bad(m{"assigneeId": "stranger"}, "assigneeId", "not_found")
	bad(m{"stage": "ready"}, "stage", "unknown_field")

	// The assignee who is only a maker.
	s.status(patchJob(s, s.boss, id, m{"assigneeId": "mia"}), 200)
	var mine outsourceJob
	s.status(patchJob(s, s.mia, id, m{"note": "by mia", "expectedAt": "2099-04-01"}), 200).Decode(t, &mine)
	if mine.Note != "by mia" || *mine.ExpectedAt != "2099-04-01" {
		t.Fatalf("%+v", mine)
	}
	_, tag = s.job(id)
	for _, body := range []m{
		{"vendor": vendor("Other")}, {"assigneeId": "mia"}, {"note": "no", "vendor": vendor("Other")},
		{"expectedAt": nil, "assigneeId": nil},
	} {
		s.code(patchJob(s, s.mia, id, body, apitest.InvalidRequest()), 403, "forbidden")
	}
	for _, token := range []string{max, s.alice} {
		s.code(patchJob(s, token, id, m{"note": "other"}), 403, "forbidden")
		s.code(patchJob(s, token, id, m{"expectedAt": nil}), 403, "forbidden")
	}
	if _, now := s.job(id); now != tag {
		t.Errorf("a refused patch wrote: %s, was %s", now, tag)
	}

	// Once confirmed the vendor keeps its name, not its contact.
	s.setStage(id, "confirmed")
	s.code(patchJob(s, s.boss, id, m{"vendor": vendor("Other")}), 409, "invalid_transition")
	s.code(patchJob(s, s.boss, id, m{"vendor": vendor("Other"), "note": "no"}), 409, "invalid_transition")
	var contacted outsourceJob
	s.status(patchJob(s, s.boss, id, m{"vendor": m{"name": "Bolt Works", "contact": "new"}, "note": "after"}), 200).
		Decode(t, &contacted)
	if contacted.Vendor.Contact != "new" || contacted.Note != "after" {
		t.Fatalf("%+v", contacted)
	}

	// Nothing changes in a closed or a cancelled job.
	s.status(s.receive(s.mia, id, map[string]int{ids[0]: 2}), 201)
	s.inspect(ids[0], 2, 0, 0)
	cancelled := s.newJob(ids[1]).ID
	s.status(s.jobAct(s.boss, cancelled, "cancel", nil), 200)
	for jobID, stage := range map[string]string{id: "closed", cancelled: "cancelled"} {
		job, tag := s.job(jobID)
		if job.Stage != stage {
			t.Fatalf("%s, want %s", job.Stage, stage)
		}
		for _, body := range []m{
			{"note": "late"}, {"expectedAt": "2099-05-01"}, {"assigneeId": "max"},
			{"vendor": m{"name": job.Vendor.Name, "contact": "late"}},
		} {
			s.code(patchJob(s, s.boss, jobID, body), 409, "invalid_transition")
		}
		if r := s.status(patchJob(s, s.boss, jobID, m{"note": job.Note}), 200); etag(r) != tag {
			t.Errorf("%s: %s, want %s", stage, etag(r), tag)
		}
	}
}

func TestOutsourceJobMembers(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	ids := s.acceptedItems(4)
	a, b, c, d := ids[0], ids[1], ids[2], ids[3]
	id := s.newJob().ID
	change := func(body m) *apitest.Resp { return s.jobAct(s.boss, id, "work-orders", body) }
	version := func(wo string) int {
		t.Helper()
		w, _ := s.get(wo)
		return w.Version
	}

	va := version(a)
	r := s.status(change(m{"add": []string{a, b}}), 200)
	var j outsourceJob
	r.Decode(t, &j)
	if j.Version != 2 || etag(r) != `"2"` || j.Progress.Total != 2 || j.Progress.Remaining != 4 {
		t.Fatalf("%v %s", r.Header, r.Body)
	}
	s.wantStrings("added", memberIDs(j), sortedStrings(a, b)...)
	e := s.jobEvents(id)[0]
	if e.Action != "update_work_orders" || e.Actor.ID != "boss" {
		t.Errorf("%+v", e)
	}
	s.wantStrings("changes", eventChanges(e), sortedStrings(memberAdded(a), memberAdded(b))...)
	if w, _ := s.get(a); w.Fulfillment != "outsourced" || w.Status != "accepted" || w.Version != va+1 {
		t.Errorf("%+v", w)
	}

	// Removing keeps the work outsourced.
	va = version(a)
	var removed outsourceJob
	s.status(change(m{"remove": []string{a}}), 200).Decode(t, &removed)
	if removed.Version != 3 {
		t.Errorf("%+v", removed)
	}
	s.wantStrings("removed", memberIDs(removed), b)
	s.wantStrings("changes", eventChanges(s.jobEvents(id)[0]), memberRemoved(a))
	if w, _ := s.get(a); w.Fulfillment != "outsourced" || w.Version != va+1 || linkOf(s, a) != nil {
		t.Errorf("%+v", w)
	}
	if e := s.events(a)[0]; e.Action != "update" || !e.Automatic {
		t.Errorf("%+v", e)
	} else {
		s.wantStrings("work order changes", eventChanges(e), "outsourceJobId "+quoted(id)+" null")
	}

	// Both at once is one change of the job.
	events := len(s.jobEvents(id))
	var both outsourceJob
	s.status(change(m{"add": []string{a, c}, "remove": []string{b}}), 200).Decode(t, &both)
	if both.Version != 4 || len(s.jobEvents(id)) != events+1 {
		t.Errorf("%+v", both)
	}
	s.wantStrings("both", memberIDs(both), sortedStrings(a, c)...)
	s.wantStrings("changes", eventChanges(s.jobEvents(id)[0]),
		sortedStrings(memberAdded(a), memberAdded(c), memberRemoved(b))...)

	// Adding a member and removing a non-member change nothing.
	_, tag := s.job(id)
	events, woEvents := len(s.jobEvents(id)), s.count("workOrderEvents")
	for _, body := range []m{{}, {"add": []string{a}}, {"remove": []string{b, d}}, {"add": []string{c}, "remove": []string{d}},
		{"add": []string{}, "remove": []string{}}} {
		if r := s.status(change(body), 200); etag(r) != tag {
			t.Errorf("%v: %s, want %s", body, etag(r), tag)
		}
	}
	if len(s.jobEvents(id)) != events || s.count("workOrderEvents") != woEvents {
		t.Error("a no-op was recorded")
	}

	// A no-op beside a real change is left out of the history.
	s.status(change(m{"add": []string{a, d}}), 200)
	s.wantStrings("changes", eventChanges(s.jobEvents(id)[0]), memberAdded(d))

	s.code(s.do("POST", jobsPath+"/"+id+"/work-orders", s.boss, m{"add": []string{b}}, apitest.IfMatch(`"1"`)),
		412, "version_conflict")
	s.code(s.do("POST", jobsPath+"/"+id+"/work-orders", s.boss, m{"add": []string{b}}, apitest.InvalidRequest()),
		428, "if_match_required")

	bad := func(body m, field, code string) {
		t.Helper()
		_, tag := s.job(id)
		s.fieldError(s.do("POST", jobsPath+"/"+id+"/work-orders", s.boss, body,
			apitest.IfMatch(tag), apitest.InvalidRequest()), field, code)
	}
	bad(m{"add": []string{b, "nope"}}, "add[1]", "not_found")
	bad(m{"remove": []string{"nope"}}, "remove[0]", "not_found")
	bad(m{"add": []string{b, b}}, "add[1]", "duplicate")
	bad(m{"remove": []string{a, a}}, "remove[1]", "duplicate")
	bad(m{"add": []string{b}, "remove": []string{b}}, "remove[0]", "duplicate")
	many := make([]string, 101)
	for i := range many {
		many[i] = "x" + strings.Repeat("y", i%7) + string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	bad(m{"add": many}, "add", "too_long")
	bad(m{"remove": many}, "remove", "too_long")
	for _, body := range []m{{"add": nil}, {"remove": nil}} {
		_, tag := s.job(id)
		s.code(s.do("POST", jobsPath+"/"+id+"/work-orders", s.boss, body, apitest.IfMatch(tag), apitest.InvalidRequest()),
			400, "invalid_request")
	}

	// A work order of another workshop is unknown here.
	s.addWorkshop("lab")
	var lab struct {
		ID string `bson:"_id"`
	}
	if err := s.env.Store.Workshops().FindOne(t.Context(), m{"key": "lab"}).Decode(&lab); err != nil {
		t.Fatal(err)
	}
	foreign := s.acceptedItems(1)[0]
	s.setStored(foreign, m{"workshopId": lab.ID})
	bad(m{"add": []string{foreign}}, "add[0]", "not_found")

	// All or nothing: one refused work order keeps the others out.
	other := s.newJob(b).ID
	submitted := s.order(s.alice, "s", item("Plate")).WorkOrders[0].ID
	free := s.acceptedItems(1)[0]
	_, tag = s.job(id)
	_, freeTag := s.get(free)
	events, woEvents = len(s.jobEvents(id)), s.count("workOrderEvents")
	r = s.code(change(m{"add": []string{free, b, submitted}, "remove": []string{a}}), 409, "invalid_transition")
	s.wantStrings("refused", refusedItems(t, r),
		sortedStrings(b+" invalid_transition", submitted+" invalid_transition")...)
	if _, now := s.job(id); now != tag {
		t.Errorf("job changed: %s", now)
	}
	if _, now := s.get(free); now != freeTag || len(s.jobEvents(id)) != events || s.count("workOrderEvents") != woEvents {
		t.Error("a refused request wrote something")
	}
	if l := linkOf(s, b); l == nil || l.ID != other {
		t.Errorf("%+v", l)
	}

	// Fixed once confirmed.
	s.setStage(id, "confirmed")
	s.code(change(m{"add": []string{free}}), 409, "invalid_transition")
	s.code(change(m{"remove": []string{a}}), 409, "invalid_transition")
	_, tag = s.job(id)
	if r := s.status(change(m{"add": []string{a}, "remove": []string{free}}), 200); etag(r) != tag {
		t.Errorf("no-op after confirmation: %s, want %s", etag(r), tag)
	}
}

func TestOutsourceJobPermissions(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	ivy := s.signIn("ivy")
	s.bind("user", "ivy", "inspector")
	draft := func() (string, []string) {
		ids := s.acceptedItems(2)
		return s.newJob(ids[0]).ID, ids
	}
	confirmed := func() (string, []string) {
		id, ids := draft()
		s.setStage(id, "confirmed")
		return id, ids
	}
	act := func(action string, body func(ids []string) any) func(string, string, []string) *apitest.Resp {
		return func(token, id string, ids []string) *apitest.Resp { return s.jobAct(token, id, action, body(ids)) }
	}
	stage := func(to string) func(string, string, []string) *apitest.Resp {
		return act("set-stage", func([]string) any { return m{"stage": to} })
	}

	managers := []string{"manager"}
	producers := []string{"maker", "manager"}
	everyone := []string{"requester", "maker", "inspector", "manager"}
	for _, tc := range []struct {
		name    string
		job     func() (string, []string)
		call    func(token, id string, ids []string) *apitest.Resp
		allowed []string
		ok      int
	}{
		{"list", draft, func(token, _ string, _ []string) *apitest.Resp {
			return s.do("GET", jobsPath, token, nil)
		}, everyone, 200},
		{"get", draft, func(token, id string, _ []string) *apitest.Resp {
			return s.do("GET", jobsPath+"/"+id, token, nil)
		}, everyone, 200},
		{"events", draft, func(token, id string, _ []string) *apitest.Resp {
			return s.do("GET", jobsPath+"/"+id+"/events", token, nil)
		}, everyone, 200},
		{"create", draft, func(token, _ string, _ []string) *apitest.Resp {
			return s.do("POST", jobsPath, token, m{"vendor": vendor("Acme")})
		}, managers, 201},
		{"patch", draft, func(token, id string, _ []string) *apitest.Resp {
			return patchJob(s, token, id, m{"note": "changed"})
		}, managers, 200},
		{"design_sent", draft, stage("design_sent"), managers, 200},
		{"confirm", draft, stage("confirmed"), managers, 200},
		{"material_sent", confirmed, stage("material_sent"), producers, 200},
		{"making", confirmed, stage("making"), producers, 200},
		{"ready", confirmed, stage("ready"), producers, 200},
		{"revert", confirmed, stage("draft"), managers, 200},
		{"work-orders", draft, act("work-orders", func(ids []string) any { return m{"add": []string{ids[1]}} }), managers, 200},
		{"receive", confirmed, func(token, id string, ids []string) *apitest.Resp {
			return s.receive(token, id, map[string]int{ids[0]: 1})
		}, producers, 201},
		{"cancel", draft, act("cancel", func([]string) any { return nil }), managers, 200},
	} {
		id, ids := tc.job()
		if r := tc.call("", id, ids); r.Status != 401 || r.ErrorCode() != "unauthenticated" {
			t.Errorf("%s without a token: %d %s", tc.name, r.Status, r.Body)
		}
		// The refused callers go first, so that they meet the same job.
		for _, who := range []string{"requester", "maker", "inspector", "manager"} {
			token := map[string]string{"requester": s.alice, "maker": s.mia, "inspector": ivy, "manager": s.boss}[who]
			allowed := slices.Contains(tc.allowed, who)
			if allowed && len(tc.allowed) < len(everyone) {
				id, ids = tc.job()
			}
			r := tc.call(token, id, ids)
			switch {
			case allowed && r.Status != tc.ok:
				t.Errorf("%s by %s: %d %s, want %d", tc.name, who, r.Status, r.Body, tc.ok)
			case !allowed && (r.Status != 403 || r.ErrorCode() != "forbidden"):
				t.Errorf("%s by %s: %d %s, want 403", tc.name, who, r.Status, r.Body)
			}
		}
	}

	// A step over confirmation is impossible whoever asks for its target.
	id, _ := draft()
	s.code(s.jobAct(s.mia, id, "set-stage", m{"stage": "ready"}), 409, "invalid_transition")

	// Repeating the stage with another date is an update of the job.
	id, _ = confirmed()
	s.status(s.jobAct(s.mia, id, "set-stage", m{"stage": "ready"}), 200)
	_, tag := s.job(id)
	s.code(s.jobAct(s.mia, id, "set-stage", m{"stage": "ready", "expectedAt": "2099-01-01"}), 403, "forbidden")
	if r := s.status(s.jobAct(s.mia, id, "set-stage", m{"stage": "ready"}), 200); etag(r) != tag {
		t.Errorf("no-op: %s, want %s", etag(r), tag)
	}
	s.status(patchJob(s, s.boss, id, m{"assigneeId": "mia"}), 200)
	var j outsourceJob
	s.status(s.jobAct(s.mia, id, "set-stage", m{"stage": "ready", "expectedAt": "2099-01-01"}), 200).Decode(t, &j)
	if j.Stage != "ready" || j.ExpectedAt == nil || *j.ExpectedAt != "2099-01-01" {
		t.Fatalf("%+v", j)
	}
	if e := s.jobEvents(id)[0]; e.Action != "update" {
		t.Errorf("%+v", e)
	}
}

func TestListOutsourceJobs(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	ids := s.acceptedItems(2)
	create := func(body m) string {
		t.Helper()
		body["vendor"] = vendor("Acme")
		var j outsourceJob
		s.status(s.do("POST", jobsPath, s.boss, body), 201).Decode(t, &j)
		return j.ID
	}
	one := create(m{"expectedAt": "2099-03-01", "workOrderIds": ids}) // 1
	create(m{})                                                       // 2
	create(m{"expectedAt": "2020-01-01", "assigneeId": "mia"})        // 3
	four := create(m{"expectedAt": "2099-03-01"})                     // 4
	five := create(m{"expectedAt": "2020-01-01"})                     // 5
	s.setStage(four, "design_sent")
	s.status(s.jobAct(s.boss, five, "cancel", nil), 200)

	list := func(q url.Values) [][]int {
		t.Helper()
		q.Set("limit", "2")
		return s.walk(s.alice, jobsPath, q)
	}
	newest := list(url.Values{})
	s.wantNos("newest", newest, 5, 4, 3, 2, 1)
	if len(newest) != 3 {
		t.Errorf("pages: %v", newest)
	}
	s.wantNos("sort=newest", list(url.Values{"sort": {"newest"}}), 5, 4, 3, 2, 1)
	s.wantNos("expected", list(url.Values{"sort": {"expected"}}), 3, 5, 1, 4, 2)
	for _, tc := range []struct {
		query string
		want  []int
	}{
		{"stage=cancelled", []int{5}},
		{"stage=draft,cancelled", []int{5, 3, 2, 1}},
		{"stage=design_sent", []int{4}},
		{"stage=draft&sort=expected", []int{3, 1, 2}},
		{"assignee=mia", []int{3}},
		{"assignee=boss", []int{5, 4, 2, 1}},
		{"overdue=true", []int{3}},
	} {
		q, err := url.ParseQuery(tc.query)
		if err != nil {
			t.Fatal(err)
		}
		s.wantNos(tc.query, list(q), tc.want...)
	}
	s.wantNos("assignee=me", s.walk(s.mia, jobsPath, url.Values{"assignee": {"me"}}), 3)

	// Each entry carries its progress but not its work orders.
	var out struct {
		Items []map[string]any `json:"items"`
	}
	s.status(s.do("GET", jobsPath, s.alice, nil), 200).Decode(t, &out)
	if len(out.Items) != 5 {
		t.Fatalf("%+v", out)
	}
	for _, x := range out.Items {
		if _, ok := x["workOrders"]; ok {
			t.Errorf("workOrders in the list: %v", x)
		}
		total, remaining := 0.0, 0.0
		if x["id"] == one {
			total, remaining = 2, 4
		}
		p, _ := x["progress"].(map[string]any)
		if p["total"] != total || p["remaining"] != remaining || p["completed"] != 0.0 || p["cancelled"] != 0.0 {
			t.Errorf("progress of %v: %v", x["no"], p)
		}
	}

	var first struct {
		NextCursor string `json:"nextCursor"`
	}
	s.status(s.do("GET", jobsPath+"?limit=2", s.alice, nil), 200).Decode(t, &first)
	s.fieldError(s.do("GET", jobsPath+"?sort=expected&cursor="+first.NextCursor, s.alice, nil), "cursor", "invalid")
	first.NextCursor = ""
	s.status(s.do("GET", jobsPath+"?limit=2&sort=expected", s.alice, nil), 200).Decode(t, &first)
	s.fieldError(s.do("GET", jobsPath+"?cursor="+first.NextCursor, s.alice, nil), "cursor", "invalid")
	for query, field := range map[string]string{
		"sort=due": "sort", "stage=done": "stage", "overdue=false": "overdue", "limit=0": "limit",
	} {
		s.fieldError(s.do("GET", jobsPath+"?"+query, s.alice, nil, apitest.InvalidRequest()), field, "invalid")
	}
	s.code(s.do("GET", jobsPath, "", nil), 401, "unauthenticated")
}

func TestOutsourceJobOverdue(t *testing.T) {
	t.Parallel()
	var clock atomic.Pointer[time.Time]
	at := func(value string) {
		v, err := time.Parse(time.RFC3339, value)
		if err != nil {
			t.Fatal(err)
		}
		clock.Store(&v)
	}
	at("2027-01-20T00:00:00Z")
	s := newShop(t, apitest.WithDeps(func(d *api.Deps) { d.Clock = func() time.Time { return *clock.Load() } }))
	ids := s.acceptedItems(2)
	open := s.newJob().ID
	undated := s.newJob().ID
	cancelled := s.newJob().ID
	received := s.newJob(ids[0]).ID
	closed := s.newJob(ids[1]).ID
	for _, id := range []string{open, cancelled, received, closed} {
		s.status(patchJob(s, s.boss, id, m{"expectedAt": "2027-01-20"}), 200)
	}
	s.status(s.jobAct(s.boss, cancelled, "cancel", nil), 200)
	for id, wo := range map[string]string{received: ids[0], closed: ids[1]} {
		s.setStage(id, "confirmed")
		s.status(s.receive(s.mia, id, map[string]int{wo: 2}), 201)
	}
	s.inspect(ids[1], 2, 0, 0)

	openJob, _ := s.job(open)
	check := func(overdue bool, nos ...int) {
		t.Helper()
		if j, _ := s.job(open); j.Overdue != overdue {
			t.Errorf("at %s: overdue %v", clock.Load(), j.Overdue)
		}
		for _, id := range []string{undated, cancelled, received, closed} {
			if j, _ := s.job(id); j.Overdue {
				t.Errorf("%d (%s) is overdue", j.No, j.Stage)
			}
		}
		s.wantNos("overdue=true", s.walk(s.alice, jobsPath, url.Values{"overdue": {"true"}}), nos...)
	}
	// One second before and at midnight in Asia/Taipei.
	at("2027-01-20T15:59:59Z")
	check(false)
	at("2027-01-20T16:00:00Z")
	check(true, openJob.No)
}

func TestOutsourceWorkOrderActions(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	records := func(wo string) string { return "/work-orders/" + wo + "/records" }
	stageOf := func(id string) string {
		t.Helper()
		j, _ := s.job(id)
		return j.Stage
	}

	// Before confirmation the work waits for its job.
	ids := s.acceptedItems(4)
	a, b, c, d := ids[0], ids[1], ids[2], ids[3]
	id := s.newJob(a, b, c, d).ID
	s.code(s.act(s.mia, a, "start", nil), 409, "outsource_job_required")
	s.code(s.do("POST", records(a), s.mia, production(1)), 409, "outsource_job_required")
	s.code(s.do("POST", records(a), s.boss, production(1)), 409, "outsource_job_required")

	// It goes back in house only after it left the job.
	s.code(s.patch(s.boss, a, m{"fulfillment": "in_house"}), 409, "invalid_transition")
	s.status(s.jobAct(s.boss, id, "work-orders", m{"remove": []string{a}}), 200)
	var w workOrder
	s.status(s.patch(s.boss, a, m{"fulfillment": "in_house"}), 200).Decode(t, &w)
	if w.Fulfillment != "in_house" {
		t.Fatalf("%+v", w)
	}

	// Returned and cancelled work leaves the job.
	for _, x := range []struct{ action, wo string }{{"return", b}, {"cancel", c}} {
		before, _ := s.job(id)
		s.status(s.act(s.boss, x.wo, x.action, m{"reason": "why"}), 200)
		if l := linkOf(s, x.wo); l != nil {
			t.Errorf("%s: %+v", x.action, l)
		}
		own := s.events(x.wo)[0]
		if own.Action != x.action ||
			!slices.Contains(eventChanges(own), "outsourceJobId "+quoted(id)+" null") {
			t.Errorf("%s: %+v", x.action, own)
		}
		after, _ := s.job(id)
		if after.Version != before.Version+1 || after.Stage != "draft" || after.Progress.Total != before.Progress.Total-1 {
			t.Errorf("%s: %+v", x.action, after)
		}
		e := s.jobEvents(id)[0]
		if e.Action != "update_work_orders" || !e.Automatic {
			t.Errorf("%s: %+v", x.action, e)
		}
		s.wantStrings(x.action+" job changes", eventChanges(e), memberRemoved(x.wo))
	}
	left, _ := s.job(id)
	s.wantStrings("members", memberIDs(left), d)

	// Cancelled after confirmation it stays, and the job closes once all of
	// its work is over.
	ids = s.acceptedItems(2)
	a, b = ids[0], ids[1]
	id = s.newJob(a, b).ID
	s.setStage(id, "confirmed")
	s.status(s.act(s.boss, a, "cancel", m{"reason": "why"}), 200)
	j, _ := s.job(id)
	if j.Stage != "confirmed" || j.Progress.Total != 2 || j.Progress.Cancelled != 1 || j.Progress.Remaining != 2 {
		t.Fatalf("%+v", j)
	}
	if l := linkOf(s, a); l == nil || l.ID != id {
		t.Errorf("%+v", l)
	}
	s.status(s.act(s.boss, b, "cancel", m{"reason": "why"}), 200)
	if got := stageOf(id); got != "closed" {
		t.Errorf("all cancelled: %s", got)
	}

	// Cancelling the only part still missing leaves the job received.
	ids = s.acceptedItems(2)
	a, b = ids[0], ids[1]
	id = s.newJob(a, b).ID
	s.setStage(id, "confirmed")
	s.status(s.receive(s.mia, id, map[string]int{a: 2}), 201)
	s.status(s.act(s.boss, b, "cancel", m{"reason": "why"}), 200)
	if got := stageOf(id); got != "received" {
		t.Errorf("nothing missing: %s", got)
	}

	// Closing short, reopening and cancelling move the stage.
	a = s.acceptedItems(1)[0]
	id = s.newJob(a).ID
	s.setStage(id, "confirmed")
	s.status(s.receive(s.mia, id, map[string]int{a: 1}), 201)
	s.inspect(a, 1, 0, 0)
	s.status(s.act(s.boss, a, "close-short", m{"reason": "enough"}), 200)
	if got := stageOf(id); got != "closed" {
		t.Fatalf("closed short: %s", got)
	}
	s.status(s.act(s.boss, a, "reopen", m{"reason": "one more"}), 200)
	if got := stageOf(id); got != "making" {
		t.Fatalf("reopened: %s", got)
	}
	if e := s.jobEvents(id)[0]; e.Action != "set_stage" || !e.Automatic {
		t.Errorf("%+v", e)
	}
	s.status(s.act(s.boss, a, "cancel", m{"reason": "why"}), 200)
	if got := stageOf(id); got != "closed" {
		t.Errorf("cancelled: %s", got)
	}

	// A manager reports for the vendor, but not for the shop.
	a = s.acceptedItems(1)[0]
	id = s.newJob(a).ID
	s.setStage(id, "confirmed")
	s.status(s.do("POST", records(a), s.boss, production(1)), 201)
	inHouse := s.acceptedItems(1)[0]
	s.code(s.do("POST", records(inHouse), s.boss, production(1)), 403, "forbidden")
	s.status(s.act(s.mia, inHouse, "start", nil), 200)
	s.code(s.do("POST", records(inHouse), s.boss, production(1)), 403, "forbidden")
}

func TestOutsourceWorkOrderFilters(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	ids := s.acceptedItems(4)
	no := func(id string) int {
		t.Helper()
		w, _ := s.get(id)
		return w.No
	}
	first := s.newJob(ids[0], ids[1])
	second := s.newJob(ids[2])
	s.status(patchJob(s, s.boss, second.ID, m{"expectedAt": "2099-03-01", "vendor": vendor("Bolt Works")}), 200)
	s.setStage(second.ID, "design_sent")

	list := func(q url.Values) [][]int {
		t.Helper()
		q.Set("limit", "2")
		return s.walk(s.alice, "/work-orders", q)
	}
	s.wantNos("job", list(url.Values{"outsourceJobId": {first.ID}}), no(ids[1]), no(ids[0]))
	s.wantNos("no job", list(url.Values{"outsourceJobId": {"none"}}), no(ids[3]))
	s.wantNos("unknown job", list(url.Values{"outsourceJobId": {"nope"}}))
	s.wantNos("draft", list(url.Values{"outsourceStage": {"draft"}}), no(ids[1]), no(ids[0]))
	s.wantNos("design_sent", list(url.Values{"outsourceStage": {"design_sent"}}), no(ids[2]))
	s.wantNos("no such stage yet", list(url.Values{"outsourceStage": {"ready"}}))
	s.wantNos("both", list(url.Values{"outsourceStage": {"draft"}, "outsourceJobId": {second.ID}}))
	for _, value := range []string{"done", "draft,design_sent"} {
		s.fieldError(s.do("GET", "/work-orders?outsourceStage="+url.QueryEscape(value), s.alice, nil,
			apitest.InvalidRequest()), "outsourceStage", "invalid")
	}

	l := linkOf(s, ids[2])
	if l == nil || l.ID != second.ID || l.No != second.No || l.Stage != "design_sent" || l.VendorName != "Bolt Works" ||
		l.ExpectedAt == nil || *l.ExpectedAt != "2099-03-01" {
		t.Fatalf("%+v", l)
	}
	if l := linkOf(s, ids[0]); l == nil || l.ID != first.ID || l.VendorName != "Acme" || l.ExpectedAt != nil {
		t.Errorf("%+v", l)
	}
	if l := linkOf(s, ids[3]); l != nil {
		t.Errorf("%+v", l)
	}
	var out struct {
		Items []struct {
			ID           string   `json:"id"`
			OutsourceJob *jobLink `json:"outsourceJob"`
		} `json:"items"`
	}
	s.status(s.do("GET", "/work-orders", s.alice, nil), 200).Decode(t, &out)
	want := map[string]string{ids[0]: first.ID, ids[1]: first.ID, ids[2]: second.ID, ids[3]: ""}
	for _, x := range out.Items {
		got := ""
		if x.OutsourceJob != nil {
			got = x.OutsourceJob.ID
		}
		if got != want[x.ID] {
			t.Errorf("%s: job %q, want %q", x.ID, got, want[x.ID])
		}
	}
	if len(out.Items) != 4 {
		t.Errorf("%d work orders", len(out.Items))
	}
}
