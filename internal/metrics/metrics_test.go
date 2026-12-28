package metrics

import (
	"strings"
	"testing"
)

func TestNewRegistersCollectors(t *testing.T) {
	m := New()
	m.HTTPRequests.WithLabelValues("/x", "GET", "200").Inc()
	m.HTTPDuration.WithLabelValues("/x", "GET").Observe(0.1)

	fams, err := m.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, f := range fams {
		have[f.GetName()] = true
	}
	for _, n := range []string{"work_orders_http_requests_total", "work_orders_http_request_duration_seconds",
		"go_goroutines"} {
		if !have[n] {
			t.Errorf("missing %s", n)
		}
	}
	hasProcess := false
	for n := range have {
		if strings.HasPrefix(n, "process_") {
			hasProcess = true
		}
	}
	if !hasProcess {
		t.Error("no process collector")
	}
}
