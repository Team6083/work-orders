package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The test binary doubles as the program: with WO_TEST_RUN_MAIN=1 it runs
// main() instead of the tests, so the real process exit status can be checked.
func TestMain(m *testing.M) {
	if os.Getenv("WO_TEST_RUN_MAIN") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

func runMain(t *testing.T, env ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append([]string{"WO_TEST_RUN_MAIN=1", "PATH=" + os.Getenv("PATH")}, env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), stderr.String()
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0, stderr.String()
}

func TestInvalidConfigExitsOneNamingEveryProblem(t *testing.T) {
	code, stderr := runMain(t,
		"MONGO_URI=mongodb://127.0.0.1:1/wo",
		"OIDC_ISSUER=https://idp.example.test/realms/x",
		"LOG_LEVEL=loud",
	)
	if code != 1 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	for _, want := range []string{"OIDC_AUDIENCE", "ADMIN_ROLES", "LOG_LEVEL"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr does not name %s: %q", want, stderr)
		}
	}
}
