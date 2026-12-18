package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/onmoose/os/internal/inference"
	"github.com/onmoose/os/internal/lifecycle"
	"github.com/onmoose/os/internal/profile"
	"github.com/onmoose/os/internal/store"
)

// Antler on a hosted box (internal/inference; the provider id and the code say
// "moose"). The brain makes its signing key, registers it, reads the box's
// subscription from the control plane, makes the box-level account once the box
// has a plan, and then asks for one key per app that uses it. The appliance has
// none of this: it has no cloud origin and no seed, and the account never exists
// there.

// mooseProviderID and mooseAccountLabel are the provider id of the box-level
// account, which the provider data lists under the same id, and the name it
// shows under.
const (
	mooseProviderID   = "moose"
	mooseAccountLabel = "Antler"
)

// metaStore adapts the store's box_meta to inference.Meta.
type metaStore struct{ st *store.Store }

func (m metaStore) Get(key string) (string, bool, error) {
	v, err := m.st.GetBoxMeta(key)
	if errors.Is(err, store.ErrNotFound) {
		return "", false, nil
	}
	return v, err == nil, err
}

func (m metaStore) Set(key, value string) error { return m.st.SetBoxMeta(key, value) }

// managedAI adapts the service to the lifecycle's ManagedAI. An error leaves it
// in plain words, because it ends up in an install or save job's message.
type managedAI struct{ svc *inference.Service }

func (m managedAI) IssueKey(ctx context.Context, instanceID string) (lifecycle.ManagedKey, error) {
	k, err := m.svc.IssueKey(ctx, instanceID)
	if err != nil {
		return lifecycle.ManagedKey{}, inference.Plain(err)
	}
	return lifecycle.ManagedKey{KeyID: k.KeyID, Key: k.Key, BaseURL: k.BaseURL, Models: k.Models}, nil
}

func (m managedAI) RevokeKey(ctx context.Context, keyID string) { m.svc.RevokeKey(ctx, keyID) }

func (m managedAI) Available() bool { return m.svc.Available() }

// keyBook is the service's view of the apps' keys: the store holds them, and the
// lifecycle gives an app a new one.
type keyBook struct {
	st   *store.Store
	life *lifecycle.Manager
}

func (k keyBook) Holders() ([]inference.Holder, error) {
	rows, err := k.st.ListInferenceKeys()
	if err != nil {
		return nil, err
	}
	out := make([]inference.Holder, 0, len(rows))
	for _, r := range rows {
		out = append(out, inference.Holder{InstanceID: r.InstanceID, KeyID: r.KeyID, Key: r.Key, BaseURL: r.BaseURL})
	}
	return out, nil
}

func (k keyBook) SetError(instanceID, code string, opensAt time.Time) error {
	return k.st.SetInferenceKeyError(instanceID, code, opensAt)
}

func (k keyBook) Reissue(ctx context.Context, instanceID, revokedKeyID string) error {
	return k.life.ReissueManagedKey(ctx, instanceID, revokedKeyID)
}

// seedUpdateTarget is the update_target_url of the provisioning seed, empty when
// the seed is absent or names none. Unlike the box's identity, it is read at
// every start and never kept: it is configuration, which host-agent reads the
// same way.
func seedUpdateTarget(path string) (string, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var s profile.Seed
	if err := json.Unmarshal(b, &s); err != nil {
		return "", err
	}
	return strings.TrimSpace(s.UpdateTargetURL), nil
}

// startInference starts Antler on a hosted box with an identity and returns
// the service, or nil when this box has none (the appliance, a box with no
// box-id) or it cannot start. It sets the service on the lifecycle manager and
// runs registration in the background, so a cloud that is slow or down never
// holds up the brain.
func startInference(ctx context.Context, prof profile.Profile, boxID string, enr profile.EnrollmentCredentials, cfg config, st *store.Store, life *lifecycle.Manager) *inference.Service {
	if prof != profile.Hosted || boxID == "" {
		return nil
	}
	if !enr.Complete() {
		slog.Warn("inference: the box has no acme-dns credentials to register with; Antler stays off", "box_id", boxID)
		return nil
	}
	target, err := seedUpdateTarget(cfg.seedPath)
	if err != nil {
		slog.Error("inference: read the update target from the seed failed; Antler stays off", "err", err)
		return nil
	}
	origin, err := inference.ResolveOrigin(target, cfg.updateTargetURL)
	if err != nil {
		slog.Error("inference: no usable cloud origin; Antler stays off", "err", err)
		return nil
	}
	svc, err := inference.New(inference.Options{
		BoxID: boxID, Origin: origin,
		Enrollment: inference.Credentials{Username: enr.Username, Password: enr.Password},
		Meta:       metaStore{st}, HTTP: inference.NewHTTPClient(),
		OnPlan: func() error {
			now := time.Now()
			return st.EnsureBoxAIAccount(store.AIAccount{
				ID: store.BoxAIAccountID, ProviderID: mooseProviderID, Label: mooseAccountLabel,
				CreatedAt: now, UpdatedAt: now,
			})
		},
	})
	if err != nil {
		slog.Error("inference: could not start; Antler stays off", "err", err)
		return nil
	}
	svc.SetKeyBook(keyBook{st: st, life: life})
	life.SetManagedAI(managedAI{svc})
	go svc.Run(ctx)
	slog.Info("inference: started", "box_id", boxID, "origin", origin, "registered", svc.Status().Registered)
	return svc
}
