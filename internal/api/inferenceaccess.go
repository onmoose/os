package api

// Antler on a hosted box (the provider id and the code say "moose"): the
// box-level account every user can bind apps to (internal/inference). The account belongs to the box, not to a
// user, and has no key of its own: each app that uses it gets a key of its own,
// and the account stays out of the way of the user-account routes (an edit or a
// delete of it is a 404, like any account that is not the caller's). The account
// exists only once the box has a plan (billing.go), and is kept if the plan goes.
//
// There is no box-wide switch: an app uses Antler only because a user picked it
// for that app, and changes it in that app's settings.

import (
	"context"
	"errors"
	"sort"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/onmoose/os/internal/inference"
	"github.com/onmoose/os/internal/store"
)

// InferenceAccess is what the API needs of the box's AI service, consumer-side.
type InferenceAccess interface {
	Status() inference.Status
	// Subscription is the last good answer of the control plane's subscription
	// read, without a call.
	Subscription() inference.SubscriptionState
	// RefreshSubscription reads it again, at most once in a few seconds; a read
	// that is too soon, or that fails, returns the state as it is.
	RefreshSubscription(ctx context.Context) inference.SubscriptionState
}

// SetInference gives the server the box's AI service. Called once at startup,
// before the server serves. Without it there is no moose account.
func (s *Server) SetInference(a InferenceAccess) { s.inference = a }

// boxAIAccount is the moose account when apps can be bound to it: the service
// is registered and the box is not known to be unbilled. ok is false otherwise.
func (s *Server) boxAIAccount() (store.AIAccount, bool, error) {
	if s.inference == nil || !s.inference.Status().Available() || s.notBilled() {
		return store.AIAccount{}, false, nil
	}
	return s.boxAIAccountRow()
}

// notBilled is true when the last good read of the subscription says the control
// plane does not bill this box. Such a box is offered no Antler, even if an
// earlier version made the account at registration; the account, its bindings
// and its keys stay. With no good read yet, it is false.
func (s *Server) notBilled() bool {
	a := s.inference.Subscription().Answer
	return a != nil && !a.Billed
}

// boxAIAccountRow is the account row. ok is false
// until the account is made, which happens at the box's first plan.
func (s *Server) boxAIAccountRow() (store.AIAccount, bool, error) {
	if s.inference == nil {
		return store.AIAccount{}, false, nil
	}
	a, err := s.store.GetAIAccount(store.BoxAIAccountID)
	if errors.Is(err, store.ErrNotFound) {
		// Registered, but the box has had no plan, so the account is not made.
		return store.AIAccount{}, false, nil
	}
	if err != nil {
		return store.AIAccount{}, false, err
	}
	a.Label = s.antlerLabel()
	return a, true, nil
}

// antlerLabel is what the box-level account is called: the plan's name when it
// is known ("Antler 20"), else "Antler". The row's own label is not used: it was
// written before the rename.
func (s *Server) antlerLabel() string {
	if s.inference != nil {
		if a := s.inference.Subscription().Answer; a != nil && a.Billed && a.Antler != nil && strings.TrimSpace(a.Antler.Name) != "" {
			return strings.TrimSpace(a.Antler.Name)
		}
	}
	return "Antler"
}

func (s *Server) registerInferenceAccess(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "get-moose-ai", Method: "GET", Path: "/api/v1/ai-services/moose",
		Summary: "Whether Antler can be used on this box, whether the box needs a plan first, and which apps use it",
	}, s.getMooseAI)
}

// MooseAIDTO is the state of Antler on this box.
type MooseAIDTO struct {
	// Offered is true when this box has the Antler account: a hosted box that
	// registered and has had a plan. The Settings entry is hidden otherwise.
	Offered bool `json:"offered"`
	// NeedsPlan is true on a hosted box that is billed and has no plan yet, so
	// Antler is offered as a link to the plan. The account does not exist until
	// the plan does. False once the account exists, and on a box that is not
	// billed, or whose subscription has not been read.
	NeedsPlan bool `json:"needs_plan"`
	// PlanName is the plan's name ("Antler 20") when it is known.
	PlanName string `json:"plan_name,omitempty"`
	// PlanDescription is a short line about the plan, when the control plane
	// sent one.
	PlanDescription string `json:"plan_description,omitempty"`
	// ChangePlanURL is where the owner changes the plan, to open in a new tab.
	// Only the owner is given it, and only while the box has a plan.
	ChangePlanURL string `json:"change_plan_url,omitempty"`
	// GetAntlerURL is where the box's owner gets a plan, to open in a new tab.
	// Only the owner is given it, and only while NeedsPlan is true.
	GetAntlerURL string `json:"get_antler_url,omitempty"`
	// UsedBy lists the apps bound to moose's AI that the caller can see,
	// ordered by name: another user's personal app is left out.
	UsedBy []AppUseDTO `json:"used_by"`
}

// getMooseAI answers for every signed-in user. With refresh=true it first reads
// the subscription again (at most once in a few seconds, however many ask), so a
// page waiting for a plan sees it come; the read makes the account.
func (s *Server) getMooseAI(ctx context.Context, in *struct {
	Refresh bool `query:"refresh" doc:"Read the subscription from the control plane first (rate limited)."`
}) (*struct{ Body MooseAIDTO }, error) {
	id, err := mailCaller(ctx)
	if err != nil {
		return nil, err
	}
	out := &struct{ Body MooseAIDTO }{}
	out.Body.UsedBy = []AppUseDTO{}
	if s.inference == nil {
		return out, nil
	}
	if in.Refresh {
		s.inference.RefreshSubscription(ctx)
	}
	st := s.inference.Status()
	_, hasAccount, err := s.boxAIAccountRow()
	if err != nil {
		return nil, huma.Error500InternalServerError("read the Antler account failed", err)
	}
	out.Body.Offered = st.Registered && hasAccount && !s.notBilled()
	if sub := s.inference.Subscription().Answer; sub != nil && st.Registered && sub.Billed {
		if sub.Antler != nil {
			out.Body.PlanName = strings.TrimSpace(sub.Antler.Name)
			out.Body.PlanDescription = strings.TrimSpace(sub.Antler.Description)
			if s.isBoxOwner(ctx) {
				out.Body.ChangePlanURL = webLink(sub.Links.ChangeAntler)
			}
		}
		if !hasAccount && sub.Antler == nil {
			out.Body.NeedsPlan = true
			if s.isBoxOwner(ctx) {
				out.Body.GetAntlerURL = webLink(sub.Links.ChangeAntler)
			}
		}
	}
	bs, err := s.store.ListAIBindingsForAccount(store.BoxAIAccountID)
	if err != nil {
		return nil, huma.Error500InternalServerError("read the apps that use Antler failed", err)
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
			return nil, huma.Error500InternalServerError("read the apps that use Antler failed", err)
		case !canSee(id, inst):
			// Another user's personal app stays hidden, as everywhere else.
			continue
		}
		out.Body.UsedBy = append(out.Body.UsedBy, AppUseDTO{InstanceID: b.InstanceID, Name: inst.Name})
	}
	sort.SliceStable(out.Body.UsedBy, func(i, j int) bool { return out.Body.UsedBy[i].Name < out.Body.UsedBy[j].Name })
	return out, nil
}
