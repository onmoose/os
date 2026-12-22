package main

import (
	"github.com/onmoose/os/internal/profile"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadDevAIProviders(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if got := loadDevAIProviders(""); got != nil {
		t.Errorf("unset: %s", got)
	}
	if got := loadDevAIProviders(filepath.Join(dir, "missing.json")); got != nil {
		t.Errorf("missing: %s", got)
	}
	if got := loadDevAIProviders(write("obj.json", `{"id":"x"}`)); got != nil {
		t.Errorf("not a list: %s", got)
	}
	if got := loadDevAIProviders(write("ok.json", `[{"id":"moose","name":"moose"}]`)); got == nil {
		t.Error("a list must be returned")
	}
	// The checked-in example is a list the catalog reads as one provider.
	if got := loadDevAIProviders("../../dev/moose-ai-provider.json"); got == nil {
		t.Error("dev/moose-ai-provider.json must be a JSON list")
	}
}

func TestWantWildcardTLS(t *testing.T) {
	full := profile.EnrollmentCredentials{Subdomain: "s", Username: "u", Password: "p"}
	for _, c := range []struct {
		prof  profile.Profile
		enr   profile.EnrollmentCredentials
		plain bool
		want  bool
	}{
		{profile.Hosted, full, false, true},
		{profile.Hosted, full, true, false},
		{profile.Hosted, profile.EnrollmentCredentials{}, false, false},
		{profile.Appliance, full, false, false},
	} {
		if got := wantWildcardTLS(c.prof, c.enr, c.plain); got != c.want {
			t.Errorf("%+v: got %v, want %v", c, got, c.want)
		}
	}
}
