package api_test

import (
	"slices"
	"sync"
	"testing"

	"github.com/team6083/work-orders/internal/testutil/apitest"
)

// flowStageTimes are the fields of stageTimes in the order of their stages.
var flowStageTimes = []string{
	"designSentAt", "quotedAt", "confirmedAt", "materialSentAt", "startedAt", "readyAt", "receivedAt",
}

// wantStage checks the stage and which of the stage times are filled.
func (s *shop) wantStage(job outsourceJob, stage string, filled ...string) {
	s.t.Helper()
	var got []string
	for _, f := range flowStageTimes {
		at, ok := job.StageTimes[f]
		if !ok {
			s.t.Fatalf("stageTimes lacks %s: %v", f, job.StageTimes)
		}
		if at != nil {
			got = append(got, f)
		}
	}
	if job.Stage != stage || !slices.Equal(got, filled) {
		s.t.Fatalf("stage %s %v, want %s %v", job.Stage, got, stage, filled)
	}
}

func (s *shop) wantProgress(job outsourceJob, total, completed, cancelled, remaining int) {
	s.t.Helper()
	p := job.Progress
	if p.Total != total || p.Completed != completed || p.Cancelled != cancelled || p.Remaining != remaining ||
		len(job.WorkOrders) != total {
		s.t.Fatalf("progress %+v with %d work orders, want %d %d %d %d",
			p, len(job.WorkOrders), total, completed, cancelled, remaining)
	}
}

// jobOf is the id of the job a work order says it is in, "" for none.
func (s *shop) jobOf(id string) string {
	s.t.Helper()
	var out struct {
		OutsourceJob *struct {
			ID string `json:"id"`
		} `json:"outsourceJob"`
	}
	s.status(s.do("GET", "/work-orders/"+id, s.admin, nil), 200).Decode(s.t, &out)
	if out.OutsourceJob == nil {
		return ""
	}
	return out.OutsourceJob.ID
}

// wantWork checks the status of work orders and the job they are in.
func (s *shop) wantWork(status, jobID string, ids ...string) {
	s.t.Helper()
	for _, id := range ids {
		if wo, _ := s.get(id); wo.Status != status || s.jobOf(id) != jobID {
			s.t.Fatalf("work order %d: %s in job %q, want %s in %q", wo.No, wo.Status, s.jobOf(id), status, jobID)
		}
	}
}

// eventTrail lists actions oldest first, automatic ones marked with a star.
func eventTrail(events []event) []string {
	var out []string
	for _, e := range events {
		if e.Automatic {
			e.Action += "*"
		}
		out = append(out, e.Action)
	}
	slices.Reverse(out)
	return out
}

func eventFields(e event) []string {
	var out []string
	for _, c := range e.Changes {
		out = append(out, c.Field)
	}
	return out
}

// received takes parts that must be accepted and returns the job afterwards
// and the ids of the records.
func (s *shop) received(token, id string, quantities map[string]int) (outsourceJob, []string) {
	s.t.Helper()
	var out struct {
		Items        []record     `json:"items"`
		OutsourceJob outsourceJob `json:"outsourceJob"`
	}
	s.status(s.receive(token, id, quantities), 201).Decode(s.t, &out)
	var ids []string
	for _, x := range out.Items {
		ids = append(ids, x.ID)
	}
	return out.OutsourceJob, ids
}

// voidOnWork voids a record with the current ETag of its work order.
func (s *shop) voidOnWork(id, recordID string) {
	s.t.Helper()
	_, tag := s.get(id)
	s.status(s.do("POST", "/work-orders/"+id+"/records/"+recordID+"/void", s.admin,
		m{"reason": "Miscounted"}, apitest.IfMatch(tag)), 200)
}

func TestOutsourceFromDraftToClosed(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	ids := s.acceptedItems(3)

	r := s.status(s.do("POST", jobsPath, s.boss, m{"vendor": m{"name": "Acme"}, "workOrderIds": ids}), 201)
	var job outsourceJob
	r.Decode(t, &job)
	if r.Header.Get("Location") != "/api/v1/outsource-jobs/"+job.ID || etag(r) != `"1"` || job.Version != 1 ||
		job.Workshop != "main" || job.No != 1 || job.Vendor.Name != "Acme" || job.Vendor.Contact != "" ||
		job.ExpectedAt != nil || job.Note != "" || job.Overdue || job.CreatedBy.ID != "boss" ||
		job.Assignee == nil || job.Assignee.ID != "boss" {
		t.Fatalf("%v %s", r.Header, r.Body)
	}
	s.wantStage(job, "draft")
	s.wantProgress(job, 3, 0, 0, 6)
	for i, wo := range job.WorkOrders {
		if wo.ID != ids[i] || wo.Status != "accepted" || wo.Fulfillment != "outsourced" {
			t.Fatalf("%+v", wo)
		}
	}

	r = s.status(s.jobAct(s.boss, job.ID, "set-stage", m{"stage": "confirmed"}), 200)
	r.Decode(t, &job)
	if etag(r) != `"2"` || job.Version != 2 {
		t.Fatalf("%v %s", r.Header, r.Body)
	}
	s.wantStage(job, "confirmed", "confirmedAt")
	for _, wo := range job.WorkOrders {
		if wo.Status != "in_progress" || wo.StatusReason != nil || wo.Assignee == nil || wo.Assignee.ID != "boss" {
			t.Fatalf("%+v", wo)
		}
	}

	r = s.status(s.receive(s.mia, job.ID, map[string]int{ids[0]: 2, ids[1]: 2, ids[2]: 2}), 201)
	if r.Header.Get("Location") != "" || etag(r) != "" {
		t.Errorf("headers: %v", r.Header)
	}
	var got struct {
		Items        []record     `json:"items"`
		OutsourceJob outsourceJob `json:"outsourceJob"`
	}
	r.Decode(t, &got)
	if len(got.Items) != 3 {
		t.Fatalf("%s", r.Body)
	}
	for _, x := range got.Items {
		if x.Kind != "production" || x.Quantity == nil || *x.Quantity != 2 || x.CreatedBy.ID != "mia" || x.WorkOrder != nil {
			t.Errorf("%+v", x)
		}
	}
	job = got.OutsourceJob
	s.wantStage(job, "received", "confirmedAt", "receivedAt")
	s.wantProgress(job, 3, 0, 0, 0)
	if job.Version != 3 {
		t.Errorf("version %d", job.Version)
	}

	for _, id := range ids {
		s.inspect(id, 2, 0, 0)
	}
	job, tag := s.job(job.ID)
	s.wantStage(job, "closed", "confirmedAt", "receivedAt")
	s.wantProgress(job, 3, 3, 0, 0)
	if tag != `"4"` {
		t.Errorf("ETag %s", tag)
	}
	s.wantWork("completed", job.ID, ids...)

	events := s.jobEvents(job.ID)
	s.wantStrings("job events", eventTrail(events), "create", "confirm", "set_stage*", "set_stage*")
	if t.Failed() {
		return
	}
	closed, receivedEvent, confirm, create := events[0], events[1], events[2], events[3]
	if closed.ObjectType != "outsource_job" || closed.ObjectID != job.ID || closed.Actor.ID != "root" ||
		receivedEvent.Actor.ID != "mia" || confirm.Actor.ID != "boss" || create.Actor.ID != "boss" {
		t.Errorf("events: %+v", events)
	}
	if c := closed.Changes; len(c) != 1 || c[0].Field != "stage" || c[0].From != "received" || c[0].To != "closed" {
		t.Errorf("closed: %+v", closed)
	}
	members := 0
	for _, c := range create.Changes {
		if c.Field == "workOrderIds" && c.From == nil && slices.Contains(ids, c.To.(string)) {
			members++
		}
	}
	if members != 3 || !slices.Contains(eventFields(create), "vendor.name") {
		t.Errorf("create: %+v", create)
	}
	for _, id := range ids {
		s.wantStrings("work events", eventTrail(s.events(id)),
			"create", "accept", "update*", "start*", "record_add", "record_add", "complete*")
	}
	for _, action := range []string{"outsource_job_create", "outsource_job_confirm"} {
		if n := len(s.auditLines(`"action":"`+action+`"`, `"actor":"boss"`, job.ID)); n != 1 {
			t.Errorf("%s: %d records", action, n)
		}
	}
}

func TestOutsourceEveryStage(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	ids := s.acceptedItems(1)
	job := s.newJob(ids...)
	s.wantStage(job, "draft")

	steps := []string{"design_sent", "quoted", "confirmed", "material_sent", "making", "ready"}
	for i, stage := range steps {
		before := job.StageTimes
		job = s.setStage(job.ID, stage)
		s.wantStage(job, stage, flowStageTimes[:i+1]...)
		for _, f := range flowStageTimes[:i] {
			if *job.StageTimes[f] != *before[f] {
				t.Errorf("%s changed at %s", f, stage)
			}
		}
	}
	full := job.StageTimes

	// Going back keeps the time of the stage and clears the later ones.
	job = s.setStage(job.ID, "material_sent")
	s.wantStage(job, "material_sent", flowStageTimes[:4]...)
	for _, f := range flowStageTimes[:4] {
		if *job.StageTimes[f] != *full[f] {
			t.Errorf("%s changed going back", f)
		}
	}
	job = s.setStage(job.ID, "ready")
	s.wantStage(job, "ready", "designSentAt", "quotedAt", "confirmedAt", "materialSentAt", "readyAt")
	job, _ = s.received(s.mia, job.ID, map[string]int{ids[0]: 2})
	s.wantStage(job, "received", "designSentAt", "quotedAt", "confirmedAt", "materialSentAt", "readyAt", "receivedAt")
	s.inspect(ids[0], 2, 0, 0)
	job, _ = s.job(job.ID)
	s.wantStage(job, "closed", "designSentAt", "quotedAt", "confirmedAt", "materialSentAt", "readyAt", "receivedAt")

	// Skipped stages stay null, also after going back over them.
	other := s.newJob(s.acceptedItems(1)...)
	other = s.setStage(other.ID, "quoted")
	s.wantStage(other, "quoted", "quotedAt")
	other = s.setStage(other.ID, "design_sent")
	s.wantStage(other, "design_sent", "designSentAt")
	other = s.setStage(other.ID, "quoted")
	s.wantStage(other, "quoted", "designSentAt", "quotedAt")
	other = s.setStage(other.ID, "confirmed")
	other = s.setStage(other.ID, "making")
	s.wantStage(other, "making", "designSentAt", "quotedAt", "confirmedAt", "startedAt")
	other = s.setStage(other.ID, "draft")
	s.wantStage(other, "draft")
}

func TestOutsourceStageRules(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	ids := s.acceptedItems(1)
	job := s.newJob(ids...)
	path := jobsPath + "/" + job.ID + "/set-stage"

	for _, stage := range []string{"material_sent", "making", "ready"} {
		s.code(s.jobAct(s.boss, job.ID, "set-stage", m{"stage": stage}), 409, "invalid_transition")
	}
	_, tag := s.job(job.ID)
	for _, stage := range []string{"received", "closed", "cancelled", "shipped"} {
		s.fieldError(s.do("POST", path, s.boss, m{"stage": stage},
			apitest.IfMatch(tag), apitest.InvalidRequest()), "stage", "invalid")
	}
	s.code(s.do("POST", path, s.boss, m{"stage": "quoted"}, apitest.InvalidRequest()), 428, "if_match_required")
	s.code(s.do("POST", path, s.boss, m{"stage": "quoted"}, apitest.IfMatch(`"9"`)), 412, "version_conflict")

	// The current stage again changes nothing.
	events := len(s.jobEvents(job.ID))
	if r := s.status(s.jobAct(s.boss, job.ID, "set-stage", m{"stage": "draft"}), 200); etag(r) != tag {
		t.Fatalf("ETag %s, want %s", etag(r), tag)
	}
	if n := len(s.jobEvents(job.ID)); n != events {
		t.Fatalf("%d events after a no-op", n)
	}

	// An expected date can come with a stage, or on its own.
	var out outsourceJob
	r := s.status(s.jobAct(s.boss, job.ID, "set-stage", m{"stage": "quoted", "expectedAt": "2099-01-05"}), 200)
	r.Decode(t, &out)
	e := s.jobEvents(job.ID)[0]
	if etag(r) != `"2"` || out.Stage != "quoted" || out.ExpectedAt == nil || *out.ExpectedAt != "2099-01-05" ||
		e.Action != "set_stage" || e.Automatic || len(s.jobEvents(job.ID)) != events+1 {
		t.Fatalf("%s %+v", r.Body, e)
	}
	s.wantStrings("changes", eventFields(e), "stage", "expectedAt")

	r = s.status(s.jobAct(s.boss, job.ID, "set-stage", m{"stage": "quoted", "expectedAt": "2099-02-01"}), 200)
	r.Decode(t, &out)
	e = s.jobEvents(job.ID)[0]
	if etag(r) != `"3"` || out.ExpectedAt == nil || *out.ExpectedAt != "2099-02-01" || e.Action != "update" {
		t.Fatalf("%s %+v", r.Body, e)
	}
	s.wantStrings("changes", eventFields(e), "expectedAt")
	r = s.status(s.jobAct(s.boss, job.ID, "set-stage", m{"stage": "quoted", "expectedAt": "2099-02-01"}), 200)
	if etag(r) != `"3"` {
		t.Fatalf("ETag %s", etag(r))
	}

	// Nothing moves out of received or closed.
	s.setStage(job.ID, "confirmed")
	s.received(s.mia, job.ID, map[string]int{ids[0]: 2})
	refused := func(stage string) {
		t.Helper()
		before, tag := s.job(job.ID)
		for _, to := range []string{"draft", "quoted", "confirmed", "making", "ready"} {
			s.code(s.jobAct(s.boss, job.ID, "set-stage", m{"stage": to}), 409, "invalid_transition")
		}
		if after, now := s.job(job.ID); before.Stage != stage || after.Stage != stage || now != tag {
			t.Fatalf("%s then %s, want %s", before.Stage, after.Stage, stage)
		}
	}
	refused("received")
	s.inspect(ids[0], 2, 0, 0)
	refused("closed")
}

func TestOutsourceConfirmChecks(t *testing.T) {
	t.Parallel()
	s := newShop(t)

	empty := s.newJob()
	s.code(s.jobAct(s.boss, empty.ID, "set-stage", m{"stage": "confirmed"}), 409, "job_empty")
	if job, tag := s.job(empty.ID); job.Stage != "draft" || tag != `"1"` || job.WorkOrders == nil || len(job.WorkOrders) != 0 {
		t.Fatalf("%+v %s", job, tag)
	}

	ready := s.acceptedItems(1)[0]
	var bare []string
	for _, wo := range s.order(s.alice, "Bare", item("a"), item("b")).WorkOrders {
		s.status(s.act(s.boss, wo.ID, "accept", nil), 200)
		bare = append(bare, wo.ID)
	}
	job := s.newJob(ready, bare[0], bare[1])
	_, tag := s.job(job.ID)
	events, workEvents := s.count("outsourceJobEvents"), s.count("workOrderEvents")

	r := s.code(s.jobAct(s.boss, job.ID, "set-stage", m{"stage": "confirmed"}), 409, "process_required")
	var failed struct {
		Error struct {
			Details struct {
				Items []struct {
					ID   string `json:"id"`
					Code string `json:"code"`
				} `json:"items"`
			} `json:"details"`
		} `json:"error"`
	}
	r.Decode(t, &failed)
	var missing []string
	for _, x := range failed.Error.Details.Items {
		if x.Code != "process_required" {
			t.Errorf("%+v", x)
		}
		missing = append(missing, x.ID)
	}
	want := slices.Clone(bare)
	slices.Sort(want)
	slices.Sort(missing)
	s.wantStrings("missing a process", missing, want...)
	if after, now := s.job(job.ID); after.Stage != "draft" || now != tag ||
		s.count("outsourceJobEvents") != events || s.count("workOrderEvents") != workEvents {
		t.Fatalf("something changed: %+v %s", after, now)
	}
	s.wantWork("accepted", job.ID, ready, bare[0], bare[1])

	// Only work without an assignee gets the one of the job.
	s.status(s.patch(s.boss, ready, m{"assigneeId": "mia"}), 200)
	for _, id := range bare {
		s.status(s.patch(s.boss, id, m{"processId": s.milling}), 200)
	}
	s.setStage(job.ID, "confirmed")
	for id, assignee := range map[string]string{ready: "mia", bare[0]: "boss", bare[1]: "boss"} {
		if wo, _ := s.get(id); wo.Status != "in_progress" || wo.Assignee == nil || wo.Assignee.ID != assignee {
			t.Errorf("assignee of %d: %+v, want %s", wo.No, wo.Assignee, assignee)
		}
	}

	// A job nobody is assigned to assigns nobody.
	id := s.acceptedItems(1)[0]
	var unassigned outsourceJob
	s.status(s.do("POST", jobsPath, s.boss,
		m{"vendor": m{"name": "Acme"}, "workOrderIds": []string{id}, "assigneeId": nil}), 201).Decode(t, &unassigned)
	s.setStage(unassigned.ID, "confirmed")
	if wo, _ := s.get(id); unassigned.Assignee != nil || wo.Status != "in_progress" || wo.Assignee != nil {
		t.Errorf("%+v %+v", unassigned.Assignee, wo.Assignee)
	}
}

func TestOutsourceRevert(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	ids := s.acceptedItems(3)
	job := s.newJob(ids...)
	s.setStage(job.ID, "quoted")
	s.setStage(job.ID, "confirmed")
	s.setStage(job.ID, "making")

	back := s.setStage(job.ID, "quoted")
	s.wantStage(back, "quoted", "quotedAt")
	s.wantProgress(back, 3, 0, 0, 6)
	s.wantWork("accepted", job.ID, ids...)
	for _, id := range ids {
		if e := s.events(id)[0]; e.Action != "revert" || !e.Automatic || e.Actor.ID != "boss" {
			t.Errorf("work event: %+v", e)
		}
	}
	if e := s.jobEvents(job.ID)[0]; e.Action != "revert" || e.Automatic || e.Actor.ID != "boss" {
		t.Errorf("job event: %+v", e)
	}
	if n := len(s.auditLines(`"action":"outsource_job_revert"`, `"actor":"boss"`, job.ID)); n != 1 {
		t.Errorf("%d audit records", n)
	}

	// Records keep the job confirmed until they are voided.
	s.setStage(job.ID, "confirmed")
	_, records := s.received(s.mia, job.ID, map[string]int{ids[0]: 1})
	refused := func() {
		t.Helper()
		_, tag := s.job(job.ID)
		s.code(s.jobAct(s.boss, job.ID, "set-stage", m{"stage": "quoted"}), 409, "invalid_transition")
		if after, now := s.job(job.ID); after.Stage != "confirmed" || now != tag {
			t.Fatalf("%s %s", after.Stage, now)
		}
		s.wantWork("in_progress", job.ID, ids[1], ids[2])
	}
	refused()
	s.voidOnWork(ids[0], records[0])

	// So does work closed short, which has no records.
	s.status(s.act(s.boss, ids[0], "close-short", m{"reason": "Enough"}), 200)
	refused()
	s.status(s.act(s.boss, ids[0], "reopen", m{"reason": "Not enough"}), 200)

	// Cancelled work stays in a confirmed job and leaves it on the way back.
	s.status(s.act(s.boss, ids[0], "cancel", m{"reason": "Not needed"}), 200)
	current, _ := s.job(job.ID)
	s.wantStage(current, "confirmed", "quotedAt", "confirmedAt")
	s.wantProgress(current, 3, 0, 1, 4)
	s.wantWork("cancelled", job.ID, ids[0])

	back = s.setStage(job.ID, "draft")
	s.wantStage(back, "draft")
	s.wantProgress(back, 2, 0, 0, 4)
	s.wantWork("cancelled", "", ids[0])
	s.wantWork("accepted", job.ID, ids[1], ids[2])
	if e := s.events(ids[0])[0]; e.Action != "update" || !e.Automatic || !slices.Contains(eventFields(e), "outsourceJobId") {
		t.Errorf("work event: %+v", e)
	}
	e := s.jobEvents(job.ID)[0]
	if e.Action != "revert" || !slices.Contains(eventFields(e), "stage") {
		t.Fatalf("job event: %+v", e)
	}
	left := 0
	for _, c := range e.Changes {
		if c.Field == "workOrderIds" && c.From == ids[0] && c.To == nil {
			left++
		}
	}
	if left != 1 {
		t.Errorf("job event: %+v", e)
	}
}

func TestOutsourceReceiveAndRework(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	ids := s.acceptedItems(2)
	job := s.newJob(ids...)
	s.setStage(job.ID, "confirmed")

	// Two receipts.
	job, _ = s.received(s.mia, job.ID, map[string]int{ids[0]: 2, ids[1]: 1})
	s.wantStage(job, "confirmed", "confirmedAt")
	s.wantProgress(job, 2, 0, 0, 1)
	if job.Version != 2 {
		t.Errorf("version %d after a receipt that changes no stage", job.Version)
	}
	job, _ = s.received(s.boss, job.ID, map[string]int{ids[1]: 1})
	s.wantStage(job, "received", "confirmedAt", "receivedAt")

	// Rework sends the job back to the vendor.
	s.inspect(ids[0], 0, 2, 0)
	job, _ = s.job(job.ID)
	s.wantStage(job, "making", "confirmedAt", "startedAt")
	s.wantProgress(job, 2, 0, 0, 2)
	if e := s.jobEvents(job.ID)[0]; e.Action != "set_stage" || !e.Automatic {
		t.Errorf("%+v", e)
	}
	started := *job.StageTimes["startedAt"]

	job, _ = s.received(s.mia, job.ID, map[string]int{ids[0]: 2})
	s.wantStage(job, "received", "confirmedAt", "startedAt", "receivedAt")
	if *job.StageTimes["startedAt"] != started {
		t.Error("startedAt changed")
	}
	s.inspect(ids[0], 2, 0, 0)
	job, _ = s.job(job.ID)
	s.wantStage(job, "received", "confirmedAt", "startedAt", "receivedAt")
	s.wantProgress(job, 2, 1, 0, 0)
	s.inspect(ids[1], 2, 0, 0)
	job, _ = s.job(job.ID)
	s.wantStage(job, "closed", "confirmedAt", "startedAt", "receivedAt")
	s.wantProgress(job, 2, 2, 0, 0)
}

func TestOutsourceVoidMovesStage(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	id := s.acceptedItems(1)[0]
	job := s.newJob(id)
	s.setStage(job.ID, "confirmed")
	job, records := s.received(s.mia, job.ID, map[string]int{id: 2})
	s.wantStage(job, "received", "confirmedAt", "receivedAt")
	var check record
	s.status(s.do("POST", "/work-orders/"+id+"/records", s.admin, inspection(2, 0, 0)), 201).Decode(t, &check)
	job, _ = s.job(job.ID)
	s.wantStage(job, "closed", "confirmedAt", "receivedAt")

	// Without the inspection everything is here again, unchecked.
	s.voidOnWork(id, check.ID)
	job, _ = s.job(job.ID)
	s.wantStage(job, "received", "confirmedAt", "receivedAt")
	s.wantProgress(job, 1, 0, 0, 0)

	// Without the receipt the vendor still has to make the parts.
	s.voidOnWork(id, records[0])
	job, _ = s.job(job.ID)
	s.wantStage(job, "making", "confirmedAt", "startedAt")
	s.wantProgress(job, 1, 0, 0, 2)
	s.wantWork("in_progress", job.ID, id)
	s.wantStrings("job events", eventTrail(s.jobEvents(job.ID)),
		"create", "confirm", "set_stage*", "set_stage*", "set_stage*", "set_stage*")
}

func TestOutsourceCancel(t *testing.T) {
	t.Parallel()
	s := newShop(t)

	// Before confirmation no reason is needed.
	ids := s.acceptedItems(2)
	job := s.newJob(ids...)
	var out outsourceJob
	s.status(s.jobAct(s.boss, job.ID, "cancel", nil), 200).Decode(t, &out)
	s.wantStage(out, "cancelled")
	s.wantProgress(out, 0, 0, 0, 0)
	s.wantWork("accepted", "", ids...)
	for _, id := range ids {
		wo, _ := s.get(id)
		e := s.events(id)[0]
		if wo.Fulfillment != "outsourced" || e.Action != "update" || !e.Automatic {
			t.Errorf("%s %+v", wo.Fulfillment, e)
		}
	}
	if e := s.jobEvents(job.ID)[0]; e.Action != "cancel" || e.Reason != nil || e.Automatic ||
		!slices.Contains(eventFields(e), "stage") || !slices.Contains(eventFields(e), "workOrderIds") {
		t.Errorf("%+v", e)
	}
	if n := len(s.auditLines(`"action":"outsource_job_cancel"`, `"actor":"boss"`, job.ID)); n != 1 {
		t.Errorf("%d audit records", n)
	}
	s.code(s.jobAct(s.boss, job.ID, "cancel", m{"reason": "Again"}), 409, "invalid_transition")
	s.code(s.jobAct(s.boss, job.ID, "set-stage", m{"stage": "draft"}), 409, "invalid_transition")
	s.code(s.jobAct(s.boss, job.ID, "set-stage", m{"stage": "confirmed"}), 409, "invalid_transition")

	// The work can go to another job.
	job = s.newJob(ids...)
	s.setStage(job.ID, "confirmed")

	// After confirmation a reason is needed.
	s.fieldError(s.jobAct(s.boss, job.ID, "cancel", nil), "reason", "required")
	s.fieldError(s.jobAct(s.boss, job.ID, "cancel", m{}), "reason", "required")
	s.fieldError(s.jobAct(s.boss, job.ID, "cancel", m{"reason": " "}), "reason", "required")

	_, records := s.received(s.mia, job.ID, map[string]int{ids[0]: 1})
	refused := func() {
		t.Helper()
		_, tag := s.job(job.ID)
		s.code(s.jobAct(s.boss, job.ID, "cancel", m{"reason": "Too slow"}), 409, "invalid_transition")
		if after, now := s.job(job.ID); after.Stage != "confirmed" || now != tag {
			t.Fatalf("%s %s", after.Stage, now)
		}
		s.wantWork("in_progress", job.ID, ids[1])
	}
	refused()
	s.voidOnWork(ids[0], records[0])
	s.status(s.act(s.boss, ids[0], "close-short", m{"reason": "Enough"}), 200)
	refused()
	s.status(s.act(s.boss, ids[0], "reopen", m{"reason": "Not enough"}), 200)

	// Cancelled work stays with the cancelled job.
	s.status(s.act(s.boss, ids[0], "cancel", m{"reason": "Not needed"}), 200)
	s.status(s.jobAct(s.boss, job.ID, "cancel", m{"reason": "Too slow"}), 200).Decode(t, &out)
	s.wantStage(out, "cancelled", "confirmedAt")
	s.wantProgress(out, 1, 0, 1, 0)
	s.wantWork("cancelled", job.ID, ids[0])
	s.wantWork("accepted", "", ids[1])
	if e := s.events(ids[1])[0]; e.Action != "revert" || !e.Automatic {
		t.Errorf("work event: %+v", e)
	}
	if e := s.jobEvents(job.ID)[0]; e.Action != "cancel" || e.Reason == nil || *e.Reason != "Too slow" {
		t.Errorf("job event: %+v", e)
	}

	// A closed job cannot be cancelled.
	id := s.acceptedItems(1)[0]
	closed := s.newJob(id)
	s.setStage(closed.ID, "confirmed")
	s.received(s.mia, closed.ID, map[string]int{id: 2})
	s.inspect(id, 2, 0, 0)
	s.code(s.jobAct(s.boss, closed.ID, "cancel", nil), 409, "invalid_transition")
}

// Receipts of one job at the same time all count, and the last one is noticed
// whichever it is.
func TestOutsourceConcurrentReceive(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	for round := range 3 {
		ids := s.acceptedItems(6)
		job := s.newJob(ids...)
		s.setStage(job.ID, "confirmed")

		// Two receipts of one part for every work order.
		out := make([]*apitest.Resp, 2*len(ids))
		var wg sync.WaitGroup
		for i := range out {
			wg.Go(func() {
				out[i] = s.receive(s.mia, job.ID, map[string]int{ids[i%len(ids)]: 1})
			})
		}
		wg.Wait()
		for _, r := range out {
			s.status(r, 201)
		}

		job, tag := s.job(job.ID)
		s.wantStage(job, "received", "confirmedAt", "receivedAt")
		s.wantProgress(job, len(ids), 0, 0, 0)
		for _, wo := range job.WorkOrders {
			if wo.Counts["produced"] != 2 || wo.Counts["awaitingInspection"] != 2 {
				t.Fatalf("round %d: %+v", round, wo.Counts)
			}
		}
		if tag != `"3"` {
			t.Errorf("round %d: ETag %s", round, tag)
		}
		s.wantStrings("job events", eventTrail(s.jobEvents(job.ID)), "create", "confirm", "set_stage*")
	}
	if n := s.count("workOrderRecords"); n != 36 {
		t.Errorf("%d records", n)
	}
}

func TestOutsourceReceiveRefusals(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	ids := s.acceptedItems(3)
	job := s.newJob(ids[0], ids[1])
	s.code(s.receive(s.mia, job.ID, map[string]int{ids[0]: 1}), 409, "invalid_transition")

	s.setStage(job.ID, "confirmed")
	s.status(s.act(s.boss, ids[1], "cancel", m{"reason": "Not needed"}), 200)
	path := jobsPath + "/" + job.ID + "/receive"
	one := func(id string, quantity int) m { return m{"workOrderId": id, "quantity": quantity} }
	for _, tc := range []struct {
		items       []m
		field, code string
	}{
		{[]m{one(ids[0], 1), one(ids[0], 1)}, "items[1].workOrderId", "duplicate"},
		{[]m{one(ids[0], 1), one(ids[2], 1)}, "items[1].workOrderId", "not_found"},
		{[]m{one(ids[0], 1), one("nope", 1)}, "items[1].workOrderId", "not_found"},
		{[]m{one(ids[0], 0)}, "items[0].quantity", "out_of_range"},
	} {
		s.fieldError(s.do("POST", path, s.mia, m{"items": tc.items}, apitest.InvalidRequest()), tc.field, tc.code)
	}
	s.code(s.do("POST", path, s.mia, m{"items": []m{}}, apitest.InvalidRequest()), 400, "invalid_request")

	// One work order that takes no parts keeps those of the others out.
	r := s.code(s.receive(s.mia, job.ID, map[string]int{ids[0]: 1, ids[1]: 1}), 409, "invalid_transition")
	s.wantStrings("refused", refusedItems(t, r), ids[1]+" invalid_transition")
	if n := s.count("workOrderRecords"); n != 0 {
		t.Errorf("%d records after refused receipts", n)
	}
}
