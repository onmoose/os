package lifecycle

// Models picked for a slot an app already has on Antler, and the key row written
// together with the values it belongs to.

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/onmoose/os/internal/manifest"
	"github.com/onmoose/os/internal/store"
)

// pickModel saves the app as it is with a new chat model for its Antler slot.
func pickModel(e *testEnv, id, model string) error {
	return e.m.UpdateConfig(context.Background(), id, func(_ *manifest.Manifest, cur []store.InstanceConfig, _ []store.AIBinding) (ConfigChange, error) {
		return ConfigChange{Values: cur, ManagedPicks: map[string]map[string][]string{
			"ai.openai_compatible": {"model.chat": {model}},
		}}, nil
	})
}

func TestPickedModelOnAKeptSlotAsksForNoKey(t *testing.T) {
	for _, tc := range []struct {
		name   string
		listed []string // nil: the Antler entry is unavailable
		want   string
	}{
		{"entry unavailable", nil, "moose-large"},
		{"listed", []string{"moose-medium", "moose-large"}, "moose-large"},
		{"not listed gets the default", []string{"moose-small"}, "moose-small"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, f := mooseEnv(t)
			inst, err := mooseInstall(t, e)
			if err != nil {
				t.Fatal(err)
			}
			if tc.listed != nil {
				antlerTiers(e, tc.listed...)
			}
			if err := pickModel(e, inst.ID, "moose-large"); err != nil {
				t.Fatal(err)
			}
			if got := appModel(t, e, inst.ID); got != tc.want {
				t.Fatalf("app model = %q, want %q", got, tc.want)
			}
			if got := boundModel(t, e, inst.ID); got != tc.want {
				t.Fatalf("recorded model = %q, want %q", got, tc.want)
			}
			if len(f.issued) != 1 || len(f.revoked) != 0 {
				t.Fatalf("issued %v, revoked %v: a model change asks for no key", f.issued, f.revoked)
			}
		})
	}
}

// An edit that binds another slot to the account gets a new key, and the kept
// slot gets it with the model the edit picked for it. Only one slot of a real
// app can be filled by Antler, so the second one here has no fields.
func TestPickedModelOnAKeptSlotWithANewBinding(t *testing.T) {
	e, f := mooseEnv(t)
	inst, err := mooseInstall(t, e)
	if err != nil {
		t.Fatal(err)
	}
	err = e.m.UpdateConfig(context.Background(), inst.ID, func(_ *manifest.Manifest, cur []store.InstanceConfig, _ []store.AIBinding) (ConfigChange, error) {
		return ConfigChange{
			Values: cur, Slots: []string{"ai.anthropic"},
			Bindings:     []store.AIBinding{{Slot: "ai.anthropic", AccountID: store.BoxAIAccountID}},
			ManagedPicks: map[string]map[string][]string{"ai.openai_compatible": {"model.chat": {"moose-large"}}},
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	app := readOverrideEnv(t, e, inst.ID).Services["app"].Environment
	if len(f.issued) != 2 || app["LLM_API_KEY"] != "msk_ik_2" || app["LLM_MODEL"] != "moose-large" {
		t.Fatalf("issued %v, env = %v", f.issued, app)
	}
	bs, _ := e.store.ListInstanceAIBindings(inst.ID)
	for _, b := range bs {
		if b.Slot == "ai.openai_compatible" && b.Models["model.chat"][0] != "moose-large" {
			t.Fatalf("bindings = %+v", bs)
		}
	}
}

// failKeyRows makes every write of a key row fail.
func failKeyRows(t *testing.T, e *testEnv) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(e.stateDir, "moose.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER fail_key BEFORE INSERT ON instance_inference_keys BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
}

func TestConfigEditWhoseKeyRowFailsWritesNothing(t *testing.T) {
	e, f := mooseEnv(t)
	man := mustLoadApp(t, e.m, "mooseapp")
	inst, err := e.m.Install(context.Background(), man, Owner{UserID: "u_admin", Username: "admin"}, store.ScopeHousehold, nil, "",
		[]store.InstanceConfig{{AppEnv: "PLAIN", Value: "before"}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	failKeyRows(t, e)
	if err := e.m.UpdateConfig(context.Background(), inst.ID, mooseBindChange); err == nil {
		t.Fatal("save with a failing key row succeeded")
	}
	if cfg := mustConfig(t, e, inst.ID); len(cfg) != 1 || cfg[0].Value != "before" {
		t.Fatalf("config = %+v", cfg)
	}
	if bs, _ := e.store.ListInstanceAIBindings(inst.ID); len(bs) != 0 {
		t.Fatalf("bindings = %+v", bs)
	}
	if _, err := e.store.GetInferenceKey(inst.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("key row: %v", err)
	}
	if len(f.revoked) != 1 || f.revoked[0] != "ik_1" {
		t.Fatalf("revoked = %v", f.revoked)
	}
}

func TestReissueWhoseKeyRowFailsWritesNothing(t *testing.T) {
	e, f := mooseEnv(t)
	inst, err := mooseInstall(t, e)
	if err != nil {
		t.Fatal(err)
	}
	failKeyRows(t, e)
	if err := e.m.ReissueManagedKey(context.Background(), inst.ID, ""); err == nil {
		t.Fatal("reissue with a failing key row succeeded")
	}
	for _, c := range mustConfig(t, e, inst.ID) {
		if c.AppEnv == "LLM_API_KEY" && c.Value != "msk_ik_1" {
			t.Fatalf("the config holds a key no row names: %q", c.Value)
		}
	}
	if k, _ := e.store.GetInferenceKey(inst.ID); k.KeyID != "ik_1" {
		t.Fatalf("key row = %+v", k)
	}
	if len(f.revoked) != 1 || f.revoked[0] != "ik_2" {
		t.Fatalf("revoked = %v", f.revoked)
	}
}
