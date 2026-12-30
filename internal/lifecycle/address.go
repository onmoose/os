package lifecycle

// The address of a built app (#688, APP_HOSTING.md # The dashboard). The owner
// picks it before the app exists, because it is easiest to choose before anybody
// has the link.

import (
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/onmoose/os/internal/catalog"
	"github.com/onmoose/os/internal/manifest"
	"github.com/onmoose/os/internal/store"
)

// maxAddress leaves room for a suffix in a DNS label.
const maxAddress = 40

var addressShape = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// Why an address cannot be taken, in words for the owner.
const (
	addressBad      = "Use only letters, numbers and single dashes."
	addressReserved = "This name is reserved."
	addressTaken    = "Another app already uses this address."
	addressInStore  = "This name belongs to an app in the store."
)

// AddressError refuses an address.
type AddressError struct{ Reason string }

func (e *AddressError) Error() string { return e.Reason }

// Address is what moose says about one.
type Address struct {
	Slug string
	Free bool
	// Reason says why it is not free.
	Reason string
	// Suggestion is a free one near it, when it is not free.
	Suggestion string
	// Domain is what comes after the slug.
	Domain string
}

// addressFrom cleans a folder's name, or what somebody typed, into a slug.
func addressFrom(name string) string {
	s := manifest.Slug(name)
	if len(s) > maxAddress {
		s = strings.TrimRight(s[:maxAddress], "-")
	}
	return s
}

// addressProblem is why slug cannot be the address of a new built app, "" when
// it can.
func (m *Manager) addressProblem(slug string) (string, error) {
	switch {
	case len(slug) > maxAddress || !addressShape.MatchString(slug):
		return addressBad, nil
	case reservedSlugs[slug]:
		return addressReserved, nil
	}
	taken, err := m.store.SlugTaken(slug)
	if err != nil {
		return "", fmt.Errorf("look for the address: %w", err)
	}
	if taken {
		return addressTaken, nil
	}
	// A store app must still get its own address. With no catalog there is
	// nothing to compare with.
	apps, err := m.catalog.List()
	if err != nil {
		slog.Warn("address: read the catalog", "slug", slug, "err", err)
	}
	for _, a := range apps {
		if slices.Contains(catalog.Slugs(a), slug) {
			return addressInStore, nil
		}
	}
	return "", nil
}

// CheckAddress answers for the address a name gives.
func (m *Manager) CheckAddress(name string) (Address, error) {
	a := Address{Slug: addressFrom(name), Domain: strings.TrimPrefix(m.hostOf(store.Instance{Slug: "x", Source: store.SourceBuilt}), "x")}
	reason, err := m.addressProblem(a.Slug)
	if err != nil {
		return Address{}, err
	}
	a.Free, a.Reason = reason == "", reason
	if a.Free {
		return a, nil
	}
	base := a.Slug
	if base == "" {
		base = "app"
	}
	for n := 2; n < 100; n++ {
		suffix := "-" + strconv.Itoa(n)
		try := strings.TrimRight(base[:min(len(base), maxAddress-len(suffix))], "-") + suffix
		reason, err := m.addressProblem(try)
		if err != nil {
			return Address{}, err
		}
		if reason == "" {
			a.Suggestion = try
			break
		}
	}
	return a, nil
}
