package handlers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kthaisociety/luma-service/internal/database"
	"github.com/kthaisociety/luma-service/internal/luma"
	"github.com/kthaisociety/luma-service/internal/subscription"
)

const subscribeSecret = "sub-secret"

var subHeaders = map[string]string{"X-Service-Subscribe-Secret": subscribeSecret}

// fakeSubscriber answers with res or err and counts calls.
type fakeSubscriber struct {
	mu    sync.Mutex
	calls int
	got   subscription.Request
	res   subscription.Result
	err   error
}

func (f *fakeSubscriber) Register(_ context.Context, r subscription.Request) (subscription.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.got = r
	return f.res, f.err
}

func subscribeRouter(s Subscriber, enabled bool) *gin.Engine {
	gin.SetMode(gin.TestMode)
	return NewRouter(Deps{
		Luma: &fakeLuma{}, Tags: &fakeTags{}, PingDB: func(context.Context) error { return nil },
		ServiceSecret: "s3cret", WriteSecret: writeSecret, TagWritesEnabled: true, CommunityTierID: "tier-community",
		Subscriber: s, SubscribeSecret: subscribeSecret, SubscriptionsEnabled: enabled,
	})
}

const validBody = `{"first_name":"Jane","last_name":"Doe","email":"jane@example.com","newsletter_consent":true,
	"answers":[{"question_id":"9wix9hco","values":["Female"]}]}`

func TestSubscribeNeedsItsOwnSecretOnly(t *testing.T) {
	f := &fakeSubscriber{res: subscription.Result{Status: subscription.Registered}}
	r := subscribeRouter(f, true)

	for name, h := range map[string]map[string]string{
		"none":                {},
		"wrong":               {"X-Service-Subscribe-Secret": "nope"},
		"read secret":         {"X-Service-Secret": "s3cret"},
		"write secrets":       bothSecrets,
		"read in its header":  {"X-Service-Subscribe-Secret": "s3cret"},
		"write in its header": {"X-Service-Subscribe-Secret": writeSecret},
	} {
		w := post(r, "/v1/community/subscribe", validBody, h)
		assert.Equal(t, http.StatusUnauthorized, w.Code, name)
		assert.JSONEq(t, `{"error":"unauthorized"}`, w.Body.String(), name)
	}
	assert.Zero(t, f.calls)
	assert.Equal(t, http.StatusOK, post(r, "/v1/community/subscribe", validBody, subHeaders).Code)
}

func TestTheSubscribeSecretOpensNothingElse(t *testing.T) {
	r := subscribeRouter(&fakeSubscriber{}, true)
	for _, path := range []string{"/v1/calendar", "/v1/events", "/v1/tiers", "/v1/community/members", "/v1/contact-tags"} {
		req := map[string]string{"X-Service-Subscribe-Secret": subscribeSecret}
		w := httpGet(r, path, req)
		assert.Equal(t, http.StatusUnauthorized, w.Code, path)
	}
	w := post(r, "/v1/contact-tags/apply", `{"tag_id":"t","user_ids":["u"]}`,
		map[string]string{"X-Service-Subscribe-Secret": subscribeSecret, "X-Service-Secret": subscribeSecret, "X-Service-Write-Secret": subscribeSecret})
	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

func httpGet(r http.Handler, path string, headers map[string]string) *httptest.ResponseRecorder {
	req, _ := http.NewRequest(http.MethodGet, path, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestSubscribeOffOrUnconfigured(t *testing.T) {
	f := &fakeSubscriber{}
	w := post(subscribeRouter(f, false), "/v1/community/subscribe", validBody, subHeaders)
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.JSONEq(t, `{"error":"subscriptions_disabled","message":"community subscriptions are switched off"}`, w.Body.String())

	gin.SetMode(gin.TestMode)
	empty := NewRouter(Deps{Luma: &fakeLuma{}, PingDB: func(context.Context) error { return nil }, ServiceSecret: "s3cret",
		Subscriber: f, SubscriptionsEnabled: true})
	assert.Equal(t, http.StatusUnauthorized, post(empty, "/v1/community/subscribe", validBody, map[string]string{"X-Service-Subscribe-Secret": ""}).Code,
		"an empty configured secret refuses everything")
	assert.Zero(t, f.calls)
}

func TestSubscribeRefusesMalformedBodies(t *testing.T) {
	f := &fakeSubscriber{}
	r := subscribeRouter(f, true)
	for name, body := range map[string]string{
		"not JSON":            `{"first_name":`,
		"array":               `[]`,
		"unknown field":       `{"first_name":"J","last_name":"D","email":"j@example.com","newsletter_consent":true,"nickname":"x"}`,
		"tier id":             `{"first_name":"J","last_name":"D","email":"j@example.com","newsletter_consent":true,"membership_tier_id":"tier-members"}`,
		"another tier field":  `{"first_name":"J","last_name":"D","email":"j@example.com","newsletter_consent":true,"tier_id":"tier-members"}`,
		"unknown answer key":  `{"first_name":"J","last_name":"D","email":"j@example.com","newsletter_consent":true,"answers":[{"question_id":"q","value":"x"}]}`,
		"trailing data":       validBody + `{}`,
		"too large":           `{"first_name":"` + strings.Repeat("a", 20<<10) + `"}`,
		"consent as a string": `{"first_name":"J","last_name":"D","email":"j@example.com","newsletter_consent":"yes"}`,
	} {
		w := post(r, "/v1/community/subscribe", body, subHeaders)
		assert.Equal(t, http.StatusBadRequest, w.Code, name)
		assert.Contains(t, w.Body.String(), `"error":"invalid_request"`, name)
	}
	req, _ := http.NewRequest(http.MethodPost, "/v1/community/subscribe", strings.NewReader(validBody))
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("X-Service-Subscribe-Secret", subscribeSecret)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code, "Content-Type")
	assert.Zero(t, f.calls, "nothing reaches the service")
}

func TestSubscribeResponses(t *testing.T) {
	for name, tc := range map[string]struct {
		res        subscription.Result
		err        error
		status     int
		body       string
		retryAfter string
	}{
		"registered": {res: subscription.Result{Status: subscription.Registered, MembershipStatus: "approved", AnswersSaved: true}, status: 200,
			body: `{"status":"registered","membership_status":"approved","answers_saved":true}`},
		"already": {res: subscription.Result{Status: subscription.AlreadyRegistered, MembershipStatus: "approved"}, status: 200,
			body: `{"status":"already_registered","membership_status":"approved","answers_saved":false}`},
		"pending": {res: subscription.Result{Status: subscription.Pending, MembershipStatus: "pending"}, status: 202,
			body: `{"status":"pending","membership_status":"pending","answers_saved":false}`},
		"unconfirmed": {res: subscription.Result{Status: subscription.Unconfirmed, MembershipStatus: "approved"}, status: 202,
			body: `{"status":"unconfirmed","membership_status":"approved","answers_saved":false}`},
		"invalid request": {err: &subscription.RequestError{Message: "newsletter_consent must be true"}, status: 400,
			body: `{"error":"invalid_request","message":"newsletter_consent must be true"}`},
		"invalid answers": {err: &subscription.AnswerError{Message: `invalid answer to "Expected graduation year": not one of the options`, QuestionID: "3sktiffj"}, status: 422,
			body: `{"error":"invalid_answers","message":"invalid answer to \"Expected graduation year\": not one of the options","question_id":"3sktiffj"}`},
		"conflict": {err: &subscription.ConflictError{Reason: "the email belongs to another tier"}, status: 409,
			body: `{"error":"membership_conflict","message":"the email belongs to another tier"}`},
		"tier unusable": {err: &subscription.SchemaError{Reason: "paid"}, status: 503, retryAfter: "300",
			body: `{"error":"temporarily_unavailable","message":"the Community tier can't take registrations right now"}`},
		"busy": {err: fmt.Errorf("x: %w", database.ErrLockTimeout), status: 503, retryAfter: "10",
			body: `{"error":"temporarily_unavailable","message":"another registration for this email is in progress"}`},
		"rate limited add": {err: &luma.RateLimitedError{RetryAfter: "45"}, status: 503, retryAfter: "45",
			body: `{"error":"temporarily_unavailable","message":"Luma is rate limiting"}`},
		"rate limited read": {err: fmt.Errorf("x: %w", luma.ErrRateLimited), status: 503, retryAfter: "60",
			body: `{"error":"temporarily_unavailable","message":"Luma is rate limiting"}`},
		"odd retry-after": {err: &luma.RateLimitedError{RetryAfter: "soon"}, status: 503, retryAfter: "60",
			body: `{"error":"temporarily_unavailable","message":"Luma is rate limiting"}`},
		"outcome unknown": {err: fmt.Errorf("%w: status 500", luma.ErrOutcomeUnknown), status: 502, retryAfter: "",
			body: `{"error":"outcome_unknown","message":"Luma may or may not have registered the member; don't retry automatically, check in Luma","retry":"manual"}`},
		"luma failed": {err: &luma.APIError{Status: 400, Body: "jane@example.com secret-detail"}, status: 502,
			body: `{"error":"luma_request_failed"}`},
	} {
		w := post(subscribeRouter(&fakeSubscriber{res: tc.res, err: tc.err}, true), "/v1/community/subscribe", validBody, subHeaders)
		assert.Equal(t, tc.status, w.Code, name)
		assert.JSONEq(t, tc.body, w.Body.String(), name)
		assert.Equal(t, tc.retryAfter, w.Header().Get("Retry-After"), name)
		assert.NotContains(t, w.Body.String(), "jane@example.com", name)
	}
}

func TestSubscribePassesTheRequestThrough(t *testing.T) {
	f := &fakeSubscriber{res: subscription.Result{Status: subscription.Registered}}
	post(subscribeRouter(f, true), "/v1/community/subscribe", validBody, subHeaders)

	require.Equal(t, 1, f.calls)
	assert.Equal(t, "jane@example.com", f.got.Email)
	assert.Equal(t, []subscription.Answer{{QuestionID: "9wix9hco", Values: []string{"Female"}}}, f.got.Answers)
}
