package lifecycle

// The model an app on Antler gets: the tier the user picked while the Antler
// provider entry lists it, else the model the key came with (the default).

import (
	"context"
	"errors"
	"slices"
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
	defaults := map[string]string{}
	if len(ids) > 0 {
		defaults["chat"] = ids[0]
	}
	e.m.aiProviders = func() ([]catalog.AIProvider, error) {
		return []catalog.AIProvider{{ID: "moose", Name: "Antler", Defaults: defaults, Models: models}}, nil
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

// keepBindingSave is a config save that keeps the app's moose binding as it is,
// the way the API answers a save that re-sends it.
func keepBindingSave(e *testEnv, id string) error {
	return e.m.UpdateConfig(context.Background(), id, func(_ *manifest.Manifest, cur []store.InstanceConfig, _ []store.AIBinding) (ConfigChange, error) {
		return ConfigChange{Values: cur}, nil
	})
}

func TestSaveKeepingTheBindingDropsAModelTheEntryNoLongerLists(t *testing.T) {
	e, f := mooseEnv(t)
	antlerTiers(e, "moose-medium", "moose-large")
	inst, err := mooseInstallPicking(t, e, "moose-large")
	if err != nil {
		t.Fatal(err)
	}
	// Still listed: nothing changes.
	if err := keepBindingSave(e, inst.ID); err != nil {
		t.Fatal(err)
	}
	if got := appModel(t, e, inst.ID); got != "moose-large" {
		t.Fatalf("app model while listed = %q, want the pick", got)
	}
	// Unavailable entry: nothing changes.
	e.m.aiProviders = unavailable["empty catalog"]
	if err := keepBindingSave(e, inst.ID); err != nil {
		t.Fatal(err)
	}
	if got := boundModel(t, e, inst.ID); got != "moose-large" {
		t.Fatalf("recorded model with no entry = %q, want the pick", got)
	}
	// Withdrawn: the save drops it, without asking for a key.
	antlerTiers(e, "moose-medium")
	if err := keepBindingSave(e, inst.ID); err != nil {
		t.Fatal(err)
	}
	if got := appModel(t, e, inst.ID); got != "moose-medium" {
		t.Fatalf("app model after the pick left = %q, want the default", got)
	}
	if got := boundModel(t, e, inst.ID); got != "moose-medium" {
		t.Fatalf("recorded model after the pick left = %q, want the default", got)
	}
	if len(f.issued) != 1 {
		t.Fatalf("keys issued = %v, want only the install's", f.issued)
	}
}

const mooseListManifest = `
id: mooselist
manifest_version: 1
name: Moose List
version: "1.0"
compose_file: compose.yml
main_service: app
main_port: 8080
preferred_slugs: [mooselist]
permissions:
  internet: true
  lan: false
config:
  - app_env: LLM_MODELS
    title: "Models"
    description: "d"
    separator: ";"
    role: ai.openai_compatible.models.chat
`

func TestManagedValuesKeepEverySelectedModelOfAList(t *testing.T) {
	man, err := manifest.Parse([]byte(mooseListManifest))
	if err != nil {
		t.Fatal(err)
	}
	k := ManagedKey{Models: map[string]string{"chat": "moose-medium"}}
	picks := map[string][]string{"models.chat": {"moose-large", "moose-gone", "moose-medium"}}
	prov := &catalog.AIProvider{ID: "moose", Models: []catalog.AIModel{
		{ID: "moose-medium", Types: []string{"chat"}}, {ID: "moose-large", Types: []string{"chat"}},
		{ID: "moose-gone", Types: []string{"embedding"}},
	}}
	values, models := managedValues(man, "ai.openai_compatible", k, picks, prov)
	if values["LLM_MODELS"] != "moose-large;moose-medium" || !slices.Equal(models["models.chat"], []string{"moose-large", "moose-medium"}) {
		t.Fatalf("listed ones kept: values = %v models = %v", values, models)
	}
	// An unavailable entry keeps all of them.
	values, _ = managedValues(man, "ai.openai_compatible", k, picks, nil)
	if values["LLM_MODELS"] != "moose-large;moose-gone;moose-medium" {
		t.Fatalf("no entry: values = %v", values)
	}
	// None listed: the key's model.
	values, models = managedValues(man, "ai.openai_compatible", k, map[string][]string{"models.chat": {"moose-gone"}}, prov)
	if values["LLM_MODELS"] != "moose-medium" || !slices.Equal(models["models.chat"], []string{"moose-medium"}) {
		t.Fatalf("none listed: values = %v models = %v", values, models)
	}
}

// TestEntryModelForWithoutADefault: a save that finds a recorded model withdrawn
// falls back to the entry's default for the type, else to the first model it
// lists with the type, else to nothing.
func TestEntryModelForWithoutADefault(t *testing.T) {
	prov := &catalog.AIProvider{
		ID: "moose",
		Models: []catalog.AIModel{
			{ID: "moose-embed", Types: []string{"embedding"}},
			{ID: "moose-small", Types: []string{"chat"}},
			{ID: "moose-large", Types: []string{"chat"}},
		},
	}
	if got := entryModelFor(prov, "chat"); got != "moose-small" {
		t.Fatalf("no default: got %q, want the first chat model", got)
	}
	prov.Defaults = map[string]string{"chat": "moose-large"}
	if got := entryModelFor(prov, "chat"); got != "moose-large" {
		t.Fatalf("with a default: got %q", got)
	}
	if got := entryModelFor(prov, "image"); got != "" {
		t.Fatalf("no model of the type: got %q", got)
	}
}
