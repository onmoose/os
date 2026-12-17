package inference

import (
	"net/http"
	"testing"
	"time"
)

func TestParseRefusal(t *testing.T) {
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	hdr := func(retry string) http.Header {
		h := http.Header{}
		if retry != "" {
			h.Set("Retry-After", retry)
		}
		return h
	}
	cases := []struct {
		name   string
		header http.Header
		body   string
		ok     bool
		want   Refusal
	}{
		{"openai window", hdr("3600"),
			`{"error":{"message":"m","type":"rate_limit_error","code":"usage_window_reached","window":"5h","opens_at":"2026-12-17T11:30:00Z"}}`,
			true, Refusal{Code: CodeUsageWindowReached, Window: Window5h, OpensAt: time.Date(2026, 12, 17, 11, 30, 0, 0, time.UTC)}},
		{"anthropic week", hdr("86400"),
			`{"type":"error","error":{"type":"rate_limit_error","message":"m","code":"usage_window_reached","window":"week","opens_at":"2026-12-21T00:00:00Z"}}`,
			true, Refusal{Code: CodeUsageWindowReached, Window: WindowWeek, OpensAt: time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)}},
		{"a zone is read and kept in UTC", hdr(""),
			`{"error":{"code":"usage_window_reached","window":"week","opens_at":"2026-12-21T02:00:00+02:00"}}`,
			true, Refusal{Code: CodeUsageWindowReached, Window: WindowWeek, OpensAt: time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)}},
		{"no opens_at falls back to Retry-After", hdr("120"),
			`{"error":{"code":"usage_window_reached","window":"5h"}}`,
			true, Refusal{Code: CodeUsageWindowReached, Window: Window5h, OpensAt: now.Add(2 * time.Minute)}},
		{"a bad opens_at falls back to Retry-After", hdr("7"),
			`{"error":{"code":"usage_window_reached","opens_at":"soon"}}`,
			true, Refusal{Code: CodeUsageWindowReached, OpensAt: now.Add(7 * time.Second)}},
		{"no time at all", hdr("0"),
			`{"error":{"code":"usage_window_reached","window":"later"}}`,
			true, Refusal{Code: CodeUsageWindowReached}},
		{"no plan", hdr(""),
			`{"error":{"message":"m","type":"billing_error","code":"antler_required"}}`,
			true, Refusal{Code: CodeAntlerRequired}},
		{"another code ignores the window fields", hdr("30"),
			`{"error":{"code":"rate_limit_exceeded","window":"5h","opens_at":"2026-12-17T11:30:00Z"}}`,
			true, Refusal{Code: CodeRateLimitExceeded}},
		{"no code", hdr(""), `{"error":{"message":"m"}}`, false, Refusal{}},
		{"not json", hdr(""), `<html>`, false, Refusal{}},
	}
	for _, c := range cases {
		got, ok := ParseRefusal(c.header, []byte(c.body), now)
		if ok != c.ok || got.Code != c.want.Code || got.Window != c.want.Window || !got.OpensAt.Equal(c.want.OpensAt) {
			t.Errorf("%s: got %+v ok=%v, want %+v ok=%v", c.name, got, ok, c.want, c.ok)
		}
	}
}
