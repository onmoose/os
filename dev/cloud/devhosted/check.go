package main

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/onmoose/os/internal/inference"
	"github.com/onmoose/os/internal/profile"
)

type checkOptions struct {
	DB    string
	Seed  string
	Brain string
	Wait  time.Duration
	Out   io.Writer
	// HTTP is for tests; nil means the brain's own client.
	HTTP inference.Doer
}

// readMeta reads box_meta without taking part in the brain's writes: the
// database is opened read-only, because the brain is running.
func readMeta(path string) (func(string) (string, bool), func(), error) {
	db, err := sql.Open("sqlite", "file:"+strings.NewReplacer("?", "%3f", "#", "%23").Replace(path)+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, nil, err
	}
	get := func(key string) (string, bool) {
		var v string
		if db.QueryRow(`SELECT value FROM box_meta WHERE key=?`, key).Scan(&v) != nil {
			return "", false
		}
		return v, true
	}
	return get, func() { db.Close() }, nil
}

// check prints what a developer wants to know once the brain is up: whether the
// box registered with the control plane (and if not, why), and whether moose's
// AI answers. The AI check asks for a key the way the brain does, lists the
// gateway's models with it (which calls no model and costs nothing) and
// revokes the key again. It writes one line per fact.
func check(ctx context.Context, o checkOptions) error {
	seed, err := profile.ReadSeed(o.Seed)
	if err != nil {
		return err
	}
	origin, err := inference.ResolveOrigin(seed.UpdateTargetURL, "")
	if err != nil {
		return err
	}
	doer := o.HTTP
	if doer == nil {
		doer = inference.NewHTTPClient()
	}
	fmt.Fprintf(o.Out, "control plane: %s\n", origin)

	if !waitBrain(ctx, o.Brain, o.Wait) {
		fmt.Fprintf(o.Out, "registration: not checked, the brain did not answer at %s within %s\n", o.Brain, o.Wait)
		return nil
	}
	var get func(string) (string, bool)
	deadline := time.Now().Add(o.Wait)
	registered := false
	for {
		g, closeDB, err := readMeta(o.DB)
		if err == nil {
			get = g
			registered = metaIs(get, inference.MetaRegistered)
			if !registered && time.Now().Before(deadline) {
				closeDB()
				if sleepCtx(ctx, 2*time.Second) != nil {
					return ctx.Err()
				}
				continue
			}
			defer closeDB()
		}
		break
	}
	if get == nil {
		fmt.Fprintf(o.Out, "registration: not checked, the brain's state at %s cannot be read\n", o.DB)
		return nil
	}
	keyB64, ok := get(inference.MetaSigningKey)
	raw, derr := base64.StdEncoding.DecodeString(keyB64)
	if !ok || derr != nil || len(raw) != ed25519.SeedSize {
		fmt.Fprintln(o.Out, "registration: no, the brain has not made its signing key (it makes one when it starts as a hosted box with enrollment credentials)")
		return nil
	}
	client := &inference.Client{Origin: origin, BoxID: seed.BoxID, Key: ed25519.NewKeyFromSeed(raw), HTTP: doer}

	if !registered {
		fmt.Fprintf(o.Out, "registration: no, %s\n", whyNotRegistered(ctx, client, origin))
		fmt.Fprintln(o.Out, "AI: not checked, the box is not registered")
		return nil
	}
	fmt.Fprintln(o.Out, "registration: yes")
	if metaIs(get, inference.MetaCancelled) {
		fmt.Fprintln(o.Out, "AI: off, moose's access is cancelled in Settings")
		return nil
	}
	fmt.Fprintln(o.Out, aiCheck(ctx, client, doer))
	return nil
}

func metaIs(get func(string) (string, bool), key string) bool {
	v, ok := get(key)
	return ok && v == "true"
}

// whyNotRegistered probes the control plane with one signed request that makes
// nothing (a revoke of a key that does not exist), and says in plain words what
// the answer means. It cannot see why the brain's own try failed: the brain's
// log lines say that.
func whyNotRegistered(ctx context.Context, c *inference.Client, origin string) string {
	err := c.RevokeKey(ctx, "ik_dev_probe")
	var e *inference.Error
	switch {
	case err == nil || inference.CodeOf(err) == inference.CodeKeyNotFound || inference.CodeOf(err) == inference.CodeInferenceOff:
		return "the control plane knows this box, and the brain has not recorded it yet. Look at the [brain] lines, or wait a minute"
	case errors.As(err, &e) && e.Status == 0:
		return fmt.Sprintf("the control plane at %s does not answer (%v). Start it, then restart make dev", origin, e.Cause)
	case inference.CodeOf(err) == inference.CodeBadSignature:
		return "the control plane holds another key for this box (the dev state was wiped, or the box was registered from elsewhere). Reset the box's registration on the control plane, then restart make dev"
	case inference.CodeOf(err) == inference.CodeNotRegistered:
		return "the control plane has no key for this box, and the brain's registration has not gone through. See the [brain] inference lines: the usual cause is credentials the control plane does not accept, so check the connection file"
	default:
		return fmt.Sprintf("the control plane answered the probe with an error: %v", err)
	}
}

// aiCheck asks for a key, lists the gateway's models with it and revokes it. It
// returns the one line to print.
func aiCheck(ctx context.Context, c *inference.Client, doer inference.Doer) string {
	// A fixed instance id, so a check that was cut short is replaced by the next
	// one and never piles up keys.
	k, err := c.MintKey(ctx, "dev-startup-check")
	if err != nil {
		return "AI: failed at the key request: " + explain(err)
	}
	line := listModels(ctx, doer, k)
	if err := c.RevokeKey(ctx, k.KeyID); err != nil && inference.CodeOf(err) != inference.CodeKeyNotFound {
		line += " (the check key could not be revoked: " + explain(err) + ")"
	}
	return line
}

func listModels(ctx context.Context, doer inference.Doer, k inference.Issued) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(k.BaseURL, "/")+"/models", nil)
	if err != nil {
		return "AI: failed at the model list: " + err.Error()
	}
	req.Header.Set("Authorization", "Bearer "+k.Key)
	resp, err := doer.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) && ue.Err != nil {
			err = ue.Err
		}
		return "AI: failed at the model list, the gateway at " + k.BaseURL + " does not answer: " + err.Error()
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusOK {
		var list struct {
			Data *[]struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		// A 200 counts only when it is a model list: an HTML page or any other body
		// from something that is not the gateway is a failure, not "works".
		if err := json.Unmarshal(body, &list); err != nil || list.Data == nil {
			return "AI: failed at the model list, the answer from " + k.BaseURL + " is not a model list"
		}
		ids := make([]string, 0, len(*list.Data))
		for _, m := range *list.Data {
			ids = append(ids, m.ID)
		}
		if len(ids) == 0 {
			return "AI: works (the gateway answered the model list)"
		}
		return fmt.Sprintf("AI: works (%d models: %s)", len(ids), strings.Join(ids, ", "))
	}
	if ref, ok := inference.ParseRefusal(resp.Header, body, time.Now()); ok {
		s := "AI: failed at the model list, the gateway answered " + ref.Code
		if ref.Window != "" {
			s += " (" + ref.Window + " window"
			if !ref.OpensAt.IsZero() {
				s += ", opens " + ref.OpensAt.Format(time.RFC3339)
			}
			s += ")"
		}
		return s
	}
	return fmt.Sprintf("AI: failed at the model list, the gateway answered %d", resp.StatusCode)
}

// explain says a failed call in a few words.
func explain(err error) string {
	var e *inference.Error
	if !errors.As(err, &e) {
		return err.Error()
	}
	switch {
	case e.Status == 0:
		return fmt.Sprintf("the control plane does not answer (%v)", e.Cause)
	case e.Code == inference.CodeAntlerRequired:
		return "this box has no moose AI plan (antler_required)"
	case e.Code == inference.CodeNotRegistered:
		return "the control plane has no key for this box (not_registered). Restart make dev so the box registers again"
	case e.Code == inference.CodeBadSignature:
		return "the control plane holds another key for this box (bad_signature). Reset the registration there, then restart make dev"
	}
	return e.Error()
}

// waitBrain waits until something answers HTTP at addr.
func waitBrain(ctx context.Context, addr string, d time.Duration) bool {
	deadline := time.Now().Add(d)
	c := &http.Client{Timeout: 3 * time.Second}
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, addr+"/", nil)
		if err == nil {
			if resp, err := c.Do(req); err == nil {
				resp.Body.Close()
				return true
			}
		}
		if time.Now().After(deadline) || sleepCtx(ctx, time.Second) != nil {
			return false
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
