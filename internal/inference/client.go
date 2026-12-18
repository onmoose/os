package inference

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// maxAnswer bounds what is read from an answer. Every answer is a few hundred
// bytes.
const maxAnswer = 64 << 10

// Doer is the HTTP surface the client needs, consumer-side so a test drives it
// with httptest.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// NewHTTPClient is the client the brain uses: a time limit, and no redirects,
// because a redirected request would carry the box's signature to another host.
func NewHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// Client makes the box's calls to the inference service at Origin.
type Client struct {
	// Origin is scheme://host of the box's cloud origin, without a path.
	Origin string
	BoxID  string
	// Key signs every request after registration. Registration needs only its
	// public half.
	Key  ed25519.PrivateKey
	HTTP Doer
	// Now and Rand are the clock and the nonce source. Nil means time.Now and
	// crypto/rand.
	Now  func() time.Time
	Rand io.Reader
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) rand() io.Reader {
	if c.Rand != nil {
		return c.Rand
	}
	return rand.Reader
}

// Register records the box's public key, once. The acme-dns username and
// password are the proof; they are sent and never logged. A 409 is an *Error with
// CodeAlreadyRegistered.
func (c *Client) Register(ctx context.Context, username, password string) error {
	pub, ok := c.Key.Public().(ed25519.PublicKey)
	if !ok {
		return fmt.Errorf("register: no signing key")
	}
	body, err := json.Marshal(registerRequest{
		BoxID:     c.BoxID,
		PublicKey: base64.StdEncoding.EncodeToString(pub),
		AcmeDNS:   credentials{Username: username, Password: password},
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Origin+RegisterPath, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	_, err = c.do(req, http.StatusCreated)
	return err
}

// Issued is the answer to a key request.
type Issued struct {
	KeyID string
	// Key is the key itself, in this answer only.
	Key string
	// BaseURL is where an app calls the gateway with the key.
	BaseURL string
	// Models maps a job ("chat") to the model name the app asks for.
	Models map[string]string
}

// MintKey asks for a key for one app instance. Asking again for an instance that
// has a key makes a new one and the service revokes the old.
func (c *Client) MintKey(ctx context.Context, instanceID string) (Issued, error) {
	body, err := json.Marshal(mintRequest{InstanceID: instanceID})
	if err != nil {
		return Issued{}, err
	}
	raw, err := c.signed(ctx, http.MethodPost, KeysPath, body, http.StatusCreated)
	if err != nil {
		return Issued{}, err
	}
	var r mintResponse
	if err := json.Unmarshal(raw, &r); err != nil {
		return Issued{}, fmt.Errorf("the inference service's key answer is not JSON: %w", err)
	}
	if r.KeyID == "" || r.Key == "" || r.BaseURL == "" || r.Models["chat"] == "" {
		return Issued{}, fmt.Errorf("the inference service's key answer is missing a field")
	}
	return Issued{KeyID: r.KeyID, Key: r.Key, BaseURL: r.BaseURL, Models: r.Models}, nil
}

// RevokeKey revokes one key. Revoking twice is fine. A key the service does not
// know is an *Error with CodeKeyNotFound.
func (c *Client) RevokeKey(ctx context.Context, keyID string) error {
	_, err := c.signed(ctx, http.MethodDelete, KeysPath+"/"+url.PathEscape(keyID), nil, http.StatusNoContent)
	return err
}

// RevokeAll revokes every key of the box: the cancel of moose's access.
func (c *Client) RevokeAll(ctx context.Context) error {
	_, err := c.signed(ctx, http.MethodDelete, KeysPath, nil, http.StatusNoContent)
	return err
}

// Subscription reads what the box is paying for: its size, its extras and its
// Antler plan with the usage of it, and the links to change them. The answer is
// signed like every request after registration.
func (c *Client) Subscription(ctx context.Context) (Subscription, error) {
	raw, err := c.signed(ctx, http.MethodGet, SubscriptionPath, nil, http.StatusOK)
	if err != nil {
		return Subscription{}, err
	}
	sub, err := ParseSubscription(raw)
	if err != nil {
		return Subscription{}, fmt.Errorf("the control plane's subscription answer is not readable: %w", err)
	}
	return sub, nil
}

// signed makes a request carrying the box's signature headers.
func (c *Client) signed(ctx context.Context, method, path string, body []byte, want int) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.Origin+path, bodyReader(body))
	if err != nil {
		return nil, err
	}
	nonceRaw := make([]byte, 16)
	if _, err := io.ReadFull(c.rand(), nonceRaw); err != nil {
		return nil, fmt.Errorf("make a nonce: %w", err)
	}
	nonce := base64.RawURLEncoding.EncodeToString(nonceRaw)
	ts := strconv.FormatInt(c.now().Unix(), 10)
	sig := ed25519.Sign(c.Key, SignedString(method, req.URL.RequestURI(), body, ts, nonce, c.BoxID))
	req.Header.Set(HeaderBox, c.BoxID)
	req.Header.Set(HeaderTimestamp, ts)
	req.Header.Set(HeaderNonce, nonce)
	req.Header.Set(HeaderSignature, base64.StdEncoding.EncodeToString(sig))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.do(req, want)
}

func bodyReader(b []byte) io.Reader {
	if b == nil {
		return nil
	}
	return bytes.NewReader(b)
}

// do sends the request and returns the body of an answer with the wanted
// status. Any other answer is an *Error, read from the service's error body.
func (c *Client) do(req *http.Request, want int) ([]byte, error) {
	h := c.HTTP
	if h == nil {
		h = NewHTTPClient()
	}
	resp, err := h.Do(req)
	if err != nil {
		// The *url.Error carries the request URL; the cause alone is kept.
		var ue *url.Error
		if errors.As(err, &ue) && ue.Err != nil {
			err = ue.Err
		}
		return nil, &Error{Cause: err}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		return nil, &Error{Status: resp.StatusCode, Cause: err}
	}
	if resp.StatusCode == want {
		return raw, nil
	}
	var eb errorBody
	_ = json.Unmarshal(raw, &eb)
	return nil, &Error{Status: resp.StatusCode, Code: strings.TrimSpace(eb.Code)}
}
