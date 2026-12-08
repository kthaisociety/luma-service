package luma

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func fastRetries(t *testing.T) {
	t.Helper()
	base, limit := retryBase, maxRetryWait
	retryBase, maxRetryWait = time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { retryBase, maxRetryWait = base, limit })
}

func TestListContactTagsFollowsPages(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v1/calendars/contact-tags/list", r.URL.Path)
		assert.Equal(t, "k", r.Header.Get("x-luma-api-key"))
		if r.URL.Query().Get("pagination_cursor") == "" {
			_, _ = w.Write([]byte(`{"entries":[{"id":"tag-1","name":"Field: AI / Data","color":"purple"}],"has_more":true,"next_cursor":"c2"}`))
			return
		}
		_, _ = w.Write([]byte(`{"entries":[{"id":"tag-2","name":"Event Submitter","color":"red"}],"has_more":false}`))
	}))
	defer srv.Close()

	tags, err := New("k", srv.URL).ListContactTags(context.Background())

	require.NoError(t, err)
	assert.Equal(t, []ContactTag{{ID: "tag-1", Name: "Field: AI / Data"}, {ID: "tag-2", Name: "Event Submitter"}}, tags)
}

func TestApplyAndUnapplySendTheTagIDAndUsers(t *testing.T) {
	var got []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		body["path"] = r.URL.Path
		got = append(got, body)
		if r.URL.Path == "/v1/calendars/contact-tags/apply" {
			_, _ = w.Write([]byte(`{"applied_count":2,"skipped_count":1}`))
		} else {
			_, _ = w.Write([]byte(`{"removed_count":1,"skipped_count":0}`))
		}
	}))
	defer srv.Close()
	c := New("k", srv.URL)

	applied, err := c.ApplyTag(context.Background(), "tag-1", []string{"usr-a", "usr-b", "usr-c"})
	require.NoError(t, err)
	removed, err := c.UnapplyTag(context.Background(), "tag-1", []string{"usr-a"})
	require.NoError(t, err)

	assert.Equal(t, TagChange{Changed: 2, Skipped: 1}, applied)
	assert.Equal(t, TagChange{Changed: 1, Skipped: 0}, removed)
	assert.Equal(t, []map[string]any{
		{"path": "/v1/calendars/contact-tags/apply", "tag": "tag-1", "user_ids": []any{"usr-a", "usr-b", "usr-c"}},
		{"path": "/v1/calendars/contact-tags/unapply", "tag": "tag-1", "user_ids": []any{"usr-a"}},
	}, got)
}

func TestRateLimitIsRetriedThenSucceeds(t *testing.T) {
	fastRetries(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 3 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"applied_count":1,"skipped_count":0}`))
	}))
	defer srv.Close()

	change, err := New("k", srv.URL).ApplyTag(context.Background(), "tag-1", []string{"usr-a"})

	require.NoError(t, err)
	assert.Equal(t, 1, change.Changed)
	assert.Equal(t, int32(3), calls.Load())
}

func TestRateLimitGivesUpAfterMaxAttempts(t *testing.T) {
	fastRetries(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	_, err := New("k", srv.URL).UnapplyTag(context.Background(), "tag-1", []string{"usr-a"})

	assert.True(t, errors.Is(err, ErrRateLimited), "%v", err)
	assert.Equal(t, int32(maxAttempts), calls.Load())
}

func TestRetryStopsWhenTheCallerGivesUp(t *testing.T) {
	retryBase, maxRetryWait = time.Hour, time.Hour
	t.Cleanup(func() { retryBase, maxRetryWait = 2*time.Second, 30*time.Second })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, err := New("k", srv.URL).ListContactTags(ctx)

	assert.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestOtherErrorsAreNotRetried(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"message":"bad tag"}`))
	}))
	defer srv.Close()

	_, err := New("k", srv.URL).ApplyTag(context.Background(), "tag-x", []string{"usr-a"})

	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusBadRequest, apiErr.Status)
	assert.Equal(t, int32(1), calls.Load())
}

func TestRetryWait(t *testing.T) {
	assert.Equal(t, 7*time.Second, retryWait("7", 1), "Retry-After wins")
	assert.Equal(t, 2*time.Second, retryWait("", 1))
	assert.Equal(t, 8*time.Second, retryWait("", 3))
	assert.Equal(t, 30*time.Second, retryWait("", 10), "capped")
	assert.Equal(t, 30*time.Second, retryWait("600", 1), "capped")
}
