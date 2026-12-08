// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

// Package datum reads the Datum Cloud resources that consume IP addresses.
//
// It talks to a project control plane over plain HTTPS and decodes only the
// fields this plugin uses into its own small types, so it neither imports the
// Datum service API packages nor breaks when they add fields.
package datum

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Errors returned (wrapped) by Lister implementations. Callers test them with
// errors.Is.
var (
	// ErrForbidden means the caller may not list the resource.
	ErrForbidden = errors.New("forbidden")
	// ErrNotFound means the resource type is not served, for example because
	// the service is not enabled in the project.
	ErrNotFound = errors.New("not found")
	// ErrUnauthorized means the credentials were rejected.
	ErrUnauthorized = errors.New("unauthorized")
)

// Resource identifies a listable resource type.
type Resource struct {
	Group      string
	Version    string
	Plural     string
	Namespaced bool
}

// String returns the resource as plural.group, for messages.
func (r Resource) String() string { return r.Plural + "." + r.Group }

// A Lister lists every object of a resource type. A namespaced resource is
// listed across all namespaces the caller can read.
type Lister interface {
	List(ctx context.Context, r Resource) ([]json.RawMessage, error)
}

// TokenFunc returns a bearer token. It is called before every request because
// Datum tokens are short-lived.
type TokenFunc func(ctx context.Context) (string, error)

// Client is a Lister backed by a Datum project control plane.
type Client struct {
	baseURL   string
	token     TokenFunc
	http      *http.Client
	userAgent string
	pageSize  int
}

// ClientConfig configures a Client.
type ClientConfig struct {
	// BaseURL is the project control-plane URL, as returned by
	// plugin.PluginContext.ControlPlaneURL.
	BaseURL string
	// Token supplies a bearer token for each request.
	Token TokenFunc
	// HTTPClient is optional; a client with a 30 second timeout is used when nil.
	HTTPClient *http.Client
	// UserAgent is sent with every request.
	UserAgent string
}

// NewClient returns a Client for cfg.
func NewClient(cfg ClientConfig) (*Client, error) {
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("invalid control-plane URL %q", cfg.BaseURL)
	}
	if cfg.Token == nil {
		return nil, errors.New("no token source")
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{
		baseURL:   strings.TrimRight(cfg.BaseURL, "/"),
		token:     cfg.Token,
		http:      hc,
		userAgent: cfg.UserAgent,
		pageSize:  500,
	}, nil
}

// List implements Lister. It follows continue tokens until the list is
// complete, and returns either every object or an error.
func (c *Client) List(ctx context.Context, r Resource) ([]json.RawMessage, error) {
	path := c.baseURL + "/apis/" + r.Group + "/" + r.Version + "/" + r.Plural
	var items []json.RawMessage
	cont := ""
	for {
		q := url.Values{"limit": {fmt.Sprint(c.pageSize)}}
		if cont != "" {
			q.Set("continue", cont)
		}
		var page struct {
			Items    []json.RawMessage `json:"items"`
			Metadata struct {
				Continue string `json:"continue"`
			} `json:"metadata"`
		}
		if err := c.get(ctx, path+"?"+q.Encode(), &page); err != nil {
			return nil, fmt.Errorf("listing %s: %w", r, err)
		}
		items = append(items, page.Items...)
		if page.Metadata.Continue == "" {
			return items, nil
		}
		cont = page.Metadata.Continue
	}
}

// Get decodes the object at path, relative to the base URL, into out.
func (c *Client) Get(ctx context.Context, path string, out any) error {
	return c.get(ctx, c.baseURL+path, out)
}

func (c *Client) get(ctx context.Context, rawURL string, out any) error {
	tok, err := c.token(ctx)
	if err != nil {
		return fmt.Errorf("getting credentials: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")
	if c.userAgent != "" {
		req.Header.Set("User-Agent", c.userAgent)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return fmt.Errorf("reading response: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		return newAPIError(resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decoding response: %w", err)
	}
	return nil
}

// APIError is a non-2xx response from the control plane.
type APIError struct {
	StatusCode int
	Message    string
}

func newAPIError(code int, body []byte) *APIError {
	var status struct {
		Message string `json:"message"`
	}
	msg := http.StatusText(code)
	if json.Unmarshal(body, &status) == nil && status.Message != "" {
		msg = status.Message
	}
	return &APIError{StatusCode: code, Message: msg}
}

func (e *APIError) Error() string {
	return fmt.Sprintf("HTTP %d: %s", e.StatusCode, e.Message)
}

// Unwrap maps the status code to one of the package's sentinel errors.
func (e *APIError) Unwrap() error {
	switch e.StatusCode {
	case http.StatusUnauthorized:
		return ErrUnauthorized
	case http.StatusForbidden:
		return ErrForbidden
	case http.StatusNotFound:
		return ErrNotFound
	}
	return nil
}
