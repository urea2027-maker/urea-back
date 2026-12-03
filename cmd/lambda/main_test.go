package main

import (
	"os/exec"
	"strings"
	"testing"
)

// The production binary must not contain the development shortcuts: a login with fixed users, an
// in-memory database or fake photo storage. If one of them is imported by accident, this fails.
func TestLambdaDoesNotLinkDevelopmentCode(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").CombinedOutput()
	if err != nil {
		t.Skipf("go list is not available: %v\n%s", err, out)
	}
	for _, forbidden := range []string{"/auth/devauth", "/store/memstore", "/photos/devphotos", "/seeddata"} {
		if strings.Contains(string(out), forbidden) {
			t.Errorf("cmd/lambda depends on %s", forbidden)
		}
	}
}
