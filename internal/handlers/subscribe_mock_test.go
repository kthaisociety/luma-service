package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kthaisociety/luma-service/internal/database"
	"github.com/kthaisociety/luma-service/internal/database/databasetest"
	"github.com/kthaisociety/luma-service/internal/luma"
	"github.com/kthaisociety/luma-service/internal/lumamock"
	"github.com/kthaisociety/luma-service/internal/subscription"
)

// membersTier is the mock's Members tier.
const membersTier = "calmemtier-mock-members"

// memLocker is a single-process stand-in for database.AdvisoryLocker.
type memLocker struct {
	mu    sync.Mutex
	locks map[int64]*sync.Mutex
}

func (l *memLocker) WithLock(ctx context.Context, key int64, fn func(context.Context) error) error {
	l.mu.Lock()
	if l.locks == nil {
		l.locks = map[int64]*sync.Mutex{}
	}
	if l.locks[key] == nil {
		l.locks[key] = &sync.Mutex{}
	}
	m := l.locks[key]
	l.mu.Unlock()
	m.Lock()
	defer m.Unlock()
	return fn(ctx)
}

// mockSubscribeRouter is the whole service in mock mode with subscriptions on, as cmd/api wires it.
func mockSubscribeRouter(m *lumamock.Mock, locker subscription.Locker) *gin.Engine {
	gin.SetMode(gin.TestMode)
	c := luma.NewWithTransport(lumamock.APIKey, "http://luma-mock.invalid", m.Transport())
	return NewRouter(Deps{Luma: c, Tags: c, PingDB: func(context.Context) error { return nil }, ServiceSecret: "s3cret",
		CommunityTierID: lumamock.CommunityTierID,
		Subscriber:      &subscription.Service{Luma: c, Locker: locker, TierID: lumamock.CommunityTierID},
		SubscribeSecret: subscribeSecret, SubscriptionsEnabled: true})
}

// mockBody answers every question of the mock's Community tier, which uses the real question IDs.
func mockBody(email string) string {
	return fmt.Sprintf(`{"first_name":"Test","last_name":"Subscriber","email":%q,"newsletter_consent":true,"answers":[
		{"question_id":"9wix9hco","values":["Female"]},
		{"question_id":"2ariqd6m","values":["KTH Royal Institute of Technology","Stockholm University"]},
		{"question_id":"3sktiffj","values":["2028"]},
		{"question_id":"imcjrjsp","values":["Master's Programme, Machine Learning"]},
		{"question_id":"gnkczeuz","values":["Machine Learning","Cybersecurity & AI Safety Engineering"]}]}`, email)
}

func community(t *testing.T, r http.Handler) []luma.Member {
	t.Helper()
	var body struct{ Members []luma.Member }
	require.NoError(t, json.Unmarshal(get(r, "/v1/community/members", "s3cret").Body.Bytes(), &body))
	return body.Members
}

func TestMockRegistrationIsReadableAndRepeatsAreNoOps(t *testing.T) {
	m := lumamock.New()
	r := mockSubscribeRouter(m, &memLocker{})
	before := len(community(t, r))

	w := post(r, "/v1/community/subscribe", mockBody(" New.Subscriber@Example.com "), subHeaders)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.JSONEq(t, `{"status":"registered","membership_status":"approved","answers_saved":true}`, w.Body.String())

	members := community(t, r)
	require.Len(t, members, before+1, "the new member is on /v1/community/members")
	var got luma.Member
	for _, mem := range members {
		if mem.Email == "new.subscriber@example.com" {
			got = mem
		}
	}
	require.NotEmpty(t, got.UserID, "stored under the normalized email")
	assert.Equal(t, "", got.Name, "Luma's add endpoint takes no names")
	answers := map[string][]string{}
	for _, a := range got.Answers {
		answers[a.QuestionID] = a.Values
	}
	assert.Equal(t, []string{"KTH Royal Institute of Technology", "Stockholm University"}, answers["2ariqd6m"])
	assert.Equal(t, []string{"2028"}, answers["3sktiffj"])

	w = post(r, "/v1/community/subscribe", mockBody("new.subscriber@example.com"), subHeaders)
	assert.JSONEq(t, `{"status":"already_registered","membership_status":"approved","answers_saved":false}`, w.Body.String())
	assert.Equal(t, 1, m.AddCalls(), "a repeat never reaches members/add")
}

func TestMockInvalidAnswersNeverReachLuma(t *testing.T) {
	m := lumamock.New()
	r := mockSubscribeRouter(m, &memLocker{})
	body := `{"first_name":"T","last_name":"S","email":"x@example.com","newsletter_consent":true,"answers":[
		{"question_id":"9wix9hco","values":["Female"]},{"question_id":"2ariqd6m","values":["KTH Royal Institute of Technology"]},
		{"question_id":"3sktiffj","values":["2099"]},{"question_id":"imcjrjsp","values":["Master's Programme, Machine Learning"]},
		{"question_id":"gnkczeuz","values":["Machine Learning"]}]}`

	w := post(r, "/v1/community/subscribe", body, subHeaders)

	assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
	assert.Contains(t, w.Body.String(), `"question_id":"3sktiffj"`)
	assert.Zero(t, m.AddCalls())
}

func TestMockOtherTiersAreLeftAlone(t *testing.T) {
	m := lumamock.New()
	r := mockSubscribeRouter(m, &memLocker{})

	// A visible Members-tier member (seed person 25): a conflict, nothing sent.
	w := post(r, "/v1/community/subscribe", mockBody("member25@example.com"), subHeaders)
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Contains(t, w.Body.String(), `"error":"membership_conflict"`)
	assert.Zero(t, m.AddCalls())

	// One the contacts list doesn't show: Luma is asked, refuses (in the mock), and the membership stays.
	m.AddContact("hidden.member@example.com", membersTier, "approved", true)
	w = post(r, "/v1/community/subscribe", mockBody("hidden.member@example.com"), subHeaders)
	assert.Equal(t, http.StatusBadGateway, w.Code)
	assert.JSONEq(t, `{"error":"luma_request_failed"}`, w.Body.String())
	tier, status, _ := m.Membership("hidden.member@example.com")
	assert.Equal(t, membersTier, tier)
	assert.Equal(t, "approved", status)
}

func TestMockInvisibleContactsAreUnconfirmed(t *testing.T) {
	m := lumamock.New()
	r := mockSubscribeRouter(m, &memLocker{})
	m.AddContact("unsubscribed@example.com", lumamock.CommunityTierID, "approved", true)

	w := post(r, "/v1/community/subscribe", mockBody("unsubscribed@example.com"), subHeaders)

	assert.Equal(t, http.StatusAccepted, w.Code)
	assert.JSONEq(t, `{"status":"unconfirmed","membership_status":"approved","answers_saved":false}`, w.Body.String())
}

func TestMockAmbiguousAddIsReconciled(t *testing.T) {
	m := lumamock.New()
	r := mockSubscribeRouter(m, &memLocker{})
	m.FailAfterNextAdd(http.StatusInternalServerError)

	w := post(r, "/v1/community/subscribe", mockBody("ambiguous@example.com"), subHeaders)

	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.JSONEq(t, `{"status":"registered","membership_status":"approved","answers_saved":true}`, w.Body.String())
	assert.Equal(t, 1, m.AddCalls(), "reconciled by reading, not by adding again")
}

func TestMockAmbiguousAndInvisibleIsUnknown(t *testing.T) {
	m := lumamock.New()
	r := mockSubscribeRouter(m, &memLocker{})
	m.AddContact("invisible@example.com", "", "", true)
	m.FailAfterNextAdd(http.StatusBadGateway)

	w := post(r, "/v1/community/subscribe", mockBody("invisible@example.com"), subHeaders)

	assert.Equal(t, http.StatusBadGateway, w.Code)
	assert.Contains(t, w.Body.String(), `"error":"outcome_unknown"`)
	assert.Contains(t, w.Body.String(), `"retry":"manual"`)
	assert.Empty(t, w.Header().Get("Retry-After"), "no invitation to retry automatically")
	assert.Equal(t, 1, m.AddCalls())
}

func TestMockRateLimitsAndOutages(t *testing.T) {
	m := lumamock.New()
	r := mockSubscribeRouter(m, &memLocker{})
	m.FailNext(http.StatusTooManyRequests, 100)
	w := post(r, "/v1/community/subscribe", mockBody("limited@example.com"), subHeaders)
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Contains(t, w.Body.String(), `"error":"temporarily_unavailable"`)
	assert.NotEmpty(t, w.Header().Get("Retry-After"))

	m = lumamock.New()
	r = mockSubscribeRouter(m, &memLocker{})
	m.FailNext(http.StatusInternalServerError, 1)
	w = post(r, "/v1/community/subscribe", mockBody("outage@example.com"), subHeaders)
	assert.Equal(t, http.StatusBadGateway, w.Code, "the tier schema couldn't be read")
	assert.JSONEq(t, `{"error":"luma_request_failed"}`, w.Body.String())
	assert.Zero(t, m.AddCalls())
}

// concurrent sends n identical registrations at once and returns the statuses.
func concurrent(t *testing.T, r http.Handler, n int, email string) []string {
	t.Helper()
	var wg sync.WaitGroup
	out := make([]string, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var body struct{ Status string }
			w := post(r, "/v1/community/subscribe", mockBody(email), subHeaders)
			_ = json.Unmarshal(w.Body.Bytes(), &body)
			out[i] = fmt.Sprintf("%d %s", w.Code, body.Status)
		}()
	}
	wg.Wait()
	return out
}

func checkOneAdd(t *testing.T, m *lumamock.Mock, statuses []string) {
	t.Helper()
	assert.Equal(t, 1, m.AddCalls(), "one members/add for many identical requests")
	registered := 0
	for _, s := range statuses {
		assert.Contains(t, []string{"200 registered", "200 already_registered"}, s)
		if s == "200 registered" {
			registered++
		}
	}
	assert.Equal(t, 1, registered)
}

func TestMockConcurrentSubmissionsAddOnce(t *testing.T) {
	m := lumamock.New()
	statuses := concurrent(t, mockSubscribeRouter(m, &memLocker{}), 10, "same@example.com")
	checkOneAdd(t, m, statuses)
}

// The same across "instances": two routers sharing one mock Luma and one Postgres.
func TestConcurrentSubmissionsAcrossInstancesAddOnce(t *testing.T) {
	db := databasetest.Open(t)
	m := lumamock.New()
	a := mockSubscribeRouter(m, database.AdvisoryLocker{DB: db})
	b := mockSubscribeRouter(m, database.AdvisoryLocker{DB: db})

	var wg sync.WaitGroup
	var sa, sb []string
	wg.Add(2)
	go func() { defer wg.Done(); sa = concurrent(t, a, 5, "across@example.com") }()
	go func() { defer wg.Done(); sb = concurrent(t, b, 5, "across@example.com") }()
	wg.Wait()

	checkOneAdd(t, m, append(sa, sb...))
}

// A whole registration against the full questionnaire: website backend → POST /v1/community/subscribe →
// members/add → the member read back through contacts/list, on the routes Orbit reads, in their shape.
func TestMockRegistrationWithTheFullQuestionnaire(t *testing.T) {
	m := lumamock.New()
	r := mockSubscribeRouter(m, &memLocker{})
	const programme = "Degree Programme in Computer Engineering – Systems Development and Digital Infrastructure"
	body := `{"first_name":"Test","last_name":"Subscriber","email":"sodertorn.subscriber@example.com","newsletter_consent":true,"answers":[
		{"question_id":"9wix9hco","values":["Other"]},
		{"question_id":"2ariqd6m","values":["Södertörn University","Other University"]},
		{"question_id":"3sktiffj","values":["2031"]},
		{"question_id":"imcjrjsp","values":["` + programme + `"]},
		{"question_id":"gnkczeuz","values":["Startups & Venture Creation"]}]}`
	before := len(community(t, r))

	w := post(r, "/v1/community/subscribe", body, subHeaders)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.JSONEq(t, `{"status":"registered","membership_status":"approved","answers_saved":true}`, w.Body.String())
	members := community(t, r)
	require.Len(t, members, before+1)
	var got luma.Member
	for _, mem := range members {
		if mem.Email == "sodertorn.subscriber@example.com" {
			got = mem
		}
	}
	require.NotEmpty(t, got.UserID)
	answers := map[string][]string{}
	for _, a := range got.Answers {
		answers[a.QuestionID] = a.Values
	}
	assert.Equal(t, map[string][]string{
		"9wix9hco": {"Other"}, "2ariqd6m": {"Södertörn University", "Other University"}, "3sktiffj": {"2031"},
		"imcjrjsp": {programme}, "gnkczeuz": {"Startups & Venture Creation"},
	}, answers, "exactly as sent, as Orbit's tagging reads them")
	assert.Empty(t, got.Tags, "registering tags nobody: Orbit's Refresh data does")

	// Also found by email through contacts/list?query=, as the subscription's own lookup does.
	found, err := luma.NewWithTransport(lumamock.APIKey, "http://luma-mock.invalid", m.Transport()).
		FindContactByEmail(context.Background(), "Sodertorn.Subscriber@example.com")
	require.NoError(t, err)
	assert.Equal(t, luma.ContactMembership{Found: true, UserID: got.UserID, TierID: lumamock.CommunityTierID, Status: "approved",
		Answers: got.Answers}, found)

	// An option that's close but not exact is refused before Luma is asked.
	near := strings.Replace(strings.Replace(body, "sodertorn.subscriber", "near.miss", 1), "–", "-", 1)
	w = post(r, "/v1/community/subscribe", near, subHeaders)
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
	assert.Contains(t, w.Body.String(), `"question_id":"imcjrjsp"`)
	assert.Equal(t, 1, m.AddCalls())
}
