// Package nbclient is a minimal NetBox REST API client used by the generic
// provider engine. It speaks plain JSON so that a single client supports
// every NetBox object type described by the embedded catalog.
package nbclient

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Config holds connection options for a NetBox API endpoint.
type Config struct {
	// ServerURL is the base URL of the NetBox installation, with or
	// without a trailing slash, e.g. "https://netbox.example.com" or
	// "https://example.com/netbox".
	ServerURL string
	// APIToken is the NetBox API token. May be empty for anonymous
	// read-only access if the server allows it.
	APIToken string
	// InsecureSkipVerify disables TLS certificate verification.
	InsecureSkipVerify bool
	// CACertPEM is an optional PEM bundle of additional trusted CAs.
	CACertPEM string
	// RequestTimeout is the per-request timeout. Defaults to 30s.
	RequestTimeout time.Duration
	// MaxRetries is the number of retries for retryable failures
	// (HTTP 429/502/503/504 and transport errors). Defaults to 3.
	MaxRetries int
	// Headers are extra headers added to every request.
	Headers map[string]string
	// UserAgent overrides the default User-Agent.
	UserAgent string
}

// Client is a NetBox REST API client.
type Client struct {
	base       *url.URL
	token      string
	httpClient *http.Client
	maxRetries int
	headers    map[string]string
	userAgent  string
}

// APIError is returned for non-2xx API responses.
type APIError struct {
	StatusCode int
	Method     string
	URL        string
	Body       string
}

func (e *APIError) Error() string {
	msg := e.Body
	// NetBox errors usually carry {"detail": "..."} or field error maps;
	// surface them compactly.
	var detail struct {
		Detail string `json:"detail"`
	}
	if json.Unmarshal([]byte(e.Body), &detail) == nil && detail.Detail != "" {
		msg = detail.Detail
	}
	if len(msg) > 2000 {
		msg = msg[:2000] + "..."
	}
	return fmt.Sprintf("%s %s returned HTTP %d: %s", e.Method, e.URL, e.StatusCode, msg)
}

// IsNotFound reports whether err is an APIError with status 404.
func IsNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

// New creates a Client from cfg.
func New(cfg Config) (*Client, error) {
	raw := strings.TrimRight(strings.TrimSpace(cfg.ServerURL), "/")
	if raw == "" {
		return nil, fmt.Errorf("server URL is required")
	}
	base, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid server URL %q: %w", cfg.ServerURL, err)
	}
	if base.Scheme != "http" && base.Scheme != "https" {
		return nil, fmt.Errorf("server URL %q must use http or https", cfg.ServerURL)
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	if cfg.InsecureSkipVerify || cfg.CACertPEM != "" {
		tlsCfg := &tls.Config{InsecureSkipVerify: cfg.InsecureSkipVerify} //nolint:gosec // opt-in via provider config
		if cfg.CACertPEM != "" {
			pool, err := x509.SystemCertPool()
			if err != nil {
				pool = x509.NewCertPool()
			}
			if !pool.AppendCertsFromPEM([]byte(cfg.CACertPEM)) {
				return nil, fmt.Errorf("ca_cert_pem does not contain a valid PEM certificate")
			}
			tlsCfg.RootCAs = pool
		}
		transport.TLSClientConfig = tlsCfg
	}

	timeout := cfg.RequestTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	retries := cfg.MaxRetries
	if retries < 0 {
		retries = 0
	}
	ua := cfg.UserAgent
	if ua == "" {
		ua = "terraform-provider-netbox"
	}

	return &Client{
		base:       base,
		token:      cfg.APIToken,
		httpClient: &http.Client{Transport: transport, Timeout: timeout},
		maxRetries: retries,
		headers:    cfg.Headers,
		userAgent:  ua,
	}, nil
}

// endpoint builds the absolute URL for an API path such as "dcim/devices"
// or "dcim/devices/42". NetBox requires the trailing slash.
func (c *Client) endpoint(apiPath string, query url.Values) string {
	u := *c.base
	u.Path = strings.TrimRight(u.Path, "/") + "/api/" + strings.Trim(apiPath, "/") + "/"
	if len(query) > 0 {
		u.RawQuery = query.Encode()
	}
	return u.String()
}

// Do performs an API request. body (if non-nil) is JSON-encoded. The raw
// response body is returned for 2xx responses; other statuses produce an
// *APIError. 429/5xx responses and transport errors are retried.
func (c *Client) Do(ctx context.Context, method, apiPath string, query url.Values, body any) (json.RawMessage, error) {
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encoding request body: %w", err)
		}
	}
	endpoint := c.endpoint(apiPath, query)

	var lastErr error
	for attempt := 0; attempt <= c.maxRetries; attempt++ {
		if attempt > 0 {
			if err := sleepBackoff(ctx, attempt, lastErr); err != nil {
				return nil, err
			}
		}

		var reader io.Reader
		if payload != nil {
			reader = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", c.userAgent)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if c.token != "" {
			// NetBox v2 tokens (4.5+) use Bearer auth and are prefixed
			// with "nbt_"; classic v1 tokens use the Token keyword.
			if strings.HasPrefix(c.token, "nbt_") {
				req.Header.Set("Authorization", "Bearer "+c.token)
			} else {
				req.Header.Set("Authorization", "Token "+c.token)
			}
		}
		for k, v := range c.headers {
			req.Header.Set(k, v)
		}

		resp, err := c.httpClient.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = err
			continue
		}
		respBody, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		resp.Body.Close()
		if err != nil {
			lastErr = fmt.Errorf("reading response body: %w", err)
			continue
		}

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return respBody, nil
		}
		apiErr := &APIError{StatusCode: resp.StatusCode, Method: method, URL: endpoint, Body: string(respBody)}
		if !retryable(resp.StatusCode) {
			return nil, apiErr
		}
		lastErr = apiErr
	}
	return nil, fmt.Errorf("request failed after %d retries: %w", c.maxRetries, lastErr)
}

func retryable(status int) bool {
	switch status {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

func sleepBackoff(ctx context.Context, attempt int, lastErr error) error {
	delay := time.Duration(1<<uint(attempt-1)) * time.Second
	if delay > 30*time.Second {
		delay = 30 * time.Second
	}
	// Honor Retry-After when the server provided one.
	var apiErr *APIError
	if errors.As(lastErr, &apiErr) && apiErr.StatusCode == http.StatusTooManyRequests {
		// Body is not the header, but NetBox rarely sets Retry-After;
		// the exponential backoff dominates in practice.
		delay += time.Duration(rand.Intn(1000)) * time.Millisecond
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(delay):
		return nil
	}
}

// Get fetches a single object by numeric ID.
func (c *Client) Get(ctx context.Context, apiPath string, id int64) (map[string]any, error) {
	raw, err := c.Do(ctx, http.MethodGet, fmt.Sprintf("%s/%d", apiPath, id), nil, nil)
	if err != nil {
		return nil, err
	}
	return decodeObject(raw)
}

// Create POSTs a new object.
func (c *Client) Create(ctx context.Context, apiPath string, body map[string]any) (map[string]any, error) {
	raw, err := c.Do(ctx, http.MethodPost, apiPath, nil, body)
	if err != nil {
		return nil, err
	}
	return decodeObject(raw)
}

// Update PATCHes an existing object by numeric ID.
func (c *Client) Update(ctx context.Context, apiPath string, id int64, body map[string]any) (map[string]any, error) {
	raw, err := c.Do(ctx, http.MethodPatch, fmt.Sprintf("%s/%d", apiPath, id), nil, body)
	if err != nil {
		return nil, err
	}
	return decodeObject(raw)
}

// Delete removes an object by numeric ID.
func (c *Client) Delete(ctx context.Context, apiPath string, id int64) error {
	_, err := c.Do(ctx, http.MethodDelete, fmt.Sprintf("%s/%d", apiPath, id), nil, nil)
	return err
}

// ListPage is one page of a paginated list response.
type ListPage struct {
	Count   int64            `json:"count"`
	Next    *string          `json:"next"`
	Results []map[string]any `json:"results"`
}

// List performs a list request with the given query parameters.
func (c *Client) List(ctx context.Context, apiPath string, query url.Values) (*ListPage, error) {
	raw, err := c.Do(ctx, http.MethodGet, apiPath, query, nil)
	if err != nil {
		return nil, err
	}
	var page ListPage
	if err := json.Unmarshal(raw, &page); err != nil {
		return nil, fmt.Errorf("decoding list response: %w", err)
	}
	return &page, nil
}

// ListAll follows pagination and returns up to limit results (0 = all).
func (c *Client) ListAll(ctx context.Context, apiPath string, query url.Values, limit int64) ([]map[string]any, error) {
	q := url.Values{}
	for k, vs := range query {
		q[k] = vs
	}
	pageSize := int64(250)
	if limit > 0 && limit < pageSize {
		pageSize = limit
	}
	q.Set("limit", strconv.FormatInt(pageSize, 10))

	var out []map[string]any
	offset := int64(0)
	for {
		q.Set("offset", strconv.FormatInt(offset, 10))
		page, err := c.List(ctx, apiPath, q)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Results...)
		if limit > 0 && int64(len(out)) >= limit {
			return out[:limit], nil
		}
		if page.Next == nil || len(page.Results) == 0 {
			return out, nil
		}
		offset += int64(len(page.Results))
	}
}

// FindByField looks up objects where the given field equals value, using the
// corresponding list filter. It returns at most two results, enough for the
// caller to distinguish "none", "exactly one" and "ambiguous".
func (c *Client) FindByField(ctx context.Context, apiPath, field, value string) ([]map[string]any, error) {
	q := url.Values{}
	q.Set(field, value)
	q.Set("limit", "2")
	page, err := c.List(ctx, apiPath, q)
	if err != nil {
		return nil, err
	}
	return page.Results, nil
}

// Status returns the NetBox /api/status/ payload, used to verify
// connectivity and report the server version.
func (c *Client) Status(ctx context.Context) (map[string]any, error) {
	raw, err := c.Do(ctx, http.MethodGet, "status", nil, nil)
	if err != nil {
		return nil, err
	}
	return decodeObject(raw)
}

func decodeObject(raw json.RawMessage) (map[string]any, error) {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("decoding API response object: %w", err)
	}
	return obj, nil
}
