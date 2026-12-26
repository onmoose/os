package store

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

func sampleAIAccount(id, label string) AIAccount {
	return AIAccount{
		ID: id, OwnerUserID: mailOwner, ProviderID: "anthropic", Label: label,
		APIKey: "sk-ant-secret", BaseURL: "",
		CreatedAt: time.Unix(1_700_000_000, 0), UpdatedAt: time.Unix(1_700_000_000, 0),
	}
}

func TestAIAccountCRUD(t *testing.T) {
	s := openWithOwner(t)
	a := sampleAIAccount("ai_1", "Work")
	if err := s.CreateAIAccount(a); err != nil {
		t.Fatalf("create: %v", err)
	}
	got, err := s.GetAIAccount("ai_1")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !reflect.DeepEqual(got, a) {
		t.Fatalf("roundtrip: got %+v, want %+v", got, a)
	}

	// Duplicate id and duplicate label both conflict.
	if err := s.CreateAIAccount(sampleAIAccount("ai_1", "Other")); !errors.Is(err, ErrConflict) {
		t.Fatalf("dup id: got %v, want ErrConflict", err)
	}
	if err := s.CreateAIAccount(sampleAIAccount("ai_2", "Work")); !errors.Is(err, ErrConflict) {
		t.Fatalf("dup label: got %v, want ErrConflict", err)
	}

	// List is ordered by label.
	home := sampleAIAccount("ai_2", "Home")
	home.ProviderID, home.APIKey, home.BaseURL = "openai_compatible", "", "http://192.168.1.10:11434/v1"
	if err := s.CreateAIAccount(home); err != nil {
		t.Fatalf("create second: %v", err)
	}
	list, err := s.ListAIAccounts(mailOwner)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 2 || !reflect.DeepEqual(list[0], home) || list[1].Label != "Work" {
		t.Fatalf("list order: got %+v", list)
	}

	// Update changes the mutable fields and keeps created_at.
	a.Label, a.APIKey, a.BaseURL = "Work 2", "sk-ant-new", "https://proxy.example.com/v1"
	a.UpdatedAt = time.Unix(1_700_000_500, 0)
	a.CreatedAt = time.Unix(1, 0) // ignored by Update
	if err := s.UpdateAIAccount(a); err != nil {
		t.Fatalf("update: %v", err)
	}
	got, _ = s.GetAIAccount("ai_1")
	if got.Label != "Work 2" || got.APIKey != "sk-ant-new" || got.BaseURL != "https://proxy.example.com/v1" ||
		got.UpdatedAt.Unix() != 1_700_000_500 || got.CreatedAt.Unix() != 1_700_000_000 {
		t.Fatalf("update roundtrip: got %+v", got)
	}
	// An empty key keeps the stored one, so an edit that sends no key never
	// writes back a key it read earlier.
	a.Label, a.APIKey = "Work 3", ""
	if err := s.UpdateAIAccount(a); err != nil {
		t.Fatalf("update without key: %v", err)
	}
	got, _ = s.GetAIAccount("ai_1")
	if got.Label != "Work 3" || got.APIKey != "sk-ant-new" {
		t.Fatalf("update without key: got %+v, want the stored key kept", got)
	}
	a.Label = "Home"
	if err := s.UpdateAIAccount(a); !errors.Is(err, ErrConflict) {
		t.Fatalf("update to taken label: got %v, want ErrConflict", err)
	}
	missing := sampleAIAccount("ai_missing", "Nope")
	if err := s.UpdateAIAccount(missing); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing: got %v, want ErrNotFound", err)
	}

	if err := s.DeleteAIAccount("ai_1", mailOwner); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := s.GetAIAccount("ai_1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get after delete: got %v, want ErrNotFound", err)
	}
	if err := s.DeleteAIAccount("ai_1", mailOwner); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete twice: got %v, want ErrNotFound", err)
	}
}

func TestAIAccountOwnerScoping(t *testing.T) {
	s := openWithOwner(t)
	addUser(t, s, "u_other", RoleMember, 1_600_000_100)

	if err := s.CreateAIAccount(sampleAIAccount("ai_1", "Claude")); err != nil {
		t.Fatalf("create: %v", err)
	}
	theirs := sampleAIAccount("ai_2", "Claude")
	theirs.OwnerUserID = "u_other"
	if err := s.CreateAIAccount(theirs); err != nil {
		t.Fatalf("same label, other owner: %v", err)
	}

	mine, _ := s.ListAIAccounts(mailOwner)
	other, _ := s.ListAIAccounts("u_other")
	if len(mine) != 1 || mine[0].ID != "ai_1" || len(other) != 1 || other[0].ID != "ai_2" {
		t.Fatalf("lists not scoped to owner: mine=%+v other=%+v", mine, other)
	}
	if all, _ := s.ListAllAIAccounts(); len(all) != 2 {
		t.Fatalf("list all = %+v; want 2", all)
	}

	// An update or delete that names the wrong owner finds nothing.
	stolen := theirs
	stolen.OwnerUserID = mailOwner
	stolen.APIKey = "stolen"
	if err := s.UpdateAIAccount(stolen); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update other owner's row: got %v, want ErrNotFound", err)
	}
	if err := s.DeleteAIAccount("ai_2", mailOwner); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete other owner's row: got %v, want ErrNotFound", err)
	}
	if got, _ := s.GetAIAccount("ai_2"); got.APIKey != "sk-ant-secret" {
		t.Fatalf("other owner's row changed: %+v", got)
	}

	// An account needs an owner and a provider.
	orphan := sampleAIAccount("ai_3", "Orphan")
	orphan.OwnerUserID = ""
	if err := s.CreateAIAccount(orphan); err == nil {
		t.Fatal("create without an owner: want error")
	}
	noProvider := sampleAIAccount("ai_4", "None")
	noProvider.ProviderID = ""
	if err := s.CreateAIAccount(noProvider); err == nil {
		t.Fatal("create without a provider: want error")
	}
}

// Deleting a user deletes their AI accounts and nobody else's.
func TestDeleteUserCascadesAIAccounts(t *testing.T) {
	s := openWithOwner(t)
	addUser(t, s, "u_other", RoleMember, 1_600_000_100)
	theirs := sampleAIAccount("ai_2", "Theirs")
	theirs.OwnerUserID = "u_other"
	if err := s.CreateAIAccount(theirs); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := s.CreateAIAccount(sampleAIAccount("ai_1", "Mine")); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := s.DeleteUser("u_other"); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	if _, err := s.GetAIAccount("ai_2"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted user's account survived: %v", err)
	}
	if _, err := s.GetAIAccount("ai_1"); err != nil {
		t.Fatalf("another user's account went with it: %v", err)
	}
}

// A user delete clears the values the user's AI accounts gave each app, in
// the same transaction, and leaves another user's values and plain values
// alone. It returns the bindings it found, AI and email, and
// RestoreDeletedUser puts them and the values back without overwriting a row
// written since.
func TestDeleteUserAndAccountValues(t *testing.T) {
	s := openWithOwner(t)
	addUser(t, s, "u_other", RoleMember, 1_600_000_100)
	for _, inst := range []Instance{sample("a", "app-a"), sample("b", "app-b"), sample("c", "app-c")} {
		if err := s.Create(inst); err != nil {
			t.Fatal(err)
		}
	}
	theirs := sampleAIAccount("ai_2", "Theirs")
	theirs.OwnerUserID = "u_other"
	for _, acct := range []AIAccount{sampleAIAccount("ai_1", "Mine"), theirs} {
		if err := s.CreateAIAccount(acct); err != nil {
			t.Fatal(err)
		}
	}
	vals := []InstanceConfig{{AppEnv: "K", Value: "sk", Secret: true}, {AppEnv: "M", Value: "m"}, {AppEnv: "P", Value: "keep"}}
	for _, id := range []string{"a", "b", "c"} {
		if err := s.SetInstanceConfig(id, vals); err != nil {
			t.Fatal(err)
		}
	}
	// a uses the other user's account (recorded fields); b and c use the
	// owner's (fields named by the manifest).
	if err := s.SetInstanceAIBindings("a", []AIBinding{{Slot: "ai.anthropic", AccountID: "ai_2", Envs: []string{"K", "M"}}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"b", "c"} {
		if err := s.SetInstanceAIBindings(id, []AIBinding{{Slot: "ai.anthropic", AccountID: "ai_1"}}); err != nil {
			t.Fatal(err)
		}
	}
	p := sampleProvider("mp_1", "Mine")
	if err := s.CreateMailProvider(p); err != nil {
		t.Fatal(err)
	}
	if err := s.SetInstanceMailBinding("c", p.ID); err != nil {
		t.Fatal(err)
	}
	fields := func(string, string) ([]string, error) { return []string{"K", "M"}, nil }
	noManifest := func(string, string) ([]string, error) { return nil, errors.New("no manifest") }

	if _, err := s.DeleteUserAndAccountValues("u_nobody", fields); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing user: got %v, want ErrNotFound", err)
	}
	if _, err := s.DeleteUserAndAccountValues("u_other", noManifest); err != nil {
		t.Fatalf("recorded fields must not ask the manifest: %v", err)
	}
	if _, err := s.GetUser("u_other"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("user survived: %v", err)
	}
	if got := configMap(t, s, "a"); len(got) != 1 || got["P"] != "keep" {
		t.Fatalf("a after delete = %v", got)
	}
	if got := configMap(t, s, "b"); len(got) != 3 {
		t.Fatalf("another user's values were touched: %v", got)
	}

	// A refused lookup deletes nothing.
	if _, err := s.DeleteUserAndAccountValues(mailOwner, noManifest); !errors.As(err, new(*SlotFieldsError)) {
		t.Fatalf("got %v, want *SlotFieldsError", err)
	}
	if _, err := s.GetUser(mailOwner); err != nil {
		t.Fatalf("refused delete removed the user: %v", err)
	}

	owner, _ := s.GetUser(mailOwner)
	accounts, _ := s.ListAIAccounts(mailOwner)
	d, err := s.DeleteUserAndAccountValues(mailOwner, fields)
	if err != nil || len(d.AIInstanceIDs) != 2 || len(d.AIBindings) != 2 || len(d.Cleared) != 4 ||
		len(d.MailBindings) != 1 || d.MailBindings[0].InstanceID != "c" {
		t.Fatalf("delete = %+v %v", d, err)
	}
	if got := configMap(t, s, "b"); len(got) != 1 {
		t.Fatalf("b after delete = %v", got)
	}

	// The host step failed. Meanwhile someone rebound c to another account
	// and gave it new values; b was left alone.
	if err := s.CreateUser(owner); err != nil {
		t.Fatal(err)
	}
	for _, a := range accounts {
		if err := s.CreateAIAccount(a); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateMailProvider(p); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateAIAccount(sampleAIAccount("ai_3", "Newer")); err != nil {
		t.Fatal(err)
	}
	if err := s.SetInstanceAIBindings("c", []AIBinding{{Slot: "ai.anthropic", AccountID: "ai_3"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetInstanceConfig("c", []InstanceConfig{{AppEnv: "K", Value: "sk-newer"}, {AppEnv: "P", Value: "keep"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.RestoreDeletedUser(d); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if got := configMap(t, s, "b"); got["K"] != "sk" || got["M"] != "m" || len(got) != 3 {
		t.Fatalf("b after restore = %v", got)
	}
	if bs, _ := s.ListInstanceAIBindings("b"); len(bs) != 1 || bs[0].AccountID != "ai_1" {
		t.Fatalf("b binding after restore = %+v", bs)
	}
	// c keeps the newer binding and its values, and no old value comes back
	// to it, not even M, which nothing wrote since.
	if bs, _ := s.ListInstanceAIBindings("c"); len(bs) != 1 || bs[0].AccountID != "ai_3" {
		t.Fatalf("restore overwrote the newer binding: %+v", bs)
	}
	if got := configMap(t, s, "c"); len(got) != 2 || got["K"] != "sk-newer" {
		t.Fatalf("restore mixed old values into the rebound slot: %v", got)
	}
	if got, err := s.GetInstanceMailProvider("c"); err != nil || got.ID != p.ID {
		t.Fatalf("mail binding after restore = %+v %v", got, err)
	}
}

// Bindings round-trip their models, replace per instance, list by account, and
// cascade with both the instance and the account.
func TestInstanceAIBindings(t *testing.T) {
	s := openWithOwner(t)
	for _, id := range []string{"a", "b"} {
		if err := s.Create(sample(id, "app-"+id)); err != nil {
			t.Fatalf("create instance %s: %v", id, err)
		}
	}
	for _, a := range []AIAccount{sampleAIAccount("ai_1", "Work"), sampleAIAccount("ai_2", "Home")} {
		if err := s.CreateAIAccount(a); err != nil {
			t.Fatalf("create account: %v", err)
		}
	}

	bs := []AIBinding{
		{Slot: "ai.openai_compatible", AccountID: "ai_2", Models: map[string][]string{"models.chat": {"m1", "m2"}}},
		{Slot: "ai.anthropic", AccountID: "ai_1"},
	}
	if err := s.SetInstanceAIBindings("a", bs); err != nil {
		t.Fatalf("set: %v", err)
	}
	if err := s.SetInstanceAIBindings("b", []AIBinding{{Slot: "ai.anthropic", AccountID: "ai_1"}}); err != nil {
		t.Fatalf("set b: %v", err)
	}
	got, err := s.ListInstanceAIBindings("a")
	if err != nil || len(got) != 2 {
		t.Fatalf("list a = %+v (%v)", got, err)
	}
	if got[0].Slot != "ai.anthropic" || got[0].InstanceID != "a" || len(got[0].Models) != 0 {
		t.Fatalf("first binding = %+v", got[0])
	}
	if m := got[1].Models["models.chat"]; got[1].AccountID != "ai_2" || len(m) != 2 || m[0] != "m1" || m[1] != "m2" {
		t.Fatalf("second binding = %+v", got[1])
	}

	byAcct, err := s.ListAIBindingsForAccount("ai_1")
	if err != nil || len(byAcct) != 2 || byAcct[0].InstanceID != "a" || byAcct[1].InstanceID != "b" {
		t.Fatalf("by account = %+v (%v)", byAcct, err)
	}

	// Set replaces the instance's whole set.
	if err := s.SetInstanceAIBindings("a", []AIBinding{{Slot: "ai.anthropic", AccountID: "ai_2"}}); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if got, _ := s.ListInstanceAIBindings("a"); len(got) != 1 || got[0].AccountID != "ai_2" {
		t.Fatalf("after replace = %+v", got)
	}
	// A missing account fails the foreign key.
	if err := s.SetInstanceAIBindings("a", []AIBinding{{Slot: "ai.x", AccountID: "ai_ghost"}}); err == nil {
		t.Fatal("binding to a missing account must fail")
	}

	// Deleting the account removes its bindings; the instance survives.
	if err := s.DeleteAIAccount("ai_1", mailOwner); err != nil {
		t.Fatalf("delete account: %v", err)
	}
	if got, _ := s.ListInstanceAIBindings("b"); len(got) != 0 {
		t.Fatalf("binding must cascade with the account: %+v", got)
	}
	if _, err := s.Get("b"); err != nil {
		t.Fatalf("instance must survive account delete: %v", err)
	}

	// PutAIBinding adds one row, and deleting the instance cascades it away.
	if err := s.PutAIBinding(AIBinding{InstanceID: "a", Slot: "ai.openai", AccountID: "ai_2"}); err != nil {
		t.Fatalf("put: %v", err)
	}
	if got, _ := s.ListInstanceAIBindings("a"); len(got) != 2 {
		t.Fatalf("after put = %+v", got)
	}
	if err := s.Delete("a"); err != nil {
		t.Fatalf("delete instance: %v", err)
	}
	if got, _ := s.ListAIBindingsForAccount("ai_2"); len(got) != 0 {
		t.Fatalf("binding must cascade with the instance: %+v", got)
	}
}

// configMap reads an instance's config values as app_env -> value.
func configMap(t *testing.T, s *Store, id string) map[string]string {
	t.Helper()
	cfg, err := s.GetInstanceConfig(id)
	if err != nil {
		t.Fatalf("get config %s: %v", id, err)
	}
	out := map[string]string{}
	for _, c := range cfg {
		out[c.AppEnv] = c.Value
	}
	return out
}

// A config edit that changes AI bindings writes the values and the listed
// slots' bindings together, keeps unlisted slots, and writes nothing when a
// binding names a missing account.
func TestSetInstanceConfigAndAIBindings(t *testing.T) {
	s := openWithOwner(t)
	if err := s.Create(sample("a", "app-a")); err != nil {
		t.Fatal(err)
	}
	for _, a := range []AIAccount{sampleAIAccount("ai_1", "Work"), sampleAIAccount("ai_2", "Home")} {
		if err := s.CreateAIAccount(a); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetInstanceAIBindings("a", []AIBinding{
		{Slot: "ai.anthropic", AccountID: "ai_1"},
		{Slot: "ai.openai", AccountID: "ai_1"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetInstanceConfig("a", []InstanceConfig{{AppEnv: "OLD", Value: "x"}}); err != nil {
		t.Fatal(err)
	}

	// Replace ai.anthropic with ai_2, clear nothing else; ai.openai is not listed.
	cfg := []InstanceConfig{{AppEnv: "ANTHROPIC_API_KEY", Value: "sk-2", Secret: true}}
	if err := s.SetInstanceConfigAndAIBindings("a", cfg, []string{"ai.anthropic"},
		[]AIBinding{{Slot: "ai.anthropic", AccountID: "ai_2", Models: map[string][]string{"model.chat": {"m"}}, Envs: []string{"ANTHROPIC_API_KEY"}}},
		[]AIBinding{{Slot: "ai.openai", AccountID: "ai_1"}}, nil); err != nil {
		t.Fatalf("set: %v", err)
	}
	if got := configMap(t, s, "a"); len(got) != 1 || got["ANTHROPIC_API_KEY"] != "sk-2" {
		t.Fatalf("config = %v", got)
	}
	got, _ := s.ListInstanceAIBindings("a")
	if len(got) != 2 || got[0].Slot != "ai.anthropic" || got[0].AccountID != "ai_2" || got[1].Slot != "ai.openai" || got[1].AccountID != "ai_1" {
		t.Fatalf("bindings = %+v", got)
	}
	if len(got[0].Envs) != 1 || got[0].Envs[0] != "ANTHROPIC_API_KEY" || got[1].Envs != nil {
		t.Fatalf("recorded envs = %v and %v", got[0].Envs, got[1].Envs)
	}

	// A kept binding that changed since it was read refuses the write.
	if err := s.SetInstanceConfigAndAIBindings("a", []InstanceConfig{{AppEnv: "X", Value: "x"}}, nil, nil,
		[]AIBinding{{Slot: "ai.openai", AccountID: "ai_2"}}, nil); !errors.Is(err, ErrBindingGone) {
		t.Fatalf("stale keep: got %v, want ErrBindingGone", err)
	}
	if got := configMap(t, s, "a"); got["X"] != "" {
		t.Fatalf("refused write changed the config: %v", got)
	}

	// A cleared slot is listed with no new binding.
	if err := s.SetInstanceConfigAndAIBindings("a", nil, []string{"ai.openai"}, nil, nil, nil); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if got, _ := s.ListInstanceAIBindings("a"); len(got) != 1 || got[0].Slot != "ai.anthropic" {
		t.Fatalf("after clear = %+v", got)
	}

	// A missing account rolls back the values too.
	if err := s.SetInstanceConfigAndAIBindings("a", []InstanceConfig{{AppEnv: "NEW", Value: "y"}},
		[]string{"ai.anthropic"}, []AIBinding{{Slot: "ai.anthropic", AccountID: "ai_ghost"}}, nil, nil); !errors.Is(err, ErrBindingGone) {
		t.Fatalf("binding to a missing account: got %v, want ErrBindingGone", err)
	}
	if got := configMap(t, s, "a"); len(got) != 0 {
		t.Fatalf("failed write changed the config: %v", got)
	}
	if got, _ := s.ListInstanceAIBindings("a"); len(got) != 1 || got[0].AccountID != "ai_2" {
		t.Fatalf("failed write changed the bindings: %+v", got)
	}
}

// Deleting an account clears the values it gave, in the same transaction,
// and only for slots still bound to it: a slot rebound to another account
// keeps its values. Another owner's delete finds and clears nothing, and a
// slot whose fields cannot be named refuses the whole delete.
func TestDeleteAIAccountAndValues(t *testing.T) {
	s := openWithOwner(t)
	for _, inst := range []Instance{sample("a", "app-a"), sample("b", "app-b")} {
		if err := s.Create(inst); err != nil {
			t.Fatal(err)
		}
	}
	for _, acct := range []AIAccount{sampleAIAccount("ai_1", "Work"), sampleAIAccount("ai_2", "Home")} {
		if err := s.CreateAIAccount(acct); err != nil {
			t.Fatal(err)
		}
	}
	vals := []InstanceConfig{
		{AppEnv: "ANTHROPIC_API_KEY", Value: "sk", Secret: true},
		{AppEnv: "ANTHROPIC_MODEL", Value: "m"},
		{AppEnv: "PLAIN", Value: "keep"},
	}
	for _, id := range []string{"a", "b"} {
		if err := s.SetInstanceConfig(id, vals); err != nil {
			t.Fatal(err)
		}
	}
	// a is bound to ai_1; b was rebound to ai_2 just before the delete.
	if err := s.SetInstanceAIBindings("a", []AIBinding{{Slot: "ai.anthropic", AccountID: "ai_1"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetInstanceAIBindings("b", []AIBinding{{Slot: "ai.anthropic", AccountID: "ai_2"}}); err != nil {
		t.Fatal(err)
	}
	fields := func(instanceID, slot string) ([]string, error) {
		if slot != "ai.anthropic" {
			t.Fatalf("asked for slot %s", slot)
		}
		return []string{"ANTHROPIC_API_KEY", "ANTHROPIC_MODEL"}, nil
	}

	if _, err := s.DeleteAIAccountAndValues("ai_1", "u_other", fields); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete as another owner: got %v, want ErrNotFound", err)
	}
	if got := configMap(t, s, "a"); len(got) != 3 {
		t.Fatalf("a refused delete cleared values: %v", got)
	}

	broken := errors.New("manifest unreadable")
	_, err := s.DeleteAIAccountAndValues("ai_1", mailOwner, func(string, string) ([]string, error) { return nil, broken })
	var sfe *SlotFieldsError
	if !errors.As(err, &sfe) || sfe.InstanceID != "a" || !errors.Is(err, broken) {
		t.Fatalf("delete with unreadable fields: got %v, want SlotFieldsError for a", err)
	}
	if _, err := s.GetAIAccount("ai_1"); err != nil {
		t.Fatalf("a refused delete removed the account: %v", err)
	}

	ids, err := s.DeleteAIAccountAndValues("ai_1", mailOwner, fields)
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if len(ids) != 1 || ids[0] != "a" {
		t.Fatalf("affected = %v; want [a]", ids)
	}
	if got := configMap(t, s, "a"); len(got) != 1 || got["PLAIN"] != "keep" {
		t.Fatalf("config after delete = %v", got)
	}
	if got := configMap(t, s, "b"); len(got) != 3 {
		t.Fatalf("a slot rebound to another account lost its values: %v", got)
	}
	if got, _ := s.ListInstanceAIBindings("a"); len(got) != 0 {
		t.Fatalf("bindings survived the account: %+v", got)
	}
}

// Usage lists each owner's accounts with the apps bound to them, one entry
// per app, and only that owner's accounts.
func TestAccountUsage(t *testing.T) {
	s := openWithOwner(t)
	addUser(t, s, "u_other", RoleMember, 1_600_000_100)
	a, b := sample("a", "app-a"), sample("b", "app-b")
	a.Name, b.Name = "Zeta", "Alpha"
	for _, inst := range []Instance{a, b} {
		if err := s.Create(inst); err != nil {
			t.Fatal(err)
		}
	}
	theirs := sampleAIAccount("ai_2", "Theirs")
	theirs.OwnerUserID = "u_other"
	for _, acct := range []AIAccount{sampleAIAccount("ai_1", "Work"), theirs} {
		if err := s.CreateAIAccount(acct); err != nil {
			t.Fatal(err)
		}
	}
	// Two slots of app a use ai_1: it is listed once.
	if err := s.SetInstanceAIBindings("a", []AIBinding{{Slot: "ai.anthropic", AccountID: "ai_1"}, {Slot: "ai.openai", AccountID: "ai_1"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetInstanceAIBindings("b", []AIBinding{{Slot: "ai.anthropic", AccountID: "ai_1"}, {Slot: "ai.openai", AccountID: "ai_2"}}); err != nil {
		t.Fatal(err)
	}
	use, err := s.AIAccountUsage(mailOwner)
	if err != nil {
		t.Fatal(err)
	}
	if u := use["ai_1"]; len(use) != 1 || len(u) != 2 || u[0].Name != "Alpha" || u[1].Name != "Zeta" || u[1].InstanceID != "a" {
		t.Fatalf("ai usage = %+v", use)
	}

	for _, p := range []MailProvider{sampleProvider("mp_1", "Mail"), sampleProvider("mp_2", "Unused")} {
		if err := s.CreateMailProvider(p); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"a", "b"} {
		if err := s.SetInstanceMailBinding(id, "mp_1"); err != nil {
			t.Fatal(err)
		}
	}
	mailUse, err := s.MailProviderUsage(mailOwner)
	if err != nil {
		t.Fatal(err)
	}
	if u := mailUse["mp_1"]; len(mailUse) != 1 || len(u) != 2 || u[0].Name != "Alpha" {
		t.Fatalf("mail usage = %+v", mailUse)
	}
	ids, err := s.ListMailBindingsForProvider("mp_1")
	if err != nil || len(ids) != 2 || ids[0] != "a" || ids[1] != "b" {
		t.Fatalf("bindings for provider = %v (%v)", ids, err)
	}
	if ids, _ := s.ListMailBindingsForProvider("mp_2"); len(ids) != 0 {
		t.Fatalf("unused provider has bindings: %v", ids)
	}
}

// ApplyAISlotValues writes a slot only while it is still bound to the
// account, touches no other value, and records the slot's fields.
func TestApplyAISlotValues(t *testing.T) {
	s := openWithOwner(t)
	if err := s.Create(sample("a", "app-a")); err != nil {
		t.Fatal(err)
	}
	for _, acct := range []AIAccount{sampleAIAccount("ai_1", "Work"), sampleAIAccount("ai_2", "Home")} {
		if err := s.CreateAIAccount(acct); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetInstanceAIBindings("a", []AIBinding{{Slot: "ai.anthropic", AccountID: "ai_1"}, {Slot: "ai.openai", AccountID: "ai_2"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetInstanceConfig("a", []InstanceConfig{{AppEnv: "ANTHROPIC_API_KEY", Value: "old"}, {AppEnv: "ANTHROPIC_MODEL", Value: "m"}, {AppEnv: "PLAIN", Value: "keep"}}); err != nil {
		t.Fatal(err)
	}
	writes := []SlotWrite{
		{Slot: "ai.anthropic", Envs: []string{"ANTHROPIC_API_KEY", "ANTHROPIC_MODEL"}, Values: []InstanceConfig{{AppEnv: "ANTHROPIC_API_KEY", Value: "new", Secret: true}}},
		{Slot: "ai.openai", Envs: []string{"OPENAI_API_KEY"}, Values: []InstanceConfig{{AppEnv: "OPENAI_API_KEY", Value: "not-mine"}}},
	}
	n, err := s.ApplyAISlotValues("a", "ai_1", writes, nil)
	if err != nil || n != 1 {
		t.Fatalf("applied = %d (%v); want 1", n, err)
	}
	if got := configMap(t, s, "a"); len(got) != 2 || got["ANTHROPIC_API_KEY"] != "new" || got["PLAIN"] != "keep" {
		t.Fatalf("config = %v", got)
	}
	if got, _ := s.ListInstanceAIBindings("a"); len(got[0].Envs) != 2 || got[1].Envs != nil {
		t.Fatalf("recorded envs = %v, %v", got[0].Envs, got[1].Envs)
	}

	// After the account is gone, nothing is written.
	if err := s.DeleteAIAccount("ai_1", mailOwner); err != nil {
		t.Fatal(err)
	}
	if n, err := s.ApplyAISlotValues("a", "ai_1", writes[:1], nil); err != nil || n != 0 {
		t.Fatalf("applied after delete = %d (%v); want 0", n, err)
	}
	if got := configMap(t, s, "a"); got["ANTHROPIC_API_KEY"] != "new" {
		t.Fatalf("config = %v", got)
	}
}

// A binding that recorded its fields is cleared by them; slotFields is not
// asked.
func TestDeleteAIAccountAndValuesRecordedEnvs(t *testing.T) {
	s := openWithOwner(t)
	if err := s.Create(sample("a", "app-a")); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateAIAccount(sampleAIAccount("ai_1", "Work")); err != nil {
		t.Fatal(err)
	}
	if err := s.SetInstanceAIBindings("a", []AIBinding{{Slot: "ai.anthropic", AccountID: "ai_1", Envs: []string{"K"}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetInstanceConfig("a", []InstanceConfig{{AppEnv: "K", Value: "sk"}, {AppEnv: "P", Value: "keep"}}); err != nil {
		t.Fatal(err)
	}
	ids, err := s.DeleteAIAccountAndValues("ai_1", mailOwner, func(string, string) ([]string, error) {
		t.Fatal("slotFields asked for a binding with recorded fields")
		return nil, nil
	})
	if err != nil || len(ids) != 1 {
		t.Fatalf("delete = %v (%v)", ids, err)
	}
	if got := configMap(t, s, "a"); len(got) != 1 || got["P"] != "keep" {
		t.Fatalf("config = %v", got)
	}
}

// The models of an OpenAI-compatible account round-trip through create and
// update, and an account from before the column reads as having none.
func TestAIAccountModelsRoundTrip(t *testing.T) {
	s := openWithOwner(t)
	a := sampleAIAccount("ai_srv", "My server")
	a.ProviderID = "openai_compatible"
	a.Models = map[string][]string{"chat": {"llama3"}, "embedding": {"nomic"}}
	if err := s.CreateAIAccount(a); err != nil {
		t.Fatalf("create: %v", err)
	}
	got, err := s.GetAIAccount("ai_srv")
	if err != nil || !reflect.DeepEqual(got.Models, a.Models) {
		t.Fatalf("get: %+v, %v; want models %v", got.Models, err, a.Models)
	}
	a.Models = map[string][]string{"chat": {"qwen2"}}
	a.UpdatedAt = a.UpdatedAt.Add(time.Second)
	if err := s.UpdateAIAccount(a); err != nil {
		t.Fatalf("update: %v", err)
	}
	if got, _ := s.GetAIAccount("ai_srv"); !reflect.DeepEqual(got.Models, a.Models) {
		t.Fatalf("after update models = %v; want %v", got.Models, a.Models)
	}
	plain := sampleAIAccount("ai_plain", "Plain")
	if err := s.CreateAIAccount(plain); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetAIAccount("ai_plain"); len(got.Models) != 0 {
		t.Fatalf("plain account models = %v; want none", got.Models)
	}
}
