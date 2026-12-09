// Package luma is the only code that talks to the Luma API (docs/pcr/0003). It maps Luma's wire
// format to this service's own types, so nothing outside this package depends on Luma's JSON.
package luma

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
	"time"
)

const (
	DefaultBaseURL = "https://public-api.luma.com"

	// pageSize is what we ask for per page; Luma enforces its own maximum.
	pageSize = 100
	// maxPages bounds a listing, so a pagination bug can't loop forever against the rate limit
	// (200 requests/minute per calendar key).
	maxPages = 200
)

type Client struct {
	apiKey  string
	baseURL string
	http    *http.Client
}

// New creates a client for the calendar the API key belongs to. baseURL is DefaultBaseURL outside tests.
func New(apiKey, baseURL string) *Client {
	return &Client{
		apiKey:  apiKey,
		baseURL: baseURL,
		// Bounded: net/http's zero-value client never times out.
		http: &http.Client{Timeout: 15 * time.Second},
	}
}

// NewWithTransport is New with every request sent through rt instead of the network. Mock mode passes
// an in-process handler (internal/lumamock), so it can never reach the real Luma API.
func NewWithTransport(apiKey, baseURL string, rt http.RoundTripper) *Client {
	c := New(apiKey, baseURL)
	c.http.Transport = rt
	return c
}

// APIError is a non-2xx response from Luma.
type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("luma API: status %d: %s", e.Status, e.Body)
}

func (c *Client) GetCalendar(ctx context.Context) (Calendar, error) {
	var raw wireCalendar
	if err := c.get(ctx, "/v1/calendars/get", nil, &raw); err != nil {
		return Calendar{}, err
	}
	return raw.toCalendar(), nil
}

// ListEvents returns the calendar's events. Zero after/before means no bound.
func (c *Client) ListEvents(ctx context.Context, after, before time.Time) ([]Event, error) {
	query := url.Values{}
	if !after.IsZero() {
		query.Set("after", after.UTC().Format(time.RFC3339))
	}
	if !before.IsZero() {
		query.Set("before", before.UTC().Format(time.RFC3339))
	}
	raw, err := listAll[wireEvent](ctx, c, "/v1/calendars/events/list", query)
	if err != nil {
		return nil, err
	}
	events := make([]Event, 0, len(raw))
	for _, e := range raw {
		events = append(events, e.toEvent())
	}
	return events, nil
}

func (c *Client) ListTiers(ctx context.Context) ([]Tier, error) {
	raw, err := listAll[wireTier](ctx, c, "/v1/memberships/tiers/list", nil)
	if err != nil {
		return nil, err
	}
	tiers := make([]Tier, 0, len(raw))
	for _, t := range raw {
		tiers = append(tiers, t.toTier())
	}
	return tiers, nil
}

// ListMembers returns the approved members of a membership tier.
func (c *Client) ListMembers(ctx context.Context, tierID string) ([]Member, error) {
	query := url.Values{}
	query.Set("calendar_membership_tier_id", tierID)
	query.Set("membership_status", "approved")
	raw, err := listAll[wireContact](ctx, c, "/v1/calendars/contacts/list", query)
	if err != nil {
		return nil, err
	}
	members := make([]Member, 0, len(raw))
	for _, contact := range raw {
		members = append(members, contact.toMember())
	}
	return members, nil
}

type page[T any] struct {
	Entries    []T    `json:"entries"`
	HasMore    bool   `json:"has_more"`
	NextCursor string `json:"next_cursor"`
}

// listAll follows Luma's cursor pagination to the end.
func listAll[T any](ctx context.Context, c *Client, path string, query url.Values) ([]T, error) {
	if query == nil {
		query = url.Values{}
	}
	query.Set("pagination_limit", strconv.Itoa(pageSize))

	var all []T
	for range maxPages {
		var p page[T]
		if err := c.get(ctx, path, query, &p); err != nil {
			return nil, err
		}
		all = append(all, p.Entries...)
		if !p.HasMore || p.NextCursor == "" {
			return all, nil
		}
		query.Set("pagination_cursor", p.NextCursor)
	}
	return nil, fmt.Errorf("luma API: %s: more than %d pages", path, maxPages)
}

func (c *Client) get(ctx context.Context, path string, query url.Values, out any) error {
	return c.do(ctx, http.MethodGet, path, query, nil, out)
}

func (c *Client) post(ctx context.Context, path string, body, out any) error {
	return c.do(ctx, http.MethodPost, path, nil, body, out)
}

// Retrying 429 and 503 is safe: Luma refuses these before doing anything, and apply and unapply are
// idempotent.
var (
	maxAttempts  = 4
	retryBase    = 2 * time.Second
	maxRetryWait = 30 * time.Second
)

var ErrRateLimited = errors.New("luma API: rate limited")

func (c *Client) do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	u := c.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return err
		}
	}
	for attempt := 1; ; attempt++ {
		var reader io.Reader
		if payload != nil {
			reader = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, u, reader)
		if err != nil {
			return err
		}
		req.Header.Set("x-luma-api-key", c.apiKey)
		req.Header.Set("Accept", "application/json")
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}

		resp, err := c.http.Do(req)
		if err != nil {
			return fmt.Errorf("luma API: %s: %w", path, err)
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
			wait := retryWait(resp.Header.Get("Retry-After"), attempt)
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
			resp.Body.Close()
			if attempt >= maxAttempts {
				return fmt.Errorf("%w: %s after %d attempts", ErrRateLimited, path, attempt)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
			continue
		}
		err = decode(resp, path, out)
		resp.Body.Close()
		return err
	}
}

func decode(resp *http.Response, path string, out any) error {
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return &APIError{Status: resp.StatusCode, Body: string(body)}
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("luma API: %s: decoding response: %w", path, err)
	}
	return nil
}

func retryWait(retryAfter string, attempt int) time.Duration {
	wait := retryBase << (attempt - 1)
	if s, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && s >= 0 {
		wait = time.Duration(s) * time.Second
	}
	return min(wait, maxRetryWait)
}

func (c *Client) ListContactTags(ctx context.Context) ([]ContactTag, error) {
	raw, err := listAll[wireTag](ctx, c, "/v1/calendars/contact-tags/list", nil)
	if err != nil {
		return nil, err
	}
	tags := make([]ContactTag, 0, len(raw))
	for _, t := range raw {
		tags = append(tags, ContactTag(t))
	}
	return tags, nil
}

const MaxTagBatch = 100

// TagChange: Skipped are users who aren't calendar contacts.
type TagChange struct {
	Changed int `json:"changed"`
	Skipped int `json:"skipped"`
}

// ApplyTag addresses the tag by ID, never by name, so a renamed tag can't be matched by accident.
func (c *Client) ApplyTag(ctx context.Context, tagID string, userIDs []string) (TagChange, error) {
	var out struct {
		Applied int `json:"applied_count"`
		Skipped int `json:"skipped_count"`
	}
	err := c.post(ctx, "/v1/calendars/contact-tags/apply", tagBody{Tag: tagID, UserIDs: userIDs}, &out)
	return TagChange{Changed: out.Applied, Skipped: out.Skipped}, err
}

func (c *Client) UnapplyTag(ctx context.Context, tagID string, userIDs []string) (TagChange, error) {
	var out struct {
		Removed int `json:"removed_count"`
		Skipped int `json:"skipped_count"`
	}
	err := c.post(ctx, "/v1/calendars/contact-tags/unapply", tagBody{Tag: tagID, UserIDs: userIDs}, &out)
	return TagChange{Changed: out.Removed, Skipped: out.Skipped}, err
}

type tagBody struct {
	Tag     string   `json:"tag"`
	UserIDs []string `json:"user_ids"`
}
