package api_test

import (
	"strings"
	"testing"

	"github.com/team6083/work-orders/internal/testutil/apitest"
)

// processNames lists the names GET returns for path, in order.
func (w *world) processNames(path string) []string {
	w.t.Helper()
	var out struct {
		Items []struct {
			Name string `json:"name"`
		} `json:"items"`
	}
	w.status(w.do("GET", path, w.user("reader"), nil), 200).Decode(w.t, &out)
	var names []string
	for _, p := range out.Items {
		names = append(names, p.Name)
	}
	return names
}

func TestProcessLifecycle(t *testing.T) {
	w := newWorld(t, nil)
	if got := w.status(w.do("GET", processesPath, w.user("reader"), nil), 200); strings.TrimSpace(string(got.Body)) != `{"items":[]}` {
		t.Fatalf("new install: %s", got.Body)
	}

	r := w.status(w.do("POST", processesPath, w.admin, m{"name": "Milling", "sortOrder": 2}), 201)
	milling := r.JSON(t)
	path := processesPath + "/" + milling["id"].(string)
	if r.Header.Get("Location") != "/api/v1"+path || etag(r) != `"1"` || milling["status"] != "active" ||
		milling["sortOrder"] != float64(2) || milling["version"] != float64(1) {
		t.Fatalf("%v %s", r.Header, r.Body)
	}
	turning := w.status(w.do("POST", processesPath, w.admin, m{"name": "Turning"}), 201).JSON(t)
	w.status(w.do("POST", processesPath, w.admin, m{"name": "bending", "sortOrder": 2}), 201)
	w.wantStrings("sorted by sortOrder, then name", w.processNames(processesPath), "Turning", "bending", "Milling")

	// Names are unique without regard to case, on create and on rename.
	w.code(w.do("POST", processesPath, w.admin, m{"name": "MILLING"}), 409, "process_exists")
	w.code(w.do("PATCH", processesPath+"/"+turning["id"].(string), w.admin, m{"name": "milling"}, apitest.IfMatch(`"1"`)),
		409, "process_exists")
	// Changing only the case of the own name is allowed.
	r = w.status(w.do("PATCH", path, w.admin, m{"name": "MILLING"}, apitest.IfMatch(`"1"`)), 200)
	if etag(r) != `"2"` || r.JSON(t)["name"] != "MILLING" {
		t.Fatalf("%s", r.Body)
	}

	w.status(w.do("PATCH", path, w.admin, m{"status": "retired"}, apitest.IfMatch(`"2"`)), 200)
	w.wantStrings("retired", w.processNames(processesPath+"?status=retired"), "MILLING")
	w.wantStrings("active", w.processNames(processesPath+"?status=active"), "Turning", "bending")
	r = w.status(w.do("PATCH", path, w.admin, m{"status": "active", "sortOrder": -1}, apitest.IfMatch(`"3"`)), 200)
	if etag(r) != `"4"` {
		t.Fatalf("%s", r.Body)
	}
	w.wantStrings("reactivated", w.processNames(processesPath), "MILLING", "Turning", "bending")

	// A change that changes nothing keeps the version and writes no record,
	// but still needs the current ETag.
	before := len(w.auditLines(`"action":"process_update"`))
	r = w.status(w.do("PATCH", path, w.admin, m{"name": "MILLING", "status": "active", "sortOrder": -1},
		apitest.IfMatch(`"4"`)), 200)
	w.status(w.do("PATCH", path, w.admin, m{}, apitest.IfMatch(`"4"`)), 200)
	if etag(r) != `"4"` || len(w.auditLines(`"action":"process_update"`)) != before || before != 3 {
		t.Fatalf("no-op: %s, %d records before", etag(r), before)
	}
	w.code(w.do("PATCH", path, w.admin, m{}, apitest.IfMatch(`"3"`)), 412, "version_conflict")

	w.code(w.do("PATCH", path, w.admin, m{}, apitest.InvalidRequest()), 428, "if_match_required")
	w.fieldError(w.do("PATCH", path, w.admin, m{}, apitest.IfMatch("4"), apitest.InvalidRequest()), "If-Match", "invalid")
	w.code(w.do("PATCH", processesPath+"/nope", w.admin, m{}, apitest.IfMatch(`"1"`)), 404, "not_found")

	if len(w.auditLines(`"action":"process_create"`, `"actor":"root"`)) != 3 {
		t.Errorf("create records: %v", w.auditLines(`"action":"process_create"`))
	}
	rename := w.auditLines(`"action":"process_update"`, `"objectType":"process"`, `{"field":"name","from":"Milling","to":"MILLING"}`)
	if len(rename) != 1 {
		t.Errorf("rename record: %v", w.auditLines(`"action":"process_update"`))
	}
}

func TestProcessValidation(t *testing.T) {
	w := newWorld(t, nil)
	post := func(body m, opts ...apitest.CallOption) *apitest.Resp {
		return w.do("POST", processesPath, w.admin, body, opts...)
	}
	w.fieldError(post(m{}, apitest.InvalidRequest()), "name", "required")
	w.fieldError(post(m{"name": " x"}, apitest.InvalidRequest()), "name", "surrounding_whitespace")
	w.fieldError(post(m{"name": strings.Repeat("x", 51)}, apitest.InvalidRequest()), "name", "too_long")
	w.fieldError(post(m{"name": "x", "status": "retired"}, apitest.InvalidRequest()), "status", "unknown_field")
	w.fieldError(post(m{"name": "x", "sortOrder": int64(1) << 40}, apitest.InvalidRequest()), "sortOrder", "invalid")
	p := w.status(post(m{"name": strings.Repeat("銑", 50)}), 201).JSON(t)

	path := processesPath + "/" + p["id"].(string)
	w.fieldError(w.do("PATCH", path, w.admin, m{"status": "gone"}, apitest.IfMatch(`"1"`), apitest.InvalidRequest()),
		"status", "invalid")
	w.fieldError(w.do("PATCH", path, w.admin, m{"name": ""}, apitest.IfMatch(`"1"`), apitest.InvalidRequest()),
		"name", "required")
	w.fieldError(w.do("GET", processesPath+"?status=gone", w.admin, nil, apitest.InvalidRequest()), "status", "invalid")
}

func TestProcessPermissions(t *testing.T) {
	w := newWorld(t, nil)
	p := w.status(w.do("POST", processesPath, w.admin, m{"name": "Milling"}), 201).JSON(t)
	path := processesPath + "/" + p["id"].(string)

	boss := w.signIn("boss")
	w.bind("user", "boss", "maker", "inspector", "production_manager")
	for _, tok := range []string{boss, w.user("nobody")} {
		w.code(w.do("POST", processesPath, tok, m{"name": "Turning"}), 403, "forbidden")
		w.code(w.do("PATCH", path, tok, m{"name": "Turning"}, apitest.IfMatch(`"1"`)), 403, "forbidden")
		w.status(w.do("GET", processesPath, tok, nil), 200)
	}

	// An unknown workshop is 404 before the permission is looked at.
	w.code(w.do("GET", "/workshops/nope/processes", boss, nil), 404, "not_found")
	w.code(w.do("POST", "/workshops/nope/processes", boss, m{"name": "x"}), 404, "not_found")
	w.code(w.do("PATCH", "/workshops/nope/processes/x", boss, m{}, apitest.IfMatch(`"1"`)), 404, "not_found")
}
