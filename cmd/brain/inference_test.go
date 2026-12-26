package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onmoose/os/internal/inference"
	"github.com/onmoose/os/internal/profile"
	"github.com/onmoose/os/internal/store"
)

func TestMetaStoreSeparatesUnsetFromError(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "moose.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	m := metaStore{st}
	if v, ok, err := m.Get("inference_registered"); v != "" || ok || err != nil {
		t.Fatalf("unset key = %q, %v, %v", v, ok, err)
	}
	if err := m.Set("inference_registered", "true"); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := m.Get("inference_registered"); v != "true" || !ok || err != nil {
		t.Fatalf("set key = %q, %v, %v", v, ok, err)
	}
}

func TestSeedUpdateTarget(t *testing.T) {
	dir := t.TempDir()
	if got, err := seedUpdateTarget(filepath.Join(dir, "none.json")); got != "" || err != nil {
		t.Fatalf("absent seed = %q, %v", got, err)
	}
	write := func(body string) string {
		p := filepath.Join(dir, "seed.json")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if got, err := seedUpdateTarget(write(`{"box_id":"a","update_target_url":" https://api.example.test/api/updates/target "}`)); got != "https://api.example.test/api/updates/target" || err != nil {
		t.Fatalf("seed target = %q, %v", got, err)
	}
	if got, err := seedUpdateTarget(write(`{"box_id":"a"}`)); got != "" || err != nil {
		t.Fatalf("seed with no target = %q, %v", got, err)
	}
	if _, err := seedUpdateTarget(write(`not json`)); err == nil {
		t.Fatal("a malformed seed must be an error, not an empty target")
	}
}

// The appliance and a hosted box with no identity or no acme-dns credentials
// get no service, so no moose account and no cloud call.
func TestStartInferenceOnlyForAnEnrolledHostedBox(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "moose.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	enr := profile.EnrollmentCredentials{Subdomain: "s", Username: "u", Password: "p"}
	for name, got := range map[string]*inference.Service{
		"appliance":        startInference(t.Context(), profile.Appliance, "andrei", enr, config{}, st, nil),
		"hosted, no id":    startInference(t.Context(), profile.Hosted, "", enr, config{}, st, nil),
		"hosted, no creds": startInference(t.Context(), profile.Hosted, "andrei", profile.EnrollmentCredentials{}, config{}, st, nil),
	} {
		if got != nil {
			t.Errorf("%s started the service", name)
		}
	}
	if _, err := st.GetBoxMeta("inference_signing_key"); err == nil {
		t.Fatal("a signing key was made for a box that gets no service")
	}
}

// The key check needs to know when each key was issued.
func TestKeyBookHoldersCarryTheIssueTime(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "moose.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Create(store.Instance{ID: "a", ManifestID: "m", Name: "A", Slug: "a", Version: "1", State: "running", Scope: store.ScopeHousehold, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	issued := time.Unix(1_700_000_000, 0)
	if err := st.PutInferenceKey(store.InferenceKey{InstanceID: "a", KeyID: "ik_1", Key: "k", BaseURL: "u", UpdatedAt: issued}); err != nil {
		t.Fatal(err)
	}
	// Noting an error must not make the key look new.
	book := keyBook{st: st}
	if err := book.SetError("a", "invalid_api_key", time.Time{}); err != nil {
		t.Fatal(err)
	}
	got, err := book.Holders()
	if err != nil || len(got) != 1 || !got[0].UpdatedAt.Equal(issued) {
		t.Fatalf("holders = %+v (%v)", got, err)
	}
}
