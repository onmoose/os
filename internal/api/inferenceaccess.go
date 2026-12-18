package api

// moose's AI on a hosted box: the box-level account every user can bind apps
// to, and the admin's switch that cancels it (internal/inference). The account
// belongs to the box, not to a user, and has no key of its own: each app that
// uses it gets a key of its own, and the account stays out of the way of the
// user-account routes (an edit or a delete of it is a 404, like any account that
// is not the caller's).
//
// Cancelling revokes every app's key, takes the AI settings out of the apps that
// used moose, and restarts them. They then show "needs setup". Turning it back
// on only makes moose available to bind again: the apps are bound by hand.

import (
	"context"
	"errors"
	"log/slog"
	"sort"

	"github.com/danielgtaylor/huma/v2"

	"github.com/onmoose/os/internal/audit"
	"github.com/onmoose/os/internal/inference"
	"github.com/onmoose/os/internal/store"
)

// InferenceAccess is what the API needs of the box's AI service, consumer-side.
type InferenceAccess interface {
	Status() inference.Status
	// SetCancelled records that moose's access is cancelled (true) or on.
	SetCancelled(cancelled bool) error
	// RevokeAll revokes every app key the box holds.
	RevokeAll(ctx context.Context) error
}

// SetInference gives the server the box's AI service. Called once at startup,
// before the server serves. Without it there is no moose account.
func (s *Server) SetInference(a InferenceAccess) { s.inference = a }

// boxAIAccount is the moose account when apps can be bound to it: the service
// is registered and access is not cancelled. ok is false otherwise.
func (s *Server) boxAIAccount() (store.AIAccount, bool, error) {
	if s.inference == nil || !s.inference.Status().Available() {
		return store.AIAccount{}, false, nil
	}
	a, err := s.store.GetAIAccount(store.BoxAIAccountID)
	if errors.Is(err, store.ErrNotFound) {
		// Registered, but the account is not made yet (it is made right after
		// registration).
		return store.AIAccount{}, false, nil
	}
	if err != nil {
		return store.AIAccount{}, false, err
	}
	return a, true, nil
}

func (s *Server) registerInferenceAccess(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "get-moose-ai", Method: "GET", Path: "/api/v1/ai-services/moose",
		Summary: "Whether moose's AI can be used on this box, and which apps use it",
	}, s.getMooseAI)
	huma.Register(api, huma.Operation{
		OperationID: "set-moose-ai", Method: "PUT", Path: "/api/v1/ai-services/moose",
		Summary: "Turn moose's AI on, or cancel it: revoke every app's key and clear it from the apps (admin; cancelling needs elevation)",
	}, s.setMooseAI)
}

// MooseAIDTO is the state of moose's AI on this box.
type MooseAIDTO struct {
	// Offered is true when this box has moose's AI at all: a hosted box whose
	// AI service answered its registration. The Settings entry is hidden
	// otherwise.
	Offered bool `json:"offered"`
	// Enabled is false while an admin has cancelled access.
	Enabled bool `json:"enabled"`
	// UsedBy lists the apps bound to moose's AI that the caller can see,
	// ordered by name: another user's personal app is left out.
	UsedBy []AppUseDTO `json:"used_by"`
}

func (s *Server) getMooseAI(ctx context.Context, _ *struct{}) (*struct{ Body MooseAIDTO }, error) {
	id, err := mailCaller(ctx)
	if err != nil {
		return nil, err
	}
	out := &struct{ Body MooseAIDTO }{}
	out.Body.UsedBy = []AppUseDTO{}
	if s.inference == nil {
		return out, nil
	}
	st := s.inference.Status()
	out.Body.Offered = st.Registered
	out.Body.Enabled = st.Available()
	bs, err := s.store.ListAIBindingsForAccount(store.BoxAIAccountID)
	if err != nil {
		return nil, huma.Error500InternalServerError("read the apps that use moose's AI failed", err)
	}
	seen := map[string]bool{}
	for _, b := range bs {
		if seen[b.InstanceID] {
			continue
		}
		seen[b.InstanceID] = true
		inst, err := s.store.Get(b.InstanceID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			// A binding whose app is gone names nothing a member may see; an
			// admin sees its id.
			if !id.IsAdmin() {
				continue
			}
			inst = store.Instance{ID: b.InstanceID, Name: b.InstanceID}
		case err != nil:
			return nil, huma.Error500InternalServerError("read the apps that use moose's AI failed", err)
		case !canSee(id, inst):
			// Another user's personal app stays hidden, as everywhere else.
			continue
		}
		out.Body.UsedBy = append(out.Body.UsedBy, AppUseDTO{InstanceID: b.InstanceID, Name: inst.Name})
	}
	sort.SliceStable(out.Body.UsedBy, func(i, j int) bool { return out.Body.UsedBy[i].Name < out.Body.UsedBy[j].Name })
	return out, nil
}

// MooseAIBody is the request: turn moose's AI on (true) or cancel it (false).
type MooseAIBody struct {
	Enabled bool `json:"enabled"`
}

// MooseAISetDTO is the answer. JobID is the job that restarts the apps a cancel
// cleared, empty when no app used moose.
type MooseAISetDTO struct {
	Enabled bool   `json:"enabled"`
	JobID   string `json:"job_id,omitempty"`
}

// setMooseAI turns moose's AI on or cancels it. Both are admin only. A cancel
// is elevation-class, so it needs the password re-prompt and audits success and
// failure. The order of a cancel matters:
//  1. The cancelled flag is set first, so a key the service reports revoked
//     meanwhile is not replaced by the re-request rule.
//  2. Every key is revoked at the service. If that fails, nothing else has
//     changed: the flag is put back and the admin is told to try again.
//  3. The apps' values and bindings are cleared in one store transaction, then a
//     job rewrites and restarts the apps. A failure after step 2 leaves the
//     cancel in force (the keys are gone), and trying again finishes it.
func (s *Server) setMooseAI(ctx context.Context, in *struct{ Body MooseAIBody }) (*struct{ Body MooseAISetDTO }, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if s.inference == nil || !s.inference.Status().Registered {
		return nil, huma.Error404NotFound("moose's AI is not available on this box")
	}
	tgt := audit.Target{Kind: auditTargetAIAccount, ID: store.BoxAIAccountID}
	if in.Body.Enabled {
		if err := s.inference.SetCancelled(false); err != nil {
			s.auditor.Record(ctx, audit.ActionAIInferenceEnable, tgt, nil, false)
			return nil, huma.Error500InternalServerError("could not turn moose's AI on", err)
		}
		s.auditor.Record(ctx, audit.ActionAIInferenceEnable, tgt, nil, true)
		return &struct{ Body MooseAISetDTO }{Body: MooseAISetDTO{Enabled: true}}, nil
	}

	if err := requireElevated(ctx); err != nil {
		return nil, err
	}
	wasCancelled := !s.inference.Status().Available()
	if err := s.inference.SetCancelled(true); err != nil {
		s.auditor.Record(ctx, audit.ActionAIInferenceCancel, tgt, nil, false)
		return nil, huma.Error500InternalServerError("could not cancel moose's AI", err)
	}
	if err := s.inference.RevokeAll(ctx); err != nil {
		if !wasCancelled {
			if rerr := s.inference.SetCancelled(false); rerr != nil {
				slog.Error("inference: could not put access back after a failed cancel", "err", rerr)
			}
		}
		slog.Warn("inference: cancel failed at the service", "err", err)
		s.auditor.Record(ctx, audit.ActionAIInferenceCancel, tgt, map[string]any{"step": "revoke"}, false)
		return nil, huma.Error502BadGateway(inference.PlainMessage(err) + " Nothing was changed.")
	}
	ids, err := s.life.ClearManagedAI()
	if err != nil {
		slog.Error("inference: clear the apps after a cancel failed", "err", err)
		s.auditor.Record(ctx, audit.ActionAIInferenceCancel, tgt, map[string]any{"step": "clear"}, false)
		return nil, huma.Error500InternalServerError("The keys were revoked, but the apps could not be cleared. Cancel again to finish.", err)
	}
	s.auditor.Record(ctx, audit.ActionAIInferenceCancel, tgt, map[string]any{"apps": len(ids)}, true)
	out := &struct{ Body MooseAISetDTO }{Body: MooseAISetDTO{Enabled: false}}
	if len(ids) > 0 {
		job := s.jobs.run("ai-inference-cancel", func(job *Job) (map[string]any, error) {
			job.setStep("updating_apps")
			if err := s.life.RestampConfig(context.Background(), ids); err != nil {
				return nil, err
			}
			return map[string]any{"apps": len(ids)}, nil
		})
		out.Body.JobID = job.ID
	}
	return out, nil
}
