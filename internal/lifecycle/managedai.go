package lifecycle

// Apps bound to the box-level moose AI account (store.BoxAIAccountID). Unlike a
// user's AI account, which holds one key a user typed, this account has no key of
// its own: each app instance gets a key of its own from the inference service
// (internal/inference), written into the app's fields with the service's base
// URL and model, and revoked when the app is uninstalled or its binding goes.
//
// The API resolves a binding to this account with placeholder values, enough
// for the `required` and `requires` checks. The values the app really gets are
// written here, because the key is asked for per instance and the instance id
// exists only inside the install. Every path that can bind or unbind an app
// (install, a config edit, a revoked key, the cancel in Settings, an uninstall)
// goes through this file, so the key row, the bindings and the fields cannot
// disagree.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/onmoose/os/internal/manifest"
	"github.com/onmoose/os/internal/store"
)

// ManagedKey is a key the inference service made for an app instance.
type ManagedKey struct {
	KeyID string
	// Key is the key itself, known only from the answer that made it.
	Key string
	// BaseURL is where an app calls the service with the key.
	BaseURL string
	// Models maps a job ("chat") to the model name the app asks for.
	Models map[string]string
}

// ManagedAI is the lifecycle's view of the inference service, consumer-side.
type ManagedAI interface {
	// IssueKey asks for a key for an app instance. Asking again for an instance
	// that has one makes a new key and the service revokes the old.
	IssueKey(ctx context.Context, instanceID string) (ManagedKey, error)
	// RevokeKey revokes a key. It does not fail: a revoke the service cannot take
	// now is kept and retried by the implementation.
	RevokeKey(ctx context.Context, keyID string)
	// Available is false while an admin has cancelled moose's access. A cancel
	// sets it before it clears any app, so a bind that checks it after it
	// wrote its binding is either seen by the clear or sees the cancel.
	Available() bool
}

// SetManagedAI sets the inference service. Without it, an app cannot be bound to
// the moose account (the account does not exist either).
func (m *Manager) SetManagedAI(a ManagedAI) { m.managed = a }

// ErrManagedAICancelled is the job error when moose's access was cancelled while
// an install or a save was binding an app to it. The app is left unbound.
var ErrManagedAICancelled = errors.New("moose AI was turned off while this was saving, so the app was not set up with it. Turn it on in Settings and pick it again")

// ErrManagedAIOff is returned when an app is bound to the moose account on a box
// that has no inference service.
var ErrManagedAIOff = errors.New("moose AI is not available on this box")

// placeholderKey is what the API resolves a binding to this account with. Its
// values only have to be non-empty; managedValues replaces them.
var placeholderKey = ManagedKey{Key: "pending", BaseURL: "https://pending.invalid/v1", Models: map[string]string{"chat": "pending"}}

// PlaceholderSlotValues are the values the API gives a slot bound to the moose
// account before the key exists, and the models of the binding. They are never
// written to an app: bindManaged replaces them.
func PlaceholderSlotValues(man *manifest.Manifest, slot string) (map[string]string, map[string][]string) {
	return managedValues(man, slot, placeholderKey)
}

// managedValues is what a moose key writes into one slot of an app: its key, base
// URL and chat model, by app_env, and the models the binding records by model
// setting. Only the OpenAI-compatible slot can be filled, and only its chat
// model: moose serves no other kind of model. A field of the slot with no value
// here is cleared.
func managedValues(man *manifest.Manifest, slot string, k ManagedKey) (map[string]string, map[string][]string) {
	values := map[string]string{}
	models := map[string][]string{}
	for env, r := range man.FillableRoles() {
		if r.Slot() != slot || r.Protocol != manifest.ProtocolOpenAICompatible {
			continue
		}
		switch r.Attribute {
		case manifest.AttrAPIKey:
			values[env] = k.Key
		case manifest.AttrBaseURL:
			values[env] = k.BaseURL
		case manifest.AttrModel, manifest.AttrModels:
			if name := k.Models[r.ModelType]; name != "" {
				values[env] = name
				models[r.Attribute+"."+r.ModelType] = []string{name}
			}
		}
	}
	return values, models
}

// slotEnvs are the app_env names of every fillable field of a slot.
func slotEnvs(man *manifest.Manifest, slot string) []string {
	var envs []string
	for _, f := range man.Config {
		if r, ok := man.FillableRoles()[f.AppEnv]; ok && r.Slot() == slot {
			envs = append(envs, f.AppEnv)
		}
	}
	return envs
}

// withSlotValues returns cfg with the fields of slot set to values: the old
// values of the slot go, and each value is written with the field's secret flag.
func withSlotValues(man *manifest.Manifest, cfg []store.InstanceConfig, slot string, values map[string]string) []store.InstanceConfig {
	envs := slotEnvs(man, slot)
	out := make([]store.InstanceConfig, 0, len(cfg)+len(values))
	for _, c := range cfg {
		if !slices.Contains(envs, c.AppEnv) {
			out = append(out, c)
		}
	}
	for _, f := range man.Config {
		if v := values[f.AppEnv]; v != "" {
			out = append(out, store.InstanceConfig{AppEnv: f.AppEnv, Value: v, Secret: f.Secret})
		}
	}
	return out
}

func isManaged(b store.AIBinding) bool { return b.AccountID == store.BoxAIAccountID }

// bindManagedAtInstall asks for the key of a new instance when one of its
// bindings is to the moose account, and puts the key's values in place of the
// placeholders. It returns the key, nil when no binding is to the account.
func (m *Manager) bindManagedAtInstall(ctx context.Context, id string, man *manifest.Manifest, cfg []store.InstanceConfig, bindings []store.AIBinding) ([]store.InstanceConfig, []store.AIBinding, *ManagedKey, error) {
	if !slices.ContainsFunc(bindings, isManaged) {
		return cfg, bindings, nil, nil
	}
	if m.managed == nil {
		return nil, nil, nil, ErrManagedAIOff
	}
	k, err := m.managed.IssueKey(ctx, id)
	if err != nil {
		return nil, nil, nil, err
	}
	out := slices.Clone(bindings)
	for i, b := range out {
		if !isManaged(b) {
			continue
		}
		values, models := managedValues(man, b.Slot, k)
		cfg = withSlotValues(man, cfg, b.Slot, values)
		out[i].Models = models
	}
	return cfg, out, &k, nil
}

// putManagedKey records the key an instance holds.
func (m *Manager) putManagedKey(id string, k ManagedKey) error {
	return m.store.PutInferenceKey(store.InferenceKey{
		InstanceID: id, KeyID: k.KeyID, Key: k.Key, BaseURL: k.BaseURL, UpdatedAt: time.Now(),
	})
}

// bindManagedInChange is bindManagedAtInstall for a config edit. When the edit
// binds a slot to the moose account, one key serves every moose slot of the
// app (the service has one key per instance, and asking again revokes the old
// one), so the app's other moose slots get the new key too. It returns the key,
// nil when the edit binds no slot to the account.
func (m *Manager) bindManagedInChange(ctx context.Context, id string, man *manifest.Manifest, bound []store.AIBinding, change ConfigChange) (ConfigChange, *ManagedKey, error) {
	if !slices.ContainsFunc(change.Bindings, isManaged) {
		return change, nil, nil
	}
	if m.managed == nil {
		return change, nil, ErrManagedAIOff
	}
	k, err := m.managed.IssueKey(ctx, id)
	if err != nil {
		return change, nil, err
	}
	out := ConfigChange{Values: change.Values, Slots: slices.Clone(change.Slots), Bindings: slices.Clone(change.Bindings)}
	for i, b := range out.Bindings {
		if !isManaged(b) {
			continue
		}
		values, models := managedValues(man, b.Slot, k)
		out.Values = withSlotValues(man, out.Values, b.Slot, values)
		out.Bindings[i].Models = models
	}
	// A moose slot the edit leaves alone keeps its binding but gets the new key.
	for _, b := range bound {
		if !isManaged(b) || slices.Contains(out.Slots, b.Slot) {
			continue
		}
		values, models := managedValues(man, b.Slot, k)
		out.Values = withSlotValues(man, out.Values, b.Slot, values)
		b.Models = models
		out.Slots = append(out.Slots, b.Slot)
		out.Bindings = append(out.Bindings, b)
	}
	return out, &k, nil
}

// settleManagedKey makes the key row follow a config edit that committed. A new
// key is recorded. An app that no longer has a moose slot loses its row and its
// key is revoked. If the new key cannot be recorded, it is revoked and the error
// returned: the row would name the old key while the app holds the new one, and
// the revoked key is found by the app's own check, which asks for another.
func (m *Manager) settleManagedKey(ctx context.Context, id string, issued *ManagedKey) error {
	if issued != nil {
		if err := m.putManagedKey(id, *issued); err != nil {
			if m.managed != nil {
				m.managed.RevokeKey(ctx, issued.KeyID)
			}
			return fmt.Errorf("record the app's AI key: %w", err)
		}
		return nil
	}
	bound, err := m.store.ListInstanceAIBindings(id)
	if err != nil {
		return fmt.Errorf("read bindings to settle the AI key: %w", err)
	}
	if slices.ContainsFunc(bound, isManaged) {
		return nil
	}
	m.dropManagedKey(ctx, id)
	return nil
}

// dropManagedKey deletes an instance's key row and revokes its key. Nothing
// happens for an instance with no key.
func (m *Manager) dropManagedKey(ctx context.Context, id string) {
	k, err := m.store.GetInferenceKey(id)
	if errors.Is(err, store.ErrNotFound) {
		return
	}
	if err != nil {
		slog.Error("read an app's inference key failed", "instance_id", id, "err", err)
		return
	}
	if err := m.store.DeleteInferenceKey(id); err != nil {
		slog.Error("delete an app's inference key row failed", "instance_id", id, "err", err)
	}
	if m.managed != nil {
		m.managed.RevokeKey(ctx, k.KeyID)
	}
}

// ReissueManagedKey gives an app a new key and restarts it with it. It is the
// re-request rule: the inference service said the app's key was revoked. The new
// key goes into every moose slot of the app. An app that is no longer bound to
// the account is left alone. The error is the service's own when it refused, so
// the caller can say why in plain words. revokedKeyID is the key found revoked:
// if the app holds another one by the time its lock is taken (a save replaced
// it while the check was probing), nothing is done, so one revoke does not
// make a second key and a second restart. Empty means whatever key it holds.
func (m *Manager) ReissueManagedKey(ctx context.Context, id, revokedKeyID string) error {
	if m.managed == nil {
		return ErrManagedAIOff
	}
	var issued *ManagedKey
	_, err := m.restampOne(ctx, id, func(inst store.Instance) (bool, error) {
		man, err := m.loadInstanceManifest(inst.ID)
		if err != nil {
			return false, fmt.Errorf("load manifest: %w", err)
		}
		bound, err := m.store.ListInstanceAIBindings(inst.ID)
		if err != nil {
			return false, fmt.Errorf("read bindings: %w", err)
		}
		var slots []store.AIBinding
		for _, b := range bound {
			if isManaged(b) {
				slots = append(slots, b)
			}
		}
		if len(slots) == 0 {
			return false, nil
		}
		if revokedKeyID != "" {
			cur, err := m.store.GetInferenceKey(inst.ID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return false, fmt.Errorf("read key: %w", err)
			}
			if err == nil && cur.KeyID != revokedKeyID {
				return false, nil
			}
		}
		k, err := m.managed.IssueKey(ctx, inst.ID)
		if err != nil {
			return false, err
		}
		issued = &k
		var writes []store.SlotWrite
		for _, b := range slots {
			values, _ := managedValues(man, b.Slot, k)
			w := store.SlotWrite{Slot: b.Slot, Envs: []string{}}
			for _, f := range man.Config {
				if !slices.Contains(slotEnvs(man, b.Slot), f.AppEnv) {
					continue
				}
				w.Envs = append(w.Envs, f.AppEnv)
				if v := values[f.AppEnv]; v != "" {
					w.Values = append(w.Values, store.InstanceConfig{AppEnv: f.AppEnv, Value: v, Secret: f.Secret})
				}
			}
			writes = append(writes, w)
		}
		applied, err := m.store.ApplyAISlotValues(inst.ID, store.BoxAIAccountID, writes)
		if err != nil {
			// Nothing was written, so no row will ever name the new key: revoke
			// it here or nothing can.
			m.managed.RevokeKey(ctx, k.KeyID)
			issued = nil
			return false, fmt.Errorf("persist config: %w", err)
		}
		if applied == 0 {
			// Unbound since the read (a cancel, for one): the new key has no app.
			m.managed.RevokeKey(ctx, k.KeyID)
			issued = nil
			return false, nil
		}
		if err := m.putManagedKey(inst.ID, k); err != nil {
			// The app holds the new key and the row names the old one. Revoking
			// the new key makes the app's own check ask for another.
			m.managed.RevokeKey(ctx, k.KeyID)
			return true, fmt.Errorf("record key: %w", err)
		}
		if err := m.restampConfigEnv(inst.ID, man); err != nil {
			// The row names the new key but the app's file still holds the
			// revoked one. Left live, the new key would pass the app's check
			// and the write would never be tried again. Revoked, the check
			// finds the row's key revoked and asks again, which retries it.
			m.managed.RevokeKey(ctx, k.KeyID)
			return false, fmt.Errorf("rewrite override: %w", err)
		}
		return true, nil
	})
	if err != nil && issued != nil {
		slog.Warn("re-issued key not fully applied", "instance_id", id, "err", err)
	}
	return err
}

// ClearManagedAI takes the moose account away from every app: the values its
// bindings gave are cleared from the apps, the bindings and the key rows go,
// and the ids of the apps it changed come back, for the restart (RestampConfig).
// The account stays, so it can be bound again. The caller has revoked the keys.
func (m *Manager) ClearManagedAI() ([]string, error) {
	return m.store.ClearAIAccountBindings(store.BoxAIAccountID, m.managedSlotFields)
}

// clearInstanceManagedAI takes the moose account away from one app only: its
// bindings, their values and its key row. A save that lost to a cancel undoes
// itself with it, and leaves every other app, and the restart of them, to the
// cancel.
func (m *Manager) clearInstanceManagedAI(id string) error {
	_, err := m.store.ClearInstanceAIAccountBindings(id, store.BoxAIAccountID, m.managedSlotFields)
	return err
}

// managedSlotFields names the fields of an app's slot, for the clears.
func (m *Manager) managedSlotFields(instanceID, slot string) ([]string, error) {
	man, err := m.InstanceManifest(instanceID)
	if err != nil {
		return nil, err
	}
	envs := slotEnvs(man, slot)
	if len(envs) == 0 {
		return nil, fmt.Errorf("the manifest has no slot %s", slot)
	}
	return envs, nil
}
