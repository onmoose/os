package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"crypto/ed25519"
	"crypto/rand"

	"github.com/onmoose/os/internal/inference"
	"github.com/onmoose/os/internal/profile"
	"github.com/onmoose/os/internal/store"
)

func writeConn(t *testing.T, v string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "conn.json")
	if err := os.WriteFile(p, []byte(v), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const goodConn = `{"box_id":"devbox","update_target_url":"http://127.0.0.1:9000/api/updates/target","enrollment":{"subdomain":"sub","username":"u","password":"p"}}`

func TestReadConnection(t *testing.T) {
	c, err := readConnection(writeConn(t, goodConn), "devbox")
	if err != nil || c.Enrollment.Username != "u" || c.UpdateTargetURL != "http://127.0.0.1:9000/api/updates/target" {
		t.Fatalf("got %+v, %v", c, err)
	}
	if _, err := readConnection(writeConn(t, goodConn), "other"); err == nil || !strings.Contains(err.Error(), "BOX=devbox") {
		t.Fatalf("a different box id must fail with a hint, got %v", err)
	}
	for name, bad := range map[string]string{
		"not json":   `{`,
		"no url":     `{"box_id":"devbox","enrollment":{"subdomain":"s","username":"u","password":"p"}}`,
		"ftp url":    `{"box_id":"devbox","update_target_url":"ftp://x","enrollment":{"subdomain":"s","username":"u","password":"p"}}`,
		"no enrol":   `{"box_id":"devbox","update_target_url":"http://127.0.0.1:1"}`,
		"half enrol": `{"box_id":"devbox","update_target_url":"http://127.0.0.1:1","enrollment":{"username":"u"}}`,
	} {
		if _, err := readConnection(writeConn(t, bad), "devbox"); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestBuildAndWriteSeed(t *testing.T) {
	c, _ := readConnection(writeConn(t, goodConn), "devbox")
	content := buildSeed("devbox", "a2V5", c)
	path := filepath.Join(t.TempDir(), "seed.json")
	if ch, err := writeSeed(path, content); err != nil || !ch {
		t.Fatalf("first write: %v %v", ch, err)
	}
	if ch, err := writeSeed(path, content); err != nil || ch {
		t.Fatalf("same content must not rewrite: %v %v", ch, err)
	}
	seed, err := profile.ReadSeed(path)
	if err != nil {
		t.Fatal(err)
	}
	if seed.BoxID != "devbox" || seed.AssertionVerificationKey != "a2V5" || seed.UpdateTargetURL != "http://127.0.0.1:9000/api/updates/target" || !seed.Enrollment.Complete() {
		t.Fatalf("seed = %+v", seed)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v", fi.Mode())
	}
	c.UpdateTargetURL = "http://127.0.0.1:9001"
	if ch, err := writeSeed(path, buildSeed("devbox", "a2V5", c)); err != nil || !ch {
		t.Fatalf("a changed connection must rewrite: %v %v", ch, err)
	}
}

func TestSyncState(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "moose.db")
	seedPath := filepath.Join(dir, "seed.json")
	c, _ := readConnection(writeConn(t, goodConn), "devbox")
	if _, err := writeSeed(seedPath, buildSeed("devbox", "a2V5", c)); err != nil {
		t.Fatal(err)
	}
	// No state yet: nothing to do, and no database is made.
	if msgs, err := syncState(dbPath, seedPath); err != nil || len(msgs) != 0 {
		t.Fatalf("no state: %v %v", msgs, err)
	}
	if _, err := os.Stat(dbPath); err == nil {
		t.Fatal("sync-state must not create the database")
	}

	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	old, _ := json.Marshal(profile.EnrollmentCredentials{Subdomain: "old", Username: "o", Password: "o"})
	for k, v := range map[string]string{
		store.BoxMetaBoxID: "devbox", store.BoxMetaEnrollment: string(old), inference.MetaRegistered: "true",
	} {
		if err := st.SetBoxMeta(k, v); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()

	msgs, err := syncState(dbPath, seedPath)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("msgs = %v, err = %v", msgs, err)
	}
	st, _ = store.Open(dbPath)
	defer st.Close()
	got, _ := st.GetBoxMeta(store.BoxMetaEnrollment)
	want, _ := json.Marshal(c.Enrollment)
	if got != string(want) {
		t.Fatalf("enrollment = %s, want %s", got, want)
	}
	if v, _ := st.GetBoxMeta(inference.MetaRegistered); v != "false" {
		t.Fatalf("registered = %q", v)
	}
	// A second run finds nothing to change.
	if msgs, err := syncState(dbPath, seedPath); err != nil || len(msgs) != 0 {
		t.Fatalf("second run: %v %v", msgs, err)
	}
}

// fakeControlPlane answers the calls the check makes. mint and models set what
// the key request and the model list answer.
func fakeControlPlane(t *testing.T, mintStatus int, mintCode string, modelsStatus int) (*inference.Client, *httptest.Server, *[]string) {
	t.Helper()
	var calls []string
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodPost && r.URL.Path == inference.KeysPath:
			if mintStatus != http.StatusCreated {
				w.WriteHeader(mintStatus)
				_ = json.NewEncoder(w).Encode(map[string]string{"code": mintCode})
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"key_id": "ik_1", "key": "sk-test", "base_url": srv.URL + "/v1", "models": map[string]string{"chat": "m"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
			if r.Header.Get("Authorization") != "Bearer sk-test" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(modelsStatus)
			if modelsStatus == http.StatusOK {
				_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
			} else {
				_, _ = w.Write([]byte(`{"error":{"code":"antler_required"}}`))
			}
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	return &inference.Client{Origin: srv.URL, BoxID: "devbox", Key: priv, Rand: rand.Reader}, srv, &calls
}

func TestAICheckWorksAndRevokes(t *testing.T) {
	c, _, calls := fakeControlPlane(t, http.StatusCreated, "", http.StatusOK)
	got := aiCheck(context.Background(), c, http.DefaultClient)
	if got != "AI: works (1 models: m)" {
		t.Fatalf("got %q", got)
	}
	if last := (*calls)[len(*calls)-1]; !strings.HasPrefix(last, "DELETE ") {
		t.Fatalf("the check key must be revoked, calls = %v", *calls)
	}
}

func TestAICheckFailures(t *testing.T) {
	c, _, _ := fakeControlPlane(t, http.StatusPaymentRequired, "antler_required", http.StatusOK)
	if got := aiCheck(context.Background(), c, http.DefaultClient); !strings.Contains(got, "no moose AI plan") {
		t.Fatalf("got %q", got)
	}
	c, _, calls := fakeControlPlane(t, http.StatusCreated, "", http.StatusPaymentRequired)
	got := aiCheck(context.Background(), c, http.DefaultClient)
	if !strings.Contains(got, "model list") || !strings.Contains(got, "antler_required") {
		t.Fatalf("got %q", got)
	}
	if last := (*calls)[len(*calls)-1]; !strings.HasPrefix(last, "DELETE ") {
		t.Fatalf("a failed model list must still revoke the key, calls = %v", *calls)
	}
}

func TestWhyNotRegistered(t *testing.T) {
	c, srv, _ := fakeControlPlane(t, http.StatusCreated, "", http.StatusOK)
	if got := whyNotRegistered(context.Background(), c, srv.URL); !strings.Contains(got, "knows this box") {
		t.Fatalf("got %q", got)
	}
	srv.Close()
	if got := whyNotRegistered(context.Background(), c, srv.URL); !strings.Contains(got, "does not answer") {
		t.Fatalf("got %q", got)
	}
}

func TestSyncStateRefusesAnotherBox(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "moose.db")
	seedPath := filepath.Join(dir, "seed.json")
	c, _ := readConnection(writeConn(t, strings.Replace(goodConn, `"devbox"`, `"other"`, 1)), "other")
	if _, err := writeSeed(seedPath, buildSeed("other", "a2V5", c)); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.SetBoxMeta(store.BoxMetaBoxID, "devbox")
	_ = st.SetBoxMeta(store.BoxMetaEnrollment, `{"subdomain":"x","username":"x","password":"x"}`)
	st.Close()
	if _, err := syncState(dbPath, seedPath); err == nil || !strings.Contains(err.Error(), "make clean") {
		t.Fatalf("want a refusal, got %v", err)
	}
	st, _ = store.Open(dbPath)
	defer st.Close()
	if v, _ := st.GetBoxMeta(store.BoxMetaEnrollment); !strings.Contains(v, `"x"`) {
		t.Fatalf("the stored enrollment must not change, got %s", v)
	}
}

func TestPlainSeedAndClearedEnrollment(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "moose.db")
	seedPath := filepath.Join(dir, "seed.json")
	c, _ := readConnection(writeConn(t, goodConn), "devbox")
	_, _ = writeSeed(seedPath, buildSeed("devbox", "a2V5", c))
	st, _ := store.Open(dbPath)
	enr, _ := json.Marshal(c.Enrollment)
	_ = st.SetBoxMeta(store.BoxMetaBoxID, "devbox")
	_ = st.SetBoxMeta(store.BoxMetaEnrollment, string(enr))
	st.Close()

	if ch, err := plainSeed(seedPath, "devbox", "a2V5"); err != nil || !ch {
		t.Fatalf("plain: %v %v", ch, err)
	}
	b, _ := os.ReadFile(seedPath)
	if string(b) != `{"box_id":"devbox","assertion_verification_key":"a2V5"}`+"\n" {
		t.Fatalf("seed = %s", b)
	}
	if ch, err := plainSeed(seedPath, "devbox", "a2V5"); err != nil || ch {
		t.Fatalf("a plain seed must stay: %v %v", ch, err)
	}
	if msgs, err := syncState(dbPath, seedPath); err != nil || len(msgs) == 0 {
		t.Fatalf("sync: %v %v", msgs, err)
	}
	st, _ = store.Open(dbPath)
	defer st.Close()
	if v, _ := st.GetBoxMeta(store.BoxMetaEnrollment); v != "{}" {
		t.Fatalf("enrollment = %s", v)
	}
}

// TestListModelsNeedsAModelList: a 200 that is not a model list (an HTML page from
// something that is not the gateway, or JSON without "data") is a failure.
func TestListModelsNeedsAModelList(t *testing.T) {
	for _, body := range []string{"<html>not the gateway</html>", `{"ok":true}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(body))
		}))
		got := listModels(context.Background(), http.DefaultClient, inference.Issued{Key: "sk-test", BaseURL: srv.URL + "/v1"})
		srv.Close()
		if !strings.Contains(got, "not a model list") {
			t.Errorf("body %q: got %q", body, got)
		}
	}
}
