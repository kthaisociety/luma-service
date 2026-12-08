package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kthaisociety/luma-service/internal/luma"
)

type fakeLuma struct {
	tiers       []luma.Tier
	members     []luma.Member
	contactTags []luma.ContactTag
	gotTierID   string
	err         error
}

func (f *fakeLuma) GetCalendar(context.Context) (luma.Calendar, error) {
	return luma.Calendar{ID: "cal-1"}, f.err
}

func (f *fakeLuma) ListEvents(context.Context, time.Time, time.Time) ([]luma.Event, error) {
	return []luma.Event{}, f.err
}

func (f *fakeLuma) ListTiers(context.Context) ([]luma.Tier, error) {
	if f.tiers == nil {
		return []luma.Tier{}, f.err
	}
	return f.tiers, f.err
}

func (f *fakeLuma) ListContactTags(context.Context) ([]luma.ContactTag, error) {
	return f.contactTags, f.err
}

func (f *fakeLuma) ListMembers(_ context.Context, tierID string) ([]luma.Member, error) {
	f.gotTierID = tierID
	return f.members, f.err
}

func newTestRouter(l LumaReader) *gin.Engine {
	gin.SetMode(gin.TestMode)
	return NewRouter(Deps{
		Luma:            l,
		PingDB:          func(context.Context) error { return nil },
		ServiceSecret:   "s3cret",
		CommunityTierID: "tier-community",
	})
}

func get(r http.Handler, path, secret string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if secret != "" {
		req.Header.Set("X-Service-Secret", secret)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestV1RequiresTheServiceSecret(t *testing.T) {
	r := newTestRouter(&fakeLuma{})

	assert.Equal(t, http.StatusUnauthorized, get(r, "/v1/tiers", "").Code)
	assert.Equal(t, http.StatusUnauthorized, get(r, "/v1/tiers", "wrong").Code)
	assert.Equal(t, http.StatusOK, get(r, "/v1/tiers", "s3cret").Code)
}

func TestEmptyConfiguredSecretRejectsEverything(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := NewRouter(Deps{Luma: &fakeLuma{}, PingDB: func(context.Context) error { return nil }})

	assert.Equal(t, http.StatusUnauthorized, get(r, "/v1/tiers", "anything").Code)
}

func TestHealthNeedsNoSecret(t *testing.T) {
	assert.Equal(t, http.StatusOK, get(newTestRouter(&fakeLuma{}), "/health", "").Code)
}

func TestCommunityMembersUsesTheConfiguredTier(t *testing.T) {
	fake := &fakeLuma{members: []luma.Member{{ID: "c1", Answers: []luma.Answer{}}}}

	w := get(newTestRouter(fake), "/v1/community/members", "s3cret")

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "tier-community", fake.gotTierID)
	var body struct {
		TierID  string        `json:"tier_id"`
		Members []luma.Member `json:"members"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, "tier-community", body.TierID)
	assert.Len(t, body.Members, 1)
}

// Pins the /v1/community/members JSON: every field callers already read keeps its name and shape, and
// tags is always present, as [] rather than null for an untagged member.
func TestCommunityMembersJSONContract(t *testing.T) {
	created := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	fake := &fakeLuma{members: []luma.Member{
		{
			ID: "c1", UserID: "u1", Name: "Member One", FirstName: "Member", LastName: "One",
			Email: "one@example.com", CreatedAt: created,
			Answers: []luma.Answer{{QuestionID: "q1", Label: "Graduation year", Type: "select", Values: []string{"2027"}}},
			Tags:    []luma.Tag{{ID: "tag-1", Name: "Graduation: 2027"}, {ID: "tag-2", Name: "Interest: NLP"}},
		},
		{ID: "c2", UserID: "u2", Email: "two@example.com", CreatedAt: created, Answers: []luma.Answer{}, Tags: []luma.Tag{}},
	}}

	w := get(newTestRouter(fake), "/v1/community/members", "s3cret")

	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"tier_id":"tier-community","members":[
		{"id":"c1","user_id":"u1","name":"Member One","first_name":"Member","last_name":"One",
		 "email":"one@example.com","created_at":"2026-09-01T10:00:00Z",
		 "answers":[{"question_id":"q1","label":"Graduation year","type":"select","values":["2027"]}],
		 "tags":[{"id":"tag-1","name":"Graduation: 2027"},{"id":"tag-2","name":"Interest: NLP"}]},
		{"id":"c2","user_id":"u2","name":"","first_name":"","last_name":"",
		 "email":"two@example.com","created_at":"2026-09-01T10:00:00Z","answers":[],"tags":[]}
	]}`, w.Body.String())
}

// Pins the /v1/tiers JSON: the original fields keep their names, and the question settings and approval
// flag are always present, with options as [] rather than null.
func TestTiersJSONContract(t *testing.T) {
	fake := &fakeLuma{tiers: []luma.Tier{{
		ID: "tier-community", Name: "Community", Description: "", RequireApproval: true,
		Questions: []luma.Question{
			{ID: "q1", Label: "Areas of interest", Type: "select", Required: true, Options: []string{"NLP", "Robotics"}, Multiple: true},
			{ID: "q2", Label: "Anything else?", Type: "text", Options: []string{}},
		},
	}}}

	w := get(newTestRouter(fake), "/v1/tiers", "s3cret")

	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"tiers":[{
		"id":"tier-community","name":"Community","description":"","require_approval":true,
		"questions":[
			{"id":"q1","label":"Areas of interest","type":"select","required":true,"options":["NLP","Robotics"],"multiple":true},
			{"id":"q2","label":"Anything else?","type":"text","required":false,"options":[],"multiple":false}
		]}]}`, w.Body.String())
}

func TestLumaFailureIsABadGateway(t *testing.T) {
	w := get(newTestRouter(&fakeLuma{err: errors.New("boom")}), "/v1/community/members", "s3cret")

	assert.Equal(t, http.StatusBadGateway, w.Code)
	assert.NotContains(t, w.Body.String(), "boom")
}

func TestEventsRejectsABadTime(t *testing.T) {
	w := get(newTestRouter(&fakeLuma{}), "/v1/events?after=yesterday", "s3cret")

	assert.Equal(t, http.StatusBadRequest, w.Code)
}
