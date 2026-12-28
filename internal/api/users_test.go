package api_test

import (
	"testing"

	"github.com/team6083/work-orders/internal/testutil/apitest"
)

func TestSearchUsers(t *testing.T) {
	w := newWorld(t, nil)
	tokens := map[string]string{}
	for _, sub := range []string{"alice", "maker", "boss", "lead"} {
		tokens[sub] = w.signIn(sub)
	}
	w.bind("user", "maker", "maker", "inspector")
	w.bind("user", "boss", "production_manager")
	w.bind("user", "lead", "admin")

	for _, sub := range []string{"alice", "maker"} {
		w.code(w.do("GET", "/users", tokens[sub], nil), 403, "forbidden")
	}
	for _, tok := range []string{tokens["boss"], tokens["lead"], w.admin} {
		w.status(w.do("GET", "/users", tok, nil), 200)
	}

	items := w.status(w.do("GET", "/users?query=ALI", tokens["boss"], nil), 200).JSON(t)["items"].([]any)
	if len(items) != 1 || items[0].(m)["id"] != "alice" || items[0].(m)["name"] != "Test alice" ||
		items[0].(m)["email"] != "alice@example.com" || items[0].(m)["profile"].(m)["name"] != "Test alice" {
		t.Fatalf("%v", items)
	}
	if got := w.status(w.do("GET", "/users?limit=2", w.admin, nil), 200).JSON(t)["items"].([]any); len(got) != 2 {
		t.Fatalf("limit: %v", got)
	}
	w.fieldError(w.do("GET", "/users?limit=x", w.admin, nil, apitest.InvalidRequest()), "limit", "invalid")
}
