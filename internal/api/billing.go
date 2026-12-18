package api

// The Billing page of a hosted box (SETTINGS.md # Billing): what the box is paying
// for, read from the control plane's subscription answer
// (internal/inference/subscription.go) and shown to the box's owner, read-only.
// The box never changes a subscription; the answer's links open the control
// plane's own pages in a new tab. Only the owner may read it, here and not only
// in the UI: the answer holds the prices and the links to change them.

import (
	"context"
	"net/url"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/onmoose/os/internal/auth"
	"github.com/onmoose/os/internal/inference"
	"github.com/onmoose/os/internal/profile"
	"github.com/onmoose/os/internal/store"
)

func (s *Server) registerBilling(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "get-billing", Method: "GET", Path: "/api/v1/billing",
		Summary: "What a hosted box is paying for, as the control plane last answered (owner only)",
	}, s.getBilling)
}

// isBoxOwner is whether the caller is the hosted box's owner, the account the
// portal handshake created. It is false on an appliance.
func (s *Server) isBoxOwner(ctx context.Context) bool {
	id, ok := auth.FromContext(ctx)
	if !ok || s.profile != profile.Hosted {
		return false
	}
	ownerID, err := s.store.GetBoxMeta(store.BoxMetaOwnerUserID)
	return err == nil && ownerID != "" && ownerID == id.User.ID
}

// webLink is u when it is an http or https address with a host, else "". A link
// in the control plane's answer is opened in the owner's browser, so no other
// scheme (javascript:, data:) passes through.
func webLink(u string) string {
	u = strings.TrimSpace(u)
	p, err := url.Parse(u)
	if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" {
		return ""
	}
	return u
}

// PriceDTO is an amount in the currency's smallest unit (cents for eur) for one
// interval.
type PriceDTO struct {
	Amount   int64  `json:"amount"`
	Currency string `json:"currency"`
	Interval string `json:"interval"`
}

func priceDTO(p inference.Price) PriceDTO {
	return PriceDTO{Amount: p.Amount, Currency: strings.ToLower(p.Currency), Interval: p.Interval}
}

// BillingBoxDTO is the box itself.
type BillingBoxDTO struct {
	Name     string   `json:"name"`
	CPUs     int      `json:"cpus"`
	MemoryGB int      `json:"memory_gb"`
	DiskGB   int      `json:"disk_gb"`
	Price    PriceDTO `json:"price"`
}

// BillingExtraDTO is one extra, shown by name and price whatever its kind.
type BillingExtraDTO struct {
	Kind  string   `json:"kind"`
	Name  string   `json:"name"`
	Price PriceDTO `json:"price"`
}

// UsageWindowDTO is how much of one window is taken. OpensAt, an RFC 3339 time,
// is when a full window opens again.
type UsageWindowDTO struct {
	UsedPercent float64 `json:"used_percent"`
	OpensAt     string  `json:"opens_at,omitempty"`
}

// BillingUsageDTO is the use of the plan; any part may be absent.
type BillingUsageDTO struct {
	Period    *UsageWindowDTO `json:"period,omitempty"`
	FiveHours *UsageWindowDTO `json:"five_hours,omitempty"`
	Week      *UsageWindowDTO `json:"week,omitempty"`
}

// BillingAntlerDTO is the box's Antler plan.
type BillingAntlerDTO struct {
	Level int    `json:"level"`
	Name  string `json:"name"`
	// Description is a short line about the plan; absent when the control plane
	// sent none.
	Description string           `json:"description,omitempty"`
	Price       PriceDTO         `json:"price"`
	Usage       *BillingUsageDTO `json:"usage,omitempty"`
}

// BillingLinksDTO are the addresses that open in a new tab. An empty one hides
// its button.
type BillingLinksDTO struct {
	ChangeSize   string `json:"change_size,omitempty"`
	ChangeAntler string `json:"change_antler,omitempty"`
}

// BillingDTO is the Billing page.
type BillingDTO struct {
	// Billed is whether the box is billed through the control plane. False means
	// no Billing page, and no Antler.
	Billed bool `json:"billed"`
	// ReadAt is when the answer was read, as unix seconds; 0 when it never has
	// been.
	ReadAt int64 `json:"read_at"`
	// Stale is true when the answer is older than fifteen minutes, or the latest
	// read failed: the page says when it was read.
	Stale bool `json:"stale"`
	// Unreachable is true when the latest read failed. What is shown is the last
	// good answer.
	Unreachable bool              `json:"unreachable"`
	Box         *BillingBoxDTO    `json:"box,omitempty"`
	Extras      []BillingExtraDTO `json:"extras"`
	Antler      *BillingAntlerDTO `json:"antler,omitempty"`
	Links       BillingLinksDTO   `json:"links"`
}

// getBilling answers the box's owner only. With refresh=true it reads the
// subscription again first (rate limited in the service, so a page on a timer
// makes few calls).
func (s *Server) getBilling(ctx context.Context, in *struct {
	Refresh bool `query:"refresh" doc:"Read the subscription from the control plane first (rate limited)."`
}) (*struct{ Body BillingDTO }, error) {
	if _, err := mailCaller(ctx); err != nil {
		return nil, err
	}
	if s.inference == nil {
		return nil, huma.Error404NotFound("This box has no billing page.")
	}
	if !s.isBoxOwner(ctx) {
		return nil, huma.Error403Forbidden("Only the owner of this box can see its billing.")
	}
	st := s.inference.Subscription()
	if in.Refresh {
		st = s.inference.RefreshSubscription(ctx)
	}
	out := &struct{ Body BillingDTO }{Body: BillingDTO{Extras: []BillingExtraDTO{}}}
	b := &out.Body
	b.Unreachable = st.Unreachable
	b.Stale = st.Stale(time.Now())
	if st.Answer == nil {
		return out, nil
	}
	a := st.Answer
	b.ReadAt = st.ReadAt.Unix()
	b.Billed = a.Billed
	if !a.Billed {
		return out, nil
	}
	if a.Box != nil {
		b.Box = &BillingBoxDTO{Name: a.Box.Name, CPUs: a.Box.CPUs, MemoryGB: a.Box.MemoryGB, DiskGB: a.Box.DiskGB, Price: priceDTO(a.Box.Price)}
	}
	for _, e := range a.Extras {
		b.Extras = append(b.Extras, BillingExtraDTO{Kind: e.Kind, Name: e.Name, Price: priceDTO(e.Price)})
	}
	if a.Antler != nil {
		b.Antler = &BillingAntlerDTO{Level: a.Antler.Level, Name: a.Antler.Name, Description: strings.TrimSpace(a.Antler.Description), Price: priceDTO(a.Antler.Price), Usage: usageDTO(a.Antler.Usage)}
	}
	b.Links = BillingLinksDTO{ChangeSize: webLink(a.Links.ChangeSize), ChangeAntler: webLink(a.Links.ChangeAntler)}
	return out, nil
}

func usageDTO(u *inference.Usage) *BillingUsageDTO {
	if u == nil {
		return nil
	}
	return &BillingUsageDTO{Period: windowDTO(u.Period), FiveHours: windowDTO(u.FiveHours), Week: windowDTO(u.Week)}
}

// windowDTO clamps the percentage to 0 to 100 and drops a reopening time that is
// not an RFC 3339 time.
func windowDTO(w *inference.Window) *UsageWindowDTO {
	if w == nil {
		return nil
	}
	pct := w.UsedPercent
	if pct < 0 || pct != pct {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	out := &UsageWindowDTO{UsedPercent: pct}
	if t, err := time.Parse(time.RFC3339, w.OpensAt); err == nil {
		out.OpensAt = t.UTC().Format(time.RFC3339)
	}
	return out
}
