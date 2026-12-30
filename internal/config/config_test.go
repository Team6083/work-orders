package config

import (
	"log/slog"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func valid() map[string]string {
	return map[string]string{
		"MONGO_URI":     "mongodb://u:s3cret@h1:27017,h2:27017/wo?replicaSet=rs0",
		"OIDC_ISSUER":   "https://kc.example.com/realms/x",
		"OIDC_AUDIENCE": "work-orders-api",
		"ADMIN_ROLES":   "wo-admin, portal:admin",
	}
}

func TestLoadDefaults(t *testing.T) {
	c, err := Load(env(valid()))
	if err != nil {
		t.Fatal(err)
	}
	if c.ListenAddr != ":8080" || c.MetricsListenAddr != ":9090" || c.LogLevel != slog.LevelInfo ||
		c.ShutdownTimeout != 30*time.Second || c.OIDCClockSkew != 60*time.Second ||
		c.OIDCGroupsClaim != "groups" || c.AllowedRoles != nil || len(c.CORSAllowedOrigins) != 0 || !c.MetricsEnabled() {
		t.Fatalf("unexpected defaults: %+v", c)
	}
	if c.MongoDatabase != "wo" {
		t.Fatalf("database = %q", c.MongoDatabase)
	}
	if len(c.AdminRoles.Realm) != 1 || c.AdminRoles.Realm[0] != "wo-admin" ||
		len(c.AdminRoles.Client) != 1 || c.AdminRoles.Client[0] != (ClientRole{"portal", "admin"}) {
		t.Fatalf("admin roles = %+v", c.AdminRoles)
	}
}

func TestLoadOverrides(t *testing.T) {
	m := valid()
	m["SHUTDOWN_TIMEOUT"] = "2d"
	m["OIDC_CLOCK_SKEW"] = "1m30s"
	m["LOG_LEVEL"] = "debug"
	m["METRICS_LISTEN_ADDR"] = "off"
	m["ALLOWED_ROLES"] = " a , ,b:c "
	m["CORS_ALLOWED_ORIGINS"] = "https://a.example.com, http://localhost:5173"
	c, err := Load(env(m))
	if err != nil {
		t.Fatal(err)
	}
	if c.ShutdownTimeout != 48*time.Hour || c.OIDCClockSkew != 90*time.Second || c.LogLevel != slog.LevelDebug || c.MetricsEnabled() {
		t.Fatalf("%+v", c)
	}
	if c.AllowedRoles == nil || len(c.AllowedRoles.Realm) != 1 || len(c.AllowedRoles.Client) != 1 {
		t.Fatalf("allowed = %+v", c.AllowedRoles)
	}
	if len(c.CORSAllowedOrigins) != 2 {
		t.Fatalf("cors = %v", c.CORSAllowedOrigins)
	}
}

func TestEmptyMeansUnset(t *testing.T) {
	m := valid()
	m["LISTEN_ADDR"] = "  "
	m["ALLOWED_ROLES"] = ""
	c, err := Load(env(m))
	if err != nil || c.ListenAddr != ":8080" || c.AllowedRoles != nil {
		t.Fatalf("%v %+v", err, c)
	}
}

func TestAllErrorsCollected(t *testing.T) {
	m := map[string]string{
		"LOG_LEVEL":            "trace",
		"SHUTDOWN_TIMEOUT":     "soon",
		"OIDC_CLOCK_SKEW":      "-1s",
		"CORS_ALLOWED_ORIGINS": "https://*.example.com,https://ok.example.com/path",
		"ALLOWED_ROLES":        "x:",
		"OIDC_ISSUER":          "ftp://x",
	}
	_, err := Load(env(m))
	ce, ok := err.(*Error)
	if !ok {
		t.Fatalf("err = %v", err)
	}
	for _, want := range []string{"MONGO_URI is required", "OIDC_AUDIENCE is required", "ADMIN_ROLES is required",
		"LOG_LEVEL", "SHUTDOWN_TIMEOUT", "OIDC_CLOCK_SKEW", "wildcards", "not an origin", "ALLOWED_ROLES", "OIDC_ISSUER"} {
		if !strings.Contains(ce.Error(), want) {
			t.Errorf("missing problem %q in %v", want, ce.Problems)
		}
	}
}

func TestIntakeRolesAndTimezone(t *testing.T) {
	c, err := Load(env(valid()))
	if err != nil || !c.IntakeRoles.Empty() || c.Location.String() != "Asia/Taipei" {
		t.Fatalf("defaults: %v %+v", err, c)
	}
	m := valid()
	m["INTAKE_ROLES"], m["TIMEZONE"] = "work-orders-api:intake", "Europe/Paris"
	c, err = Load(env(m))
	if err != nil || len(c.IntakeRoles.Client) != 1 || c.Location.String() != "Europe/Paris" {
		t.Fatalf("overrides: %v %+v", err, c)
	}
	m["INTAKE_ROLES"], m["TIMEZONE"] = "x:", "Mars/Olympus"
	_, err = Load(env(m))
	if err == nil || !strings.Contains(err.Error(), "INTAKE_ROLES") || !strings.Contains(err.Error(), "TIMEZONE") {
		t.Fatalf("%v", err)
	}
}

func TestMongoURIValidation(t *testing.T) {
	for _, uri := range []string{"http://x/db", "mongodb://host", "mongodb://host/"} {
		m := valid()
		m["MONGO_URI"] = uri
		if _, err := Load(env(m)); err == nil {
			t.Errorf("%q accepted", uri)
		}
	}
	m := valid()
	m["MONGO_URI"] = "mongodb+srv://u:p@cluster.example.net/mydb"
	c, err := Load(env(m))
	if err != nil || c.MongoDatabase != "mydb" {
		t.Fatalf("%v %+v", err, c)
	}
}

func TestMaskedAttrs(t *testing.T) {
	c, err := Load(env(valid()))
	if err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	for _, a := range c.Attrs() {
		sb.WriteString(a.Key + "=" + a.Value.String() + "\n")
	}
	out := sb.String()
	if strings.Contains(out, "s3cret") || !strings.Contains(out, "u:xxxxx@h1") {
		t.Fatalf("password not masked:\n%s", out)
	}
	if got := MaskURI("mongodb://host/db"); got != "mongodb://host/db" {
		t.Fatalf("mask changed a URI without credentials: %s", got)
	}
}

func TestParseDuration(t *testing.T) {
	cases := map[string]time.Duration{"30s": 30 * time.Second, "90d": 90 * 24 * time.Hour, "1d12h": 36 * time.Hour, "1.5d": 36 * time.Hour}
	for in, want := range cases {
		got, err := ParseDuration(in)
		if err != nil || got != want {
			t.Errorf("%s: %v %v", in, got, err)
		}
	}
	if _, err := ParseDuration("xd"); err == nil {
		t.Error("xd accepted")
	}
}

func TestParseRoleList(t *testing.T) {
	r, err := ParseRoleList("a, b:c:d ,,e")
	if err != nil || len(r.Realm) != 2 || r.Client[0] != (ClientRole{"b", "c:d"}) {
		t.Fatalf("%v %+v", err, r)
	}
	if r.String() != "a,e,b:c:d" {
		t.Fatalf("string = %s", r.String())
	}
	if _, err := ParseRoleList(":x"); err == nil {
		t.Error(":x accepted")
	}
}

func TestPartbookSettings(t *testing.T) {
	c, err := Load(env(valid()))
	if err != nil || c.PartbookBaseURL != "" || c.PartbookTimeout != 5*time.Second {
		t.Fatalf("%v %+v", err, c)
	}
	m := valid()
	m["PARTBOOK_BASE_URL"] = "https://parts.example.com"
	m["PARTBOOK_TIMEOUT"] = "2s"
	m["PARTBOOK_STOCK_CATEGORY_ID"] = "cat"
	m["OIDC_SERVICE_CLIENT_ID"] = "svc"
	m["OIDC_SERVICE_CLIENT_SECRET"] = "hush-hush"
	if c, err = Load(env(m)); err != nil || c.PartbookTimeout != 2*time.Second || c.PartbookStockCategoryID != "cat" ||
		c.ServiceClientID != "svc" || c.ServiceClientSecret != "hush-hush" {
		t.Fatalf("%v %+v", err, c)
	}
	var attrs strings.Builder
	for _, a := range c.Attrs() {
		attrs.WriteString(a.String() + "\n")
	}
	if s := attrs.String(); strings.Contains(s, "hush-hush") || !strings.Contains(s, "OIDC_SERVICE_CLIENT_SECRET=set") {
		t.Fatal(s)
	}

	for _, u := range []string{"parts.example.com", "ftp://x", "https://u:p@x", "https://x?a=1", "https://x#f", "https://x/api/v1/"} {
		m["PARTBOOK_BASE_URL"] = u
		if _, err := Load(env(m)); err == nil || !strings.Contains(err.Error(), "PARTBOOK_BASE_URL") {
			t.Errorf("%s: %v", u, err)
		}
	}
	m = valid()
	m["PARTBOOK_BASE_URL"] = "https://parts.example.com"
	m["PARTBOOK_TIMEOUT"] = "0s"
	_, err = Load(env(m))
	for _, name := range []string{"OIDC_SERVICE_CLIENT_ID", "OIDC_SERVICE_CLIENT_SECRET", "PARTBOOK_TIMEOUT"} {
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s not reported: %v", name, err)
		}
	}
}
