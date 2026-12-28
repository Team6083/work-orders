package apitest

import "testing"

func TestCoverageRecorder(t *testing.T) {
	op, ok := matchOperation("GET", "/me")
	if !ok || op.Key() != "GET /me" {
		t.Fatalf("matchOperation: %+v %v", op, ok)
	}
	if _, ok := matchOperation("GET", "/nope"); ok {
		t.Fatal("unknown path matched")
	}
	record("GET", "/me?x=1", 401)
	covMu.Lock()
	defer covMu.Unlock()
	if !covSeen["GET /me"][401] {
		t.Fatal("status not recorded")
	}
}
