package api_test

import (
	"fmt"
	"maps"
	"slices"

	"github.com/team6083/work-orders/internal/testutil/apitest"
)

const jobsPath = "/outsource-jobs"

type outsourceJob struct {
	ID       string `json:"id"`
	Workshop string `json:"workshop"`
	No       int    `json:"no"`
	Vendor   struct {
		Name    string `json:"name"`
		Contact string `json:"contact"`
	} `json:"vendor"`
	Stage      string             `json:"stage"`
	ExpectedAt *string            `json:"expectedAt"`
	StageTimes map[string]*string `json:"stageTimes"`
	Assignee   *ref               `json:"assignee"`
	Note       string             `json:"note"`
	Overdue    bool               `json:"overdue"`
	Progress   struct {
		Total     int `json:"total"`
		Completed int `json:"completed"`
		Cancelled int `json:"cancelled"`
		Remaining int `json:"remaining"`
	} `json:"progress"`
	Version    int         `json:"version"`
	CreatedBy  ref         `json:"createdBy"`
	WorkOrders []workOrder `json:"workOrders"`
}

// acceptedItems makes one order of n work orders, all accepted for milling.
func (s *shop) acceptedItems(n int) []string {
	s.t.Helper()
	items := make([]m, n)
	for i := range items {
		items[i] = item(fmt.Sprintf("Part %d", i+1))
	}
	var ids []string
	for _, wo := range s.order(s.alice, "Batch", items...).WorkOrders {
		s.status(s.act(s.boss, wo.ID, "accept", m{"processId": s.milling}), 200)
		ids = append(ids, wo.ID)
	}
	return ids
}

func (s *shop) newJob(ids ...string) outsourceJob {
	s.t.Helper()
	body := m{"vendor": m{"name": "Acme"}}
	if len(ids) > 0 {
		body["workOrderIds"] = ids
	}
	var out outsourceJob
	s.status(s.do("POST", jobsPath, s.boss, body), 201).Decode(s.t, &out)
	return out
}

// job returns a job and its ETag.
func (s *shop) job(id string) (outsourceJob, string) {
	s.t.Helper()
	r := s.status(s.do("GET", jobsPath+"/"+id, s.admin, nil), 200)
	var out outsourceJob
	r.Decode(s.t, &out)
	return out, etag(r)
}

// jobAct runs an action on a job with the current ETag. A nil map sends no body.
func (s *shop) jobAct(token, id, action string, body any) *apitest.Resp {
	s.t.Helper()
	if x, ok := body.(m); ok && x == nil {
		body = nil
	}
	_, tag := s.job(id)
	return s.do("POST", jobsPath+"/"+id+"/"+action, token, body, apitest.IfMatch(tag))
}

func (s *shop) setStage(id, stage string) outsourceJob {
	s.t.Helper()
	var out outsourceJob
	s.status(s.jobAct(s.boss, id, "set-stage", m{"stage": stage}), 200).Decode(s.t, &out)
	return out
}

// receive takes parts of the work orders of a job. It does not fail the test,
// so that it can be called from several goroutines.
func (s *shop) receive(token, id string, quantities map[string]int) *apitest.Resp {
	s.t.Helper()
	var items []m
	for _, wo := range slices.Sorted(maps.Keys(quantities)) {
		items = append(items, m{"workOrderId": wo, "quantity": quantities[wo]})
	}
	return s.do("POST", jobsPath+"/"+id+"/receive", token, m{"items": items})
}

// inspect adds an inspection record to a work order.
func (s *shop) inspect(id string, passed, rework, scrapped int) {
	s.t.Helper()
	s.status(s.do("POST", "/work-orders/"+id+"/records", s.admin, inspection(passed, rework, scrapped)), 201)
}

// jobEvents returns the newest events of a job.
func (s *shop) jobEvents(id string) []event {
	s.t.Helper()
	var out struct {
		Items []event `json:"items"`
	}
	s.status(s.do("GET", jobsPath+"/"+id+"/events", s.admin, nil), 200).Decode(s.t, &out)
	return out.Items
}
