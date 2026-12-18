package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func boxAccount() AIAccount {
	return AIAccount{ID: BoxAIAccountID, ProviderID: "moose", Label: "moose",
		CreatedAt: time.Unix(1_700_000_000, 0), UpdatedAt: time.Unix(1_700_000_000, 0)}
}

// The box-level account has no owner, no key, and is made once.
func TestBoxAIAccount(t *testing.T) {
	s := openWithOwner(t)
	for i := 0; i < 2; i++ {
		if err := s.EnsureBoxAIAccount(boxAccount()); err != nil {
			t.Fatalf("ensure %d: %v", i, err)
		}
	}
	got, err := s.GetAIAccount(BoxAIAccountID)
	if err != nil || got.OwnerUserID != "" || got.APIKey != "" || got.ProviderID != "moose" {
		t.Fatalf("account = %+v (%v)", got, err)
	}
	// No user's list holds it, and no user can edit or delete it.
	if list, _ := s.ListAIAccounts(mailOwner); len(list) != 0 {
		t.Fatalf("a user's list holds the box account: %+v", list)
	}
	if err := s.DeleteAIAccount(BoxAIAccountID, mailOwner); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a user deleted the box account: %v", err)
	}
	up := got
	up.OwnerUserID = mailOwner
	if err := s.UpdateAIAccount(up); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a user updated the box account: %v", err)
	}
	// Deleting a user does not take it.
	if err := s.DeleteUser(mailOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetAIAccount(BoxAIAccountID); err != nil {
		t.Fatalf("the box account went with a user: %v", err)
	}
	// A user account still needs an owner.
	if err := s.CreateAIAccount(AIAccount{ID: "ai_x", ProviderID: "openai", Label: "x"}); err == nil {
		t.Fatal("an account with no owner must be refused")
	}
}

func TestInferenceKeyRows(t *testing.T) {
	s := openWithOwner(t)
	if err := s.Create(sample("a", "app-a")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetInferenceKey("a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get before put: %v", err)
	}
	k := InferenceKey{InstanceID: "a", KeyID: "ik_1", Key: "msk_1", BaseURL: "https://gw.example/v1", UpdatedAt: time.Unix(1_700_000_000, 0)}
	if err := s.PutInferenceKey(k); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetInferenceKey("a")
	if err != nil || got != k {
		t.Fatalf("got %+v (%v), want %+v", got, err, k)
	}
	if err := s.SetInferenceKeyError("a", "billing_inactive", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetInferenceKey("a"); got.ErrorCode != "billing_inactive" {
		t.Fatalf("error code = %q", got.ErrorCode)
	}
	// A refusal for a used-up window keeps the time it opens again, to the second,
	// and clearing the error clears the time.
	opens := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	if err := s.SetInferenceKeyError("a", "usage_window_reached", opens); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetInferenceKey("a"); got.ErrorCode != "usage_window_reached" || !got.ErrorOpensAt.Equal(opens) {
		t.Fatalf("window error = %q opens %v", got.ErrorCode, got.ErrorOpensAt)
	}
	if err := s.SetInferenceKeyError("a", "", opens); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetInferenceKey("a"); got.ErrorCode != "" || !got.ErrorOpensAt.IsZero() {
		t.Fatalf("cleared error = %q opens %v", got.ErrorCode, got.ErrorOpensAt)
	}
	if err := s.SetInferenceKeyError("a", "billing_inactive", time.Time{}); err != nil {
		t.Fatal(err)
	}
	// A new key replaces the row and clears the error.
	k2 := k
	k2.KeyID, k2.Key = "ik_2", "msk_2"
	if err := s.PutInferenceKey(k2); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetInferenceKey("a"); got.KeyID != "ik_2" || got.ErrorCode != "" {
		t.Fatalf("after replace = %+v", got)
	}
	if all, _ := s.ListInferenceKeys(); len(all) != 1 {
		t.Fatalf("list = %+v", all)
	}
	// A key for an instance that does not exist fails the foreign key.
	if err := s.PutInferenceKey(InferenceKey{InstanceID: "ghost", KeyID: "ik_9", Key: "k", BaseURL: "u"}); err == nil {
		t.Fatal("a key for no instance must fail")
	}
	// The row goes with the instance.
	if err := s.Delete("a"); err != nil {
		t.Fatal(err)
	}
	if all, _ := s.ListInferenceKeys(); len(all) != 0 {
		t.Fatalf("row outlived its instance: %+v", all)
	}
}

// Cancel: the values the moose bindings gave are cleared, the bindings and key
// rows go, other accounts' bindings stay, and the account stays so it can be
// bound again.
func TestClearAIAccountBindings(t *testing.T) {
	s := openWithOwner(t)
	for _, id := range []string{"a", "b", "c"} {
		if err := s.Create(sample(id, "app-"+id)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.EnsureBoxAIAccount(boxAccount()); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateAIAccount(sampleAIAccount("ai_1", "Work")); err != nil {
		t.Fatal(err)
	}
	envs := []string{"AI_KEY", "AI_URL"}
	for _, id := range []string{"a", "b"} {
		if err := s.SetInstanceConfig(id, []InstanceConfig{{AppEnv: "AI_KEY", Value: "msk", Secret: true}, {AppEnv: "AI_URL", Value: "u"}, {AppEnv: "OTHER", Value: "keep"}}); err != nil {
			t.Fatal(err)
		}
		if err := s.SetInstanceAIBindings(id, []AIBinding{{Slot: "ai.openai_compatible", AccountID: BoxAIAccountID, Envs: envs}}); err != nil {
			t.Fatal(err)
		}
		if err := s.PutInferenceKey(InferenceKey{InstanceID: id, KeyID: "ik_" + id, Key: "msk", BaseURL: "u", UpdatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetInstanceConfig("c", []InstanceConfig{{AppEnv: "AI_KEY", Value: "sk-own"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetInstanceAIBindings("c", []AIBinding{{Slot: "ai.openai_compatible", AccountID: "ai_1", Envs: envs}}); err != nil {
		t.Fatal(err)
	}

	ids, err := s.ClearAIAccountBindings(BoxAIAccountID, func(string, string) ([]string, error) {
		t.Error("recorded envs must be enough")
		return nil, nil
	})
	if err != nil || len(ids) != 2 || ids[0] != "a" || ids[1] != "b" {
		t.Fatalf("ids = %v (%v)", ids, err)
	}
	for _, id := range []string{"a", "b"} {
		if cfg := configMap(t, s, id); len(cfg) != 1 || cfg["OTHER"] != "keep" {
			t.Fatalf("%s config after cancel = %v", id, cfg)
		}
		if b, _ := s.ListInstanceAIBindings(id); len(b) != 0 {
			t.Fatalf("%s binding survived: %+v", id, b)
		}
	}
	if keys, _ := s.ListInferenceKeys(); len(keys) != 0 {
		t.Fatalf("key rows survived: %+v", keys)
	}
	if cfg := configMap(t, s, "c"); cfg["AI_KEY"] != "sk-own" {
		t.Fatalf("another account's app was touched: %v", cfg)
	}
	if b, _ := s.ListInstanceAIBindings("c"); len(b) != 1 {
		t.Fatalf("another account's binding was touched: %+v", b)
	}
	if _, err := s.GetAIAccount(BoxAIAccountID); err != nil {
		t.Fatalf("the account must stay: %v", err)
	}
	// Run again: nothing left, no error.
	if ids, err := s.ClearAIAccountBindings(BoxAIAccountID, nil); err != nil || len(ids) != 0 {
		t.Fatalf("second cancel = %v, %v", ids, err)
	}
}

// A box from before the box-level account has owner_user_id NOT NULL. Opening it
// rebuilds the table: rows, bindings and the cascade survive, and the box
// account can then be made.
func TestAIAccountOwnerMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "moose.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	addUser(t, s, "u_a", RoleAdmin, 1_600_000_000)
	addUser(t, s, "u_b", RoleMember, 1_600_000_001)
	if err := s.Create(sample("a", "app-a")); err != nil {
		t.Fatal(err)
	}
	// Stage the old table: NOT NULL owner, the rows below, one binding.
	for _, stmt := range []string{
		`PRAGMA foreign_keys=OFF`,
		`DROP TABLE ai_accounts`,
		`CREATE TABLE ai_accounts (
			id TEXT PRIMARY KEY,
			owner_user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			provider_id TEXT NOT NULL, label TEXT NOT NULL, api_key TEXT NOT NULL DEFAULT '',
			base_url TEXT NOT NULL DEFAULT '', models TEXT NOT NULL DEFAULT '{}',
			created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL,
			UNIQUE (owner_user_id, label))`,
		`INSERT INTO ai_accounts VALUES ('ai_1','u_a','anthropic','Work','sk-1','','{}',1,2)`,
		`INSERT INTO ai_accounts VALUES ('ai_2','u_b','openai_compatible','Home','','http://h/v1','{"chat":["m"]}',3,4)`,
		`INSERT INTO instance_ai_bindings (instance_id, slot, account_id) VALUES ('a','ai.anthropic','ai_1')`,
		`PRAGMA foreign_keys=ON`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatalf("stage %q: %v", stmt, err)
		}
	}
	s.Close()

	s, err = Open(path)
	if err != nil {
		t.Fatalf("open an old box: %v", err)
	}
	defer s.Close()
	if notNull, _ := s.ownerColumnNotNull(); notNull {
		t.Fatal("owner column is still NOT NULL")
	}
	got, err := s.GetAIAccount("ai_2")
	if err != nil || got.OwnerUserID != "u_b" || got.BaseURL != "http://h/v1" || got.Models["chat"][0] != "m" || got.CreatedAt.Unix() != 3 {
		t.Fatalf("row after rebuild = %+v (%v)", got, err)
	}
	if b, _ := s.ListInstanceAIBindings("a"); len(b) != 1 || b[0].AccountID != "ai_1" {
		t.Fatalf("binding lost in the rebuild: %+v", b)
	}
	if err := s.EnsureBoxAIAccount(boxAccount()); err != nil {
		t.Fatalf("box account after the rebuild: %v", err)
	}
	// Foreign keys are back on: deleting the user takes their accounts.
	if err := s.DeleteUser("u_b"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetAIAccount("ai_2"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the cascade is gone after the rebuild: %v", err)
	}
	// Opening again changes nothing.
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetAIAccount(BoxAIAccountID); err != nil {
		t.Fatalf("box account lost on reopen: %v", err)
	}
}
