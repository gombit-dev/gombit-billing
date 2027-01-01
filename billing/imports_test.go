package billing_test

import (
	"os/exec"
	"strings"
	"testing"
)

// The domain must stay free of provider SDKs, Gombit, web frameworks and ORMs.
func TestDomainImportsStandardLibraryOnly(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	const self = "github.com/gombit-dev/gombit-billing/billing"
	if got := strings.Fields(string(out)); len(got) != 1 || got[0] != self {
		t.Errorf("non-standard dependencies = %v, want only %s", got, self)
	}
}
