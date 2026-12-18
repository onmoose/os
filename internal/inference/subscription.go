package inference

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"
)

// The subscription read: what the box is paying for, as the control plane
// answers GET /api/box/subscription. It is a CONTRACT like the rest of this
// package: the names below are the wire's, a field is only ever added, and
// encoding/json drops one the box does not model, so a new field is shown on a
// box only once the box reads it.
//
// The box never changes a subscription. It shows the answer, and the answer's
// links are where its owner changes it.

// Price is an amount in the currency's smallest unit (cents for eur) for one
// interval ("month").
type Price struct {
	Amount   int64  `json:"amount"`
	Currency string `json:"currency"`
	Interval string `json:"interval"`
}

// BoxPlan is the box itself: its name and size, and what it costs.
type BoxPlan struct {
	Name     string `json:"name"`
	CPUs     int    `json:"cpus"`
	MemoryGB int    `json:"memory_gb"`
	DiskGB   int    `json:"disk_gb"`
	Price    Price  `json:"price"`
}

// Extra is one thing the box pays for besides its size and its plan. Kind says
// what it is; a kind the box does not know is kept and shown by its name and
// price, so a new kind needs no box update.
type Extra struct {
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	Price Price  `json:"price"`
}

// Window is how much of one window of use is taken. OpensAt is when a full
// window opens again, RFC 3339, and is absent for a window with room left.
type Window struct {
	UsedPercent float64 `json:"used_percent"`
	OpensAt     string  `json:"opens_at,omitempty"`
}

// Usage is the use of an Antler plan. Any part may be absent.
type Usage struct {
	Period    *Window `json:"period,omitempty"`
	FiveHours *Window `json:"five_hours,omitempty"`
	Week      *Window `json:"week,omitempty"`
}

// Antler is the box's AI plan. A box with no plan has none (Subscription.Antler
// is nil), and Usage may be absent.
type Antler struct {
	Level int    `json:"level"`
	Name  string `json:"name"`
	// Description is a short line about the plan. Optional: absent from an
	// answer that carries none.
	Description string `json:"description,omitempty"`
	Price       Price  `json:"price"`
	Usage       *Usage `json:"usage,omitempty"`
}

// Links are where the owner changes the subscription, in the control plane's
// own pages. The box opens them in the owner's browser and reads nothing back.
type Links struct {
	ChangeSize   string `json:"change_size"`
	ChangeAntler string `json:"change_antler"`
}

// Subscription is the answer. Billed false means the box is not billed through
// the control plane: it has no Billing page and is offered no Antler.
type Subscription struct {
	Billed bool     `json:"billed"`
	Box    *BoxPlan `json:"box,omitempty"`
	Extras []Extra  `json:"extras"`
	Antler *Antler  `json:"antler,omitempty"`
	Links  Links    `json:"links"`
}

// ParseSubscription reads an answer. Unknown fields are ignored, and a null or
// absent extras list is an empty one.
func ParseSubscription(raw []byte) (Subscription, error) {
	var s Subscription
	if err := json.Unmarshal(raw, &s); err != nil {
		return Subscription{}, err
	}
	if s.Extras == nil {
		s.Extras = []Extra{}
	}
	return s, nil
}

// MetaSubscription keeps the last good answer and when it was read, so a restart
// with the control plane out of reach still knows it.
const MetaSubscription = "inference_subscription"

const (
	// minRefreshGap is the shortest time between two reads from the control
	// plane: a page that asks every few seconds, or several pages at once, make
	// one call.
	minRefreshGap = 4 * time.Second
	// StaleAfter is how old an answer may be before the Billing page says when it
	// was read. The box reads every ten minutes, so an older answer means the
	// control plane has not been reachable for a while.
	StaleAfter = 15 * time.Minute
)

// SubscriptionState is the last good answer with the time it was read.
type SubscriptionState struct {
	// Answer is nil until a read has worked.
	Answer *Subscription
	// ReadAt is when Answer was read; zero until a read has worked.
	ReadAt time.Time
	// Unreachable is whether the latest try failed. Answer stays: nothing is
	// removed because a read failed.
	Unreachable bool
}

// Known is whether any read has worked.
func (s SubscriptionState) Known() bool { return s.Answer != nil }

// Stale is whether the answer is older than StaleAfter at now, or the latest try
// failed.
func (s SubscriptionState) Stale(now time.Time) bool {
	return s.Unreachable || (s.Known() && now.Sub(s.ReadAt) > StaleAfter)
}

// storedSubscription is what MetaSubscription holds.
type storedSubscription struct {
	ReadAt int64        `json:"read_at"`
	Answer Subscription `json:"answer"`
}

// loadSubscription reads the kept answer. One that cannot be read is dropped
// and logged: the next read makes a new one.
func (s *Service) loadSubscription() {
	v, ok, err := s.meta.Get(MetaSubscription)
	if err != nil || !ok || v == "" {
		if err != nil {
			slog.Warn("inference: read the kept subscription failed", "err", err)
		}
		return
	}
	var st storedSubscription
	if err := json.Unmarshal([]byte(v), &st); err != nil || st.ReadAt <= 0 {
		slog.Warn("inference: the kept subscription is not readable; it is read again")
		return
	}
	if st.Answer.Extras == nil {
		st.Answer.Extras = []Extra{}
	}
	s.subState = SubscriptionState{Answer: &st.Answer, ReadAt: time.Unix(st.ReadAt, 0)}
}

// Subscription is the last good answer, without a call.
func (s *Service) Subscription() SubscriptionState {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	return s.subState
}

// subscriptionTimeout bounds one read, so a control plane that hangs does not
// hold a page's ask for the client's 30 seconds. A variable for the tests.
var subscriptionTimeout = 5 * time.Second

// RefreshSubscription reads the subscription from the control plane and returns
// the state after. It never queues: a read already in flight, a try within
// minRefreshGap of the last one (stamped when a call ends, so a slow outage does
// not shorten the gap), and a box that is not registered all make no call and
// return the state as it is. A failed read leaves the last good answer and marks
// the state unreachable. A read that shows a plan makes the box's Antler account
// (OnPlan).
func (s *Service) RefreshSubscription(ctx context.Context) SubscriptionState {
	if !s.Status().Registered || !s.refreshMu.TryLock() {
		return s.Subscription()
	}
	defer s.refreshMu.Unlock()
	s.subMu.Lock()
	tooSoon := !s.lastTry.IsZero() && s.now().Sub(s.lastTry) < minRefreshGap
	s.subMu.Unlock()
	if tooSoon {
		return s.Subscription()
	}
	callCtx, cancel := context.WithTimeout(ctx, subscriptionTimeout)
	sub, err := s.client.Subscription(callCtx)
	cancel()
	now := s.now()
	if err != nil {
		s.noteCallError(err)
		s.logReadFailure(err)
		s.subMu.Lock()
		s.lastTry = now
		s.subState.Unreachable = true
		st := s.subState
		s.subMu.Unlock()
		return st
	}
	s.subMu.Lock()
	s.lastTry = now
	s.subFailure = ""
	s.subState = SubscriptionState{Answer: &sub, ReadAt: now}
	st := s.subState
	s.subMu.Unlock()
	raw, merr := json.Marshal(storedSubscription{ReadAt: now.Unix(), Answer: sub})
	if merr == nil {
		merr = s.meta.Set(MetaSubscription, string(raw))
	}
	if merr != nil {
		slog.Warn("inference: keeping the subscription failed", "err", merr)
	}
	s.applyPlan(sub)
	return st
}

// logReadFailure says a failed read once per outage: a route the control plane
// does not have (404) once at Info, any other failure once at Warn, and again
// only when the kind of failure changes or after a read that worked. Between,
// it is Debug.
func (s *Service) logReadFailure(err error) {
	kind := "unreachable"
	var e *Error
	if errors.As(err, &e) {
		switch {
		case e.Status == http.StatusNotFound:
			kind = "not_found"
		case e.Status != 0:
			kind = fmt.Sprintf("%d %s", e.Status, e.Code)
		}
	}
	s.subMu.Lock()
	same := s.subFailure == kind
	s.subFailure = kind
	s.subMu.Unlock()
	switch {
	case same:
		slog.Debug("inference: the subscription could not be read; the last answer stays", "err", err)
	case kind == "not_found":
		slog.Info("inference: the control plane has no subscription route; the box has no Billing page or Antler plan until it does", "err", err)
	default:
		slog.Warn("inference: the subscription could not be read; the last answer stays", "err", err)
	}
}

// applyPlan makes the box-level Antler account when the answer shows a billed
// box with a plan. Nothing removes it: a box whose plan goes away keeps the
// account, its bindings and its keys. A failure is logged and tried again at the
// next read.
func (s *Service) applyPlan(sub Subscription) {
	if !sub.Billed || sub.Antler == nil || s.onPlan == nil {
		return
	}
	if err := s.onPlan(); err != nil {
		slog.Error("inference: making the Antler account failed; it is tried again at the next read", "err", err)
	}
}

// Plan is the box's Antler plan from the last good answer: nil with no answer, a
// box that is not billed, or no plan.
func (s *Service) Plan() *Antler {
	st := s.Subscription()
	if st.Answer == nil || !st.Answer.Billed {
		return nil
	}
	return st.Answer.Antler
}
