package lifecycle

// The model an app on Antler gets: the tier the user picked while the Antler
// provider entry lists it, else the model the key came with (the default).

import (
	"context"
	"errors"
	"testing"

	"github.com/onmoose/os/internal/catalog"
	"github.com/onmoose/os/internal/manifest"
	"github.com/onmoose/os/internal/store"
)

// antlerTiers makes the Antler entry list the given chat models.
func antlerTiers(e *testEnv, ids ...string) {
	var models []catalog.AIModel
	for _, id := range ids {
		models = append(models, catalog.AIModel{ID: id, Name: id, Types: []string{"chat"}})
	}
	e.m.aiProviders = func() ([]catalog.AIProvider, error) {
		return []catalog.AIProvider{{ID: "moose", Name: "Antler", Models: models}}, nil
	}
}

func appModel(t *testing.T, e *testEnv, id string) string {
	t.Helper()
	return readOverrideEnv(t, e, id).Services["app"].Environment["LLM_MODEL"]
}

func boundModel(t *testing.T, e *testEnv, id string) string {
	t.Helper()
	b, err := e.store.ListInstanceAIBindings(id)
	if err != nil || len(b) != 1 || len(b[0].Models["model.chat"]) != 1 {
		t.Fatalf("bindings = %+v (%v)", b, err)
	}
	return b[0].Models["model.chat"][0]
}

func TestPickedTierIsKeptAtInstall(t *testing.T) {
	e, _ := mooseEnv(t)
	antlerTiers(e, "moose-medium", "moose-large")
	inst, err := mooseInstallPicking(t, e, "moose-large")
	if err != nil {
		t.Fatal(err)
	}
	if got := appModel(t, e, inst.ID); got != "moose-large" {
		t.Fatalf("app model = %q, want the pick", got)
	}
	if got := boundModel(t, e, inst.ID); got != "moose-large" {
		t.Fatalf("recorded model = %q, want the pick", got)
	}
}

func TestNoPickGetsTheKeysModel(t *testing.T) {
	e, _ := mooseEnv(t)
	antlerTiers(e, "moose-medium", "moose-large")
	inst, err := mooseInstall(t, e)
	if err != nil {
		t.Fatal(err)
	}
	if got := appModel(t, e, inst.ID); got != "moose-medium" {
		t.Fatalf("app model = %q, want the default", got)
	}
	if got := boundModel(t, e, inst.ID); got != "moose-medium" {
		t.Fatalf("recorded model = %q, want the default", got)
	}
}

func TestPickNoLongerListedGetsTheKeysModel(t *testing.T) {
	e, _ := mooseEnv(t)
	antlerTiers(e, "moose-medium")
	inst, err := mooseInstallPicking(t, e, "moose-large")
	if err != nil {
		t.Fatal(err)
	}
	if got := appModel(t, e, inst.ID); got != "moose-medium" {
		t.Fatalf("app model = %q, want the default", got)
	}
	if got := boundModel(t, e, inst.ID); got != "moose-medium" {
		t.Fatalf("recorded model = %q, want the default", got)
	}
}

// unavailable makes each way the Antler entry can be unavailable in turn.
var unavailable = map[string]func() ([]catalog.AIProvider, error){
	"read error":     func() ([]catalog.AIProvider, error) { return nil, errors.New("no catalog") },
	"empty catalog":  func() ([]catalog.AIProvider, error) { return nil, nil },
	"no moose entry": func() ([]catalog.AIProvider, error) { return []catalog.AIProvider{{ID: "other", Name: "x"}}, nil },
}

func TestUnavailableEntryKeepsThePickAtInstall(t *testing.T) {
	for name, read := range unavailable {
		t.Run(name, func(t *testing.T) {
			e, _ := mooseEnv(t)
			e.m.aiProviders = read
			inst, err := mooseInstallPicking(t, e, "moose-large")
			if err != nil {
				t.Fatal(err)
			}
			if got := appModel(t, e, inst.ID); got != "moose-large" {
				t.Fatalf("app model = %q, want the pick", got)
			}
			if got := boundModel(t, e, inst.ID); got != "moose-large" {
				t.Fatalf("recorded model = %q, want the pick", got)
			}
		})
	}
}

func TestUnavailableEntryWithNothingRecordedGetsTheKeysModel(t *testing.T) {
	e, _ := mooseEnv(t)
	e.m.aiProviders = unavailable["read error"]
	inst, err := mooseInstall(t, e)
	if err != nil {
		t.Fatal(err)
	}
	if got := appModel(t, e, inst.ID); got != "moose-medium" {
		t.Fatalf("app model = %q, want the key's model", got)
	}
}

func TestUnavailableEntryKeepsThePickAtReissue(t *testing.T) {
	for name, read := range unavailable {
		t.Run(name, func(t *testing.T) {
			e, _ := mooseEnv(t)
			antlerTiers(e, "moose-medium", "moose-large")
			inst, err := mooseInstallPicking(t, e, "moose-large")
			if err != nil {
				t.Fatal(err)
			}
			e.m.aiProviders = read
			if err := e.m.ReissueManagedKey(context.Background(), inst.ID, ""); err != nil {
				t.Fatal(err)
			}
			if got := appModel(t, e, inst.ID); got != "moose-large" {
				t.Fatalf("app model = %q, want the pick", got)
			}
			if got := boundModel(t, e, inst.ID); got != "moose-large" {
				t.Fatalf("recorded model = %q, want the pick", got)
			}
		})
	}
}

func TestUnavailableEntryKeepsThePickAtConfigSave(t *testing.T) {
	e, _ := mooseEnv(t)
	antlerTiers(e, "moose-medium", "moose-large")
	inst, err := mooseInstallPicking(t, e, "moose-large")
	if err != nil {
		t.Fatal(err)
	}
	e.m.aiProviders = unavailable["empty catalog"]
	err = e.m.UpdateConfig(context.Background(), inst.ID, func(man *manifest.Manifest, cur []store.InstanceConfig, _ []store.AIBinding) (ConfigChange, error) {
		change, _ := mooseBindChange(man, cur, nil)
		change.Bindings[0].Models["model.chat"] = []string{"moose-large"}
		return change, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := appModel(t, e, inst.ID); got != "moose-large" {
		t.Fatalf("app model = %q, want the pick", got)
	}
	if got := boundModel(t, e, inst.ID); got != "moose-large" {
		t.Fatalf("recorded model = %q, want the pick", got)
	}
}

func TestReissueKeepsThePickWhileListedAndDropsItWhenNot(t *testing.T) {
	e, _ := mooseEnv(t)
	antlerTiers(e, "moose-medium", "moose-large")
	inst, err := mooseInstallPicking(t, e, "moose-large")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.m.ReissueManagedKey(context.Background(), inst.ID, ""); err != nil {
		t.Fatal(err)
	}
	if got := appModel(t, e, inst.ID); got != "moose-large" {
		t.Fatalf("app model after reissue = %q, want the pick", got)
	}
	if got := boundModel(t, e, inst.ID); got != "moose-large" {
		t.Fatalf("recorded model after reissue = %q, want the pick", got)
	}
	antlerTiers(e, "moose-medium")
	if err := e.m.ReissueManagedKey(context.Background(), inst.ID, ""); err != nil {
		t.Fatal(err)
	}
	if got := appModel(t, e, inst.ID); got != "moose-medium" {
		t.Fatalf("app model after the pick left = %q, want the default", got)
	}
	if got := boundModel(t, e, inst.ID); got != "moose-medium" {
		t.Fatalf("recorded model after the pick left = %q, want the default", got)
	}
}

func TestConfigSaveKeepsThePickedTier(t *testing.T) {
	e, _ := mooseEnv(t)
	antlerTiers(e, "moose-medium", "moose-large")
	inst, err := mooseInstall(t, e)
	if err != nil {
		t.Fatal(err)
	}
	err = e.m.UpdateConfig(context.Background(), inst.ID, func(man *manifest.Manifest, cur []store.InstanceConfig, _ []store.AIBinding) (ConfigChange, error) {
		change, _ := mooseBindChange(man, cur, nil)
		change.Bindings[0].Models["model.chat"] = []string{"moose-large"}
		return change, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := appModel(t, e, inst.ID); got != "moose-large" {
		t.Fatalf("app model = %q, want the pick", got)
	}
	if got := boundModel(t, e, inst.ID); got != "moose-large" {
		t.Fatalf("recorded model = %q, want the pick", got)
	}
}
