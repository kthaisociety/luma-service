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
	"strings"
)

// Membership creation for the Community subscription (docs/adr/0006). Unlike tag writes, adding a member
// isn't known to be idempotent, so AddMember never retries: a lost response could hide a created
// membership.

// ErrOutcomeUnknown means a membership request may or may not have taken effect in Luma: the connection
// failed after the request was sent, Luma answered 5xx, or a 2xx response didn't say what happened.
// Look the contact up before trying again.
var ErrOutcomeUnknown = errors.New("luma API: membership outcome unknown")

// RateLimitedError is a 429 on a membership request: Luma refused it before doing anything.
type RateLimitedError struct {
	RetryAfter string
}

func (e *RateLimitedError) Error() string { return "luma API: membership request rate limited" }

func (e *RateLimitedError) Unwrap() error { return ErrRateLimited }

// Membership statuses, as Luma names them.
const (
	StatusApproved       = "approved"
	StatusPending        = "pending"
	StatusPendingPayment = "approved-pending-payment"
	StatusDeclined       = "declined"
)

// ContactMembership is what Luma shows about one contact's membership. Found is false when the contacts
// list doesn't show the email, which doesn't prove there's no membership: the list leaves some people
// out, e.g. ones who unsubscribed or were removed.
type ContactMembership struct {
	Found  bool
	UserID string
	// TierID and Status are empty when the contact has no membership.
	TierID string
	Status string
	// Answers are the membership's registration answers as Luma holds them, flattened (docs/adr/0001).
	Answers []Answer
}

// FindContactByEmail looks a contact up by exact email, ignoring ASCII case. The search (`query`) only
// narrows the list: names and partial matches it returns are dropped.
func (c *Client) FindContactByEmail(ctx context.Context, email string) (ContactMembership, error) {
	query := url.Values{}
	query.Set("query", email)
	raw, err := listAll[wireContact](ctx, c, "/v1/calendars/contacts/list", query)
	if err != nil {
		return ContactMembership{}, scrub(err)
	}
	var found []ContactMembership
	for _, contact := range raw {
		if !sameEmail(contact.Email, email) {
			continue
		}
		m := ContactMembership{Found: true, UserID: contact.UserID}
		if contact.Membership != nil {
			m.TierID, m.Status = deref(contact.Membership.TierID), contact.Membership.Status
			for _, a := range contact.Membership.RegistrationAnswers {
				m.Answers = append(m.Answers, a.toAnswer())
			}
		}
		found = append(found, m)
	}
	switch len(found) {
	case 0:
		return ContactMembership{}, nil
	case 1:
		return found[0], nil
	default:
		return ContactMembership{}, fmt.Errorf("luma API: contacts list: %d contacts with one email", len(found))
	}
}

// MembershipAnswer is one registration answer to send, already checked against the tier's question:
// Label and Type are the question's, Multiple says whether it's a multiple-choice select.
type MembershipAnswer struct {
	QuestionID string
	Label      string
	Type       string
	Multiple   bool
	Values     []string
}

// MembershipResult is Luma's answer to Add Member to Tier.
type MembershipResult struct {
	MembershipID string
	Status       string
}

// wireAnswerWrite is Luma's write format, which differs from the read side: a single-choice select or
// text question sends a string, a multiple-choice select a list with "multiple": true.
type wireAnswerWrite struct {
	QuestionID   string `json:"question_id"`
	Label        string `json:"label"`
	QuestionType string `json:"question_type"`
	Value        any    `json:"value"`
	Multiple     *bool  `json:"multiple,omitempty"`
}

type wireAddMember struct {
	Email               string            `json:"email"`
	MembershipTierID    string            `json:"membership_tier_id"`
	RegistrationAnswers []wireAnswerWrite `json:"registration_answers"`
}

// StringAnswerTypes are the question types whose write value is one string. Others (agree-check,
// company, phone-number, terms) aren't sent: their formats aren't needed and so aren't handled.
var StringAnswerTypes = map[string]bool{
	"text": true, "url": true, "github": true, "instagram": true, "linkedin": true,
	"telegram": true, "twitter": true, "youtube": true,
}

func toWireAnswer(a MembershipAnswer) (wireAnswerWrite, error) {
	w := wireAnswerWrite{QuestionID: a.QuestionID, Label: a.Label, QuestionType: a.Type}
	switch {
	case a.Type == "select" && a.Multiple:
		multiple := true
		w.Multiple = &multiple
		w.Value = append([]string{}, a.Values...)
	case (a.Type == "select" || StringAnswerTypes[a.Type]) && len(a.Values) == 1:
		w.Value = a.Values[0]
	default:
		return wireAnswerWrite{}, fmt.Errorf("luma API: question %s: can't send a %q answer with %d values", a.QuestionID, a.Type, len(a.Values))
	}
	return w, nil
}

// AddMember is Luma's Add Member to Tier. It never sets skip_payment, so a paid tier stays paid.
//
// Errors: *RateLimitedError (429, nothing done), ErrOutcomeUnknown (maybe done), *APIError (another 4xx,
// refused), or a local error before anything was sent.
func (c *Client) AddMember(ctx context.Context, email, tierID string, answers []MembershipAnswer) (MembershipResult, error) {
	body := wireAddMember{Email: email, MembershipTierID: tierID, RegistrationAnswers: []wireAnswerWrite{}}
	for _, a := range answers {
		w, err := toWireAnswer(a)
		if err != nil {
			return MembershipResult{}, err
		}
		body.RegistrationAnswers = append(body.RegistrationAnswers, w)
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return MembershipResult{}, err
	}
	const path = "/v1/memberships/members/add"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(payload))
	if err != nil {
		return MembershipResult{}, err
	}
	req.Header.Set("x-luma-api-key", c.apiKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		// The request may have reached Luma. Not wrapped, so the error (which names the URL, never the
		// body) can't be mistaken for a refusal.
		return MembershipResult{}, fmt.Errorf("%w: %s: transport failure", ErrOutcomeUnknown, path)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
		return MembershipResult{}, &RateLimitedError{RetryAfter: resp.Header.Get("Retry-After")}
	case resp.StatusCode >= 500:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
		return MembershipResult{}, fmt.Errorf("%w: %s: status %d", ErrOutcomeUnknown, path, resp.StatusCode)
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		// Luma's message can repeat the email: only the status is kept.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
		return MembershipResult{}, &APIError{Status: resp.StatusCode, Body: "(not kept: may contain personal data)"}
	}
	var out struct {
		MembershipID string `json:"membership_id"`
		Status       string `json:"status"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out); err != nil || out.MembershipID == "" || out.Status == "" {
		return MembershipResult{}, fmt.Errorf("%w: %s: 2xx without a membership id and status", ErrOutcomeUnknown, path)
	}
	return MembershipResult{MembershipID: out.MembershipID, Status: out.Status}, nil
}

// scrub drops anything that could carry the email the lookup searched for: transport errors print the
// URL (with ?query=), and Luma's error body may echo it. Rate limits and statuses survive.
func scrub(err error) error {
	var apiErr *APIError
	switch {
	case errors.Is(err, ErrRateLimited):
		return fmt.Errorf("%w: contacts lookup", ErrRateLimited)
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("luma API: contacts lookup: %w", context.Canceled)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("luma API: contacts lookup: %w", context.DeadlineExceeded)
	case errors.As(err, &apiErr):
		return &APIError{Status: apiErr.Status, Body: "(not kept: may contain personal data)"}
	}
	return errors.New("luma API: contacts lookup failed")
}

// sameEmail compares exactly after trimming and lowercasing ASCII only. Unicode case folding would match
// lookalikes (the Kelvin sign folds to "k"), and the emails this service sends are ASCII.
func sameEmail(a, b string) bool {
	a = strings.TrimSpace(a)
	for i := 0; i < len(a); i++ {
		if a[i] >= 0x80 {
			return false
		}
	}
	return strings.ToLower(a) == strings.ToLower(b)
}
