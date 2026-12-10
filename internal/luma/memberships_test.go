package luma

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var testAnswers = []MembershipAnswer{
	{QuestionID: "q1", Label: "Gender", Type: "select", Values: []string{"Female"}},
	{QuestionID: "q2", Label: "Areas of interest", Type: "select", Multiple: true, Values: []string{"Machine Learning", "Robotics"}},
	{QuestionID: "q3", Label: "Anything else?", Type: "text", Values: []string{"Hello"}},
}

func TestAddMemberSendsLumasWriteFormat(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/v1/memberships/members/add", r.URL.Path)
		assert.Equal(t, "test-key", r.Header.Get("x-luma-api-key"))
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		require.NoError(t, json.NewDecoder(r.Body).Decode(&got))
		_, _ = w.Write([]byte(`{"membership_id":"mem-1","status":"approved"}`))
	}))
	defer srv.Close()

	res, err := New("test-key", srv.URL).AddMember(context.Background(), "jane@example.com", "tier-community", testAnswers)

	require.NoError(t, err)
	assert.Equal(t, MembershipResult{MembershipID: "mem-1", Status: "approved"}, res)
	want := `{"email":"jane@example.com","membership_tier_id":"tier-community","registration_answers":[
		{"question_id":"q1","label":"Gender","question_type":"select","value":"Female"},
		{"question_id":"q2","label":"Areas of interest","question_type":"select","value":["Machine Learning","Robotics"],"multiple":true},
		{"question_id":"q3","label":"Anything else?","question_type":"text","value":"Hello"}]}`
	b, _ := json.Marshal(got)
	assert.JSONEq(t, want, string(b), "no names, no skip_payment, single choice as a string, multiple as a list")
}

// counting answers with the status after counting calls, so a test can show AddMember never retries.
func counting(status int, body string, headers map[string]string) (*httptest.Server, *atomic.Int32) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	return srv, &calls
}

func TestAddMemberNeverRetries(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		check  func(t *testing.T, err error)
	}{
		{"429 is a refusal with Retry-After", http.StatusTooManyRequests, `{}`, func(t *testing.T, err error) {
			var rl *RateLimitedError
			require.ErrorAs(t, err, &rl)
			assert.Equal(t, "42", rl.RetryAfter)
			assert.ErrorIs(t, err, ErrRateLimited)
			assert.NotErrorIs(t, err, ErrOutcomeUnknown)
		}},
		{"500 may have worked", http.StatusInternalServerError, `{}`, func(t *testing.T, err error) { assert.ErrorIs(t, err, ErrOutcomeUnknown) }},
		{"503 may have worked", http.StatusServiceUnavailable, `{}`, func(t *testing.T, err error) { assert.ErrorIs(t, err, ErrOutcomeUnknown) }},
		{"2xx without the outcome", http.StatusOK, `{"ok":true}`, func(t *testing.T, err error) { assert.ErrorIs(t, err, ErrOutcomeUnknown) }},
		{"2xx that isn't JSON", http.StatusOK, `<html>`, func(t *testing.T, err error) { assert.ErrorIs(t, err, ErrOutcomeUnknown) }},
		{"400 is a refusal, body not kept", http.StatusBadRequest, `{"message":"jane@example.com is invalid"}`, func(t *testing.T, err error) {
			var apiErr *APIError
			require.ErrorAs(t, err, &apiErr)
			assert.Equal(t, http.StatusBadRequest, apiErr.Status)
			assert.NotContains(t, err.Error(), "jane@example.com")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, calls := counting(tc.status, tc.body, map[string]string{"Retry-After": "42"})
			defer srv.Close()

			_, err := New("k", srv.URL).AddMember(context.Background(), "jane@example.com", "t", testAnswers)

			tc.check(t, err)
			assert.EqualValues(t, 1, calls.Load(), "exactly one attempt")
		})
	}
}

func TestAddMemberTransportFailureAndTimeoutAreUnknown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, _ := w.(http.Hijacker)
		conn, _, _ := hj.Hijack()
		_ = conn.Close() // the request arrived; the response never does
	}))
	defer srv.Close()
	_, err := New("k", srv.URL).AddMember(context.Background(), "jane@example.com", "t", testAnswers)
	assert.ErrorIs(t, err, ErrOutcomeUnknown)
	assert.NotContains(t, err.Error(), "jane@example.com")

	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
	}))
	defer slow.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err = New("k", slow.URL).AddMember(ctx, "jane@example.com", "t", testAnswers)
	assert.ErrorIs(t, err, ErrOutcomeUnknown)
}

func TestAddMemberRefusesAnswersItCantSerialize(t *testing.T) {
	srv, calls := counting(http.StatusOK, `{}`, nil)
	defer srv.Close()
	for _, a := range []MembershipAnswer{
		{QuestionID: "q", Type: "agree-check", Values: []string{"true"}},
		{QuestionID: "q", Type: "select", Values: []string{"a", "b"}},
		{QuestionID: "q", Type: "text", Values: nil},
	} {
		_, err := New("k", srv.URL).AddMember(context.Background(), "jane@example.com", "t", []MembershipAnswer{a})
		assert.Error(t, err)
		assert.NotErrorIs(t, err, ErrOutcomeUnknown)
	}
	assert.Zero(t, calls.Load(), "nothing sent")
}

func TestFindContactByEmailMatchesExactlyAndReadsTheMembership(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v1/calendars/contacts/list", r.URL.Path)
		assert.Equal(t, "jane@example.com", r.URL.Query().Get("query"))
		assert.Empty(t, r.URL.Query().Get("calendar_membership_tier_id"), "every tier, so another tier's membership shows")
		_, _ = w.Write([]byte(`{"entries":[
			{"id":"c1","user_id":"u1","email":"mary.jane@example.com","created_at":"2026-09-01T10:00:00Z","membership":null},
			{"id":"c3","user_id":"u3","email":"jane@example.com.evil","created_at":"2026-09-01T10:00:00Z","membership":null},
			{"id":"c4","user_id":"u4","email":"jane@exampl\u212a.com","created_at":"2026-09-01T10:00:00Z","membership":null},
			{"id":"c5","user_id":"u5","name":"jane@example.com","email":"other@example.com","created_at":"2026-09-01T10:00:00Z","membership":null},
			{"id":"c2","user_id":"u2","email":"Jane@Example.com","created_at":"2026-09-01T10:00:00Z",
			 "membership":{"status":"approved","calendar_membership_tier_id":"tier-members","registration_answers":[]}}
		],"has_more":false}`))
	}))
	defer srv.Close()

	got, err := New("k", srv.URL).FindContactByEmail(context.Background(), "jane@example.com")

	require.NoError(t, err)
	assert.Equal(t, ContactMembership{Found: true, UserID: "u2", TierID: "tier-members", Status: "approved"}, got,
		"only the exact email: not a longer one, a Unicode lookalike, or a name that matches")
}

func TestFindContactByEmailNotFoundAndScrubbedErrors(t *testing.T) {
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"entries":[],"has_more":false}`))
	}))
	defer empty.Close()
	got, err := New("k", empty.URL).FindContactByEmail(context.Background(), "jane@example.com")
	require.NoError(t, err)
	assert.False(t, got.Found)

	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"bad query jane@example.com"}`, http.StatusBadRequest)
	}))
	defer failing.Close()
	_, err = New("k", failing.URL).FindContactByEmail(context.Background(), "jane@example.com")
	var apiErr *APIError
	require.True(t, errors.As(err, &apiErr))
	assert.NotContains(t, err.Error(), "jane", "the email is in neither the URL nor the body kept")

	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closed.Close()
	_, err = New("k", closed.URL).FindContactByEmail(context.Background(), "jane@example.com")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "jane")
}
