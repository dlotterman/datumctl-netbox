// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

// Package netbox is a small client for the NetBox REST API.
//
// It works with untyped JSON objects so that it tolerates NetBox adding or
// reshaping fields between releases; callers pick out the fields they need.
package netbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// MinVersion is the oldest NetBox release this client supports. It needs
// object ownership (owner) and v2 API tokens, both introduced in 4.5.
var MinVersion = Version{Major: 4, Minor: 5}

// Config configures a Client.
type Config struct {
	// URL is the NetBox installation root, such as https://netbox.example.com.
	URL string
	// Token is a NetBox API token. A v2 token (nbt_<key>.<secret>) is sent as
	// a Bearer token, a legacy v1 token with the Token scheme.
	Token string
	// HTTPClient is optional; a client with a 30 second timeout is used when nil.
	HTTPClient *http.Client
	// UserAgent is sent with every request.
	UserAgent string
	// AllowHTTP permits a plain-HTTP URL. Use it only for local test instances.
	AllowHTTP bool
	// Branch, when set, is the schema ID of a NetBox Branching branch; writes
	// then land in that branch for review.
	Branch string
	// ChangelogMessage, when set, is attached to every write and shows in
	// NetBox's change log.
	ChangelogMessage string
}

// Client calls the NetBox REST API.
type Client struct {
	root    *url.URL
	auth    string
	http    *http.Client
	ua      string
	branch  string
	message string
	// sleep waits between retries; tests replace it.
	sleep func(context.Context, time.Duration) error

	mu sync.Mutex
	// down is set once a request has failed every retry because NetBox
	// couldn't serve it; later requests fail at once instead of each waiting
	// out its own timeouts, and the next run starts afresh.
	down error
}

// Retry policy for requests NetBox couldn't serve (HTTP 429, 502, 503, 504,
// or a connection error): up to maxAttempts tries, backing off from
// retryBase, and never waiting longer than maxRetryWait for one Retry-After.
const (
	maxAttempts  = 4
	retryBase    = time.Second
	maxRetryWait = time.Minute
)

// New returns a Client for cfg.
func New(cfg Config) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(cfg.URL, "/"))
	if err != nil || u.Host == "" || u.User != nil {
		return nil, fmt.Errorf("invalid NetBox URL %q", cfg.URL)
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && cfg.AllowHTTP:
	default:
		return nil, fmt.Errorf("NetBox URL %q must use https", cfg.URL)
	}
	tok := strings.TrimSpace(cfg.Token)
	if tok == "" || strings.ContainsAny(tok, " \t\r\n") {
		return nil, errors.New("missing or malformed NetBox token")
	}
	scheme := "Token "
	if strings.HasPrefix(tok, "nbt_") {
		scheme = "Bearer "
	}
	hc := &http.Client{Timeout: 30 * time.Second}
	if cfg.HTTPClient != nil {
		copied := *cfg.HTTPClient
		hc = &copied
	}
	// Never follow a redirect: it could carry the token to another host or
	// over plain HTTP, and a NetBox URL that redirects should be corrected.
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{root: u, auth: scheme + tok, http: hc, ua: cfg.UserAgent, branch: cfg.Branch,
		message: cfg.ChangelogMessage, sleep: sleepContext}, nil
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Object is a NetBox object as returned by the API.
type Object map[string]any

// ID returns the object's numeric ID, or 0 if it has none.
func (o Object) ID() int {
	if f, ok := o["id"].(float64); ok {
		return int(f)
	}
	return 0
}

// Status is the subset of /api/status/ the plugin uses.
type Status struct {
	Version Version
	// Raw is the unparsed netbox-version string.
	Raw string
}

// Status reads /api/status/.
func (c *Client) Status(ctx context.Context) (*Status, error) {
	var out struct {
		Version string `json:"netbox-version"`
	}
	if err := c.do(ctx, http.MethodGet, c.endpointURL("status", nil), nil, &out); err != nil {
		return nil, err
	}
	v, err := ParseVersion(out.Version)
	if err != nil {
		return nil, err
	}
	return &Status{Version: v, Raw: out.Version}, nil
}

// List returns every object at endpoint (such as "ipam/prefixes") matching q,
// reading it in pages until the list is complete.
//
// Pages are keyed by ID (ordering=id, id__gt=<last ID seen>) rather than by
// offset, so objects deleted while the list is read can't shift a later
// object out of view.
//
// NetBox ignores query parameters it does not recognize, so a misspelled
// filter returns every object. Callers that act on the result, especially
// deletes, must check each object themselves.
func (c *Client) List(ctx context.Context, endpoint string, q url.Values) ([]Object, error) {
	query := url.Values{}
	for k, v := range q {
		query[k] = v
	}
	query.Set("limit", strconv.Itoa(pageSize))
	query.Set("ordering", "id")
	var out []Object
	for last := 0; ; {
		query.Set("id__gt", strconv.Itoa(last))
		var page struct {
			Count   *int     `json:"count"`
			Results []Object `json:"results"`
		}
		if err := c.do(ctx, http.MethodGet, c.endpointURL(endpoint, query), nil, &page); err != nil {
			return nil, err
		}
		for _, o := range page.Results {
			if o.ID() <= last {
				return nil, fmt.Errorf("listing %s: NetBox returned id %d after %d; it must order by id and support id__gt", endpoint, o.ID(), last)
			}
			last = o.ID()
		}
		out = append(out, page.Results...)
		// NetBox caps limit at its MAX_PAGE_SIZE, so a short page doesn't
		// mean the end: count (what matches id__gt) or an empty page does.
		if len(page.Results) == 0 || (page.Count != nil && len(page.Results) >= *page.Count) {
			return out, nil
		}
	}
}

// pageSize is how many objects List asks for at a time.
const pageSize = 250

// Create creates an object at endpoint.
func (c *Client) Create(ctx context.Context, endpoint string, body map[string]any) (Object, error) {
	var out Object
	err := c.do(ctx, http.MethodPost, c.endpointURL(endpoint, nil), c.withMessage(body), &out)
	return out, err
}

// Update changes the given fields of object id at endpoint.
func (c *Client) Update(ctx context.Context, endpoint string, id int, body map[string]any) (Object, error) {
	var out Object
	err := c.do(ctx, http.MethodPatch, c.objectURL(endpoint, id), c.withMessage(body), &out)
	return out, err
}

// Delete deletes object id at endpoint.
func (c *Client) Delete(ctx context.Context, endpoint string, id int) error {
	var body map[string]any
	if c.message != "" {
		body = map[string]any{"changelog_message": c.message}
	}
	return c.do(ctx, http.MethodDelete, c.objectURL(endpoint, id), body, nil)
}

func (c *Client) withMessage(body map[string]any) map[string]any {
	if c.message == "" {
		return body
	}
	out := make(map[string]any, len(body)+1)
	for k, v := range body {
		out[k] = v
	}
	out["changelog_message"] = c.message
	return out
}

func (c *Client) endpointURL(endpoint string, q url.Values) string {
	u := *c.root
	u.Path = c.root.Path + "/api/" + strings.Trim(endpoint, "/") + "/"
	u.RawQuery = q.Encode()
	return u.String()
}

func (c *Client) objectURL(endpoint string, id int) string {
	return c.endpointURL(strings.Trim(endpoint, "/")+"/"+strconv.Itoa(id), nil)
}

// do sends a request, retrying when NetBox couldn't serve it. A create is
// retried only on 429, which NetBox's rate limiting returns before handling
// the request; a 503 can come from a proxy after NetBox has committed it.
func (c *Client) do(ctx context.Context, method, rawURL string, body any, out any) error {
	var payload []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encoding request: %w", err)
		}
		payload = b
	}
	c.mu.Lock()
	down := c.down
	c.mu.Unlock()
	if down != nil {
		return fmt.Errorf("not sent, NetBox was unavailable earlier in this run: %w", down)
	}
	for attempt := 1; ; attempt++ {
		wait, err := c.try(ctx, method, rawURL, payload, out)
		if err == nil || wait < 0 || ctx.Err() != nil {
			return err
		}
		if attempt == maxAttempts {
			c.mu.Lock()
			c.down = err
			c.mu.Unlock()
			return err
		}
		if wait == 0 {
			wait = retryBase << (attempt - 1)
		}
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// try makes one attempt. wait is how long to wait before retrying: 0 for
// the default backoff, or negative when the request must not be retried.
func (c *Client) try(ctx context.Context, method, rawURL string, payload []byte, out any) (wait time.Duration, err error) {
	var rd io.Reader
	if payload != nil {
		rd = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, rd)
	if err != nil {
		return -1, err
	}
	req.Header.Set("Authorization", c.auth)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.ua != "" {
		req.Header.Set("User-Agent", c.ua)
	}
	if c.branch != "" {
		req.Header.Set("X-NetBox-Branch", c.branch)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if method == http.MethodPost {
			return -1, err // the create may have reached NetBox
		}
		return 0, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return -1, fmt.Errorf("reading response: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		e := newAPIError(method, req.URL.Path, resp.StatusCode, data)
		if resp.StatusCode/100 == 3 {
			e.Location = resp.Header.Get("Location")
		}
		return retryAfter(method, resp), e
	}
	if out == nil || len(data) == 0 {
		return -1, nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return -1, fmt.Errorf("decoding response from %s: %w", req.URL.Path, err)
	}
	return -1, nil
}

// retryAfter decides whether a failed response is worth retrying, and when.
func retryAfter(method string, resp *http.Response) time.Duration {
	switch resp.StatusCode {
	case http.StatusTooManyRequests:
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		if method == http.MethodPost {
			return -1
		}
	default:
		return -1
	}
	return retryAfterHeader(resp.Header.Get("Retry-After"), time.Now())
}

// retryAfterHeader parses Retry-After as seconds or an HTTP date, capped at
// maxRetryWait; 0 means use the default backoff.
func retryAfterHeader(v string, now time.Time) time.Duration {
	var d time.Duration
	if s, err := strconv.Atoi(v); err == nil {
		d = time.Duration(s) * time.Second
	} else if t, err := http.ParseTime(v); err == nil {
		d = t.Sub(now)
	}
	if d <= 0 {
		return 0
	}
	return min(d, maxRetryWait)
}
