package luma

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListMembersFollowsPagesAndFlattensAnswers(t *testing.T) {
	var cursors []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v1/calendars/contacts/list", r.URL.Path)
		assert.Equal(t, "test-key", r.Header.Get("x-luma-api-key"))
		assert.Equal(t, "tier-community", r.URL.Query().Get("calendar_membership_tier_id"))
		assert.Equal(t, "approved", r.URL.Query().Get("membership_status"))
		cursors = append(cursors, r.URL.Query().Get("pagination_cursor"))

		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("pagination_cursor") == "" {
			_, _ = w.Write([]byte(`{"entries":[{"id":"c1","user_id":"u1","name":"Ada","first_name":"Ada","last_name":null,
				"email":"ada@example.com","created_at":"2026-09-01T10:00:00Z","membership":{"status":"approved",
				"registration_answers":[
					{"question_id":"q1","label":"Graduation year","question_type":"select","value":"2027"},
					{"question_id":"q2","label":"Areas of interest","question_type":"select","value":["NLP","Robotics"]},
					{"question_id":"q3","label":"Code of conduct","question_type":"agree-check","value":true},
					{"question_id":"q4","label":"Company","question_type":"company","value":{"company":"KTH","job_title":null}},
					{"question_id":"q5","label":"Anything else?","question_type":"text","value":null}
				]}}],"has_more":true,"next_cursor":"page-2"}`))
			return
		}
		_, _ = w.Write([]byte(`{"entries":[{"id":"c2","user_id":"u2","name":null,"first_name":null,"last_name":null,
			"email":"b@example.com","created_at":"2026-09-02T10:00:00Z","membership":null}],"has_more":false}`))
	}))
	defer srv.Close()

	members, err := New("test-key", srv.URL).ListMembers(context.Background(), "tier-community")
	require.NoError(t, err)

	assert.Equal(t, []string{"", "page-2"}, cursors)
	require.Len(t, members, 2)
	assert.Equal(t, "Ada", members[0].Name)
	assert.Equal(t, "", members[0].LastName)
	assert.Equal(t, []Answer{
		{QuestionID: "q1", Label: "Graduation year", Type: "select", Values: []string{"2027"}},
		{QuestionID: "q2", Label: "Areas of interest", Type: "select", Values: []string{"NLP", "Robotics"}},
		{QuestionID: "q3", Label: "Code of conduct", Type: "agree-check", Values: []string{"true"}},
		{QuestionID: "q4", Label: "Company", Type: "company", Values: []string{"KTH"}},
		{QuestionID: "q5", Label: "Anything else?", Type: "text", Values: []string{}},
	}, members[0].Answers)
	assert.Equal(t, []Answer{}, members[1].Answers)
}

func TestListMembersKeepsTagsAsLumaReturnsThem(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v1/calendars/contacts/list", r.URL.Path)
		assert.Equal(t, "tier-community", r.URL.Query().Get("calendar_membership_tier_id"))
		assert.Equal(t, "approved", r.URL.Query().Get("membership_status"))
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("pagination_cursor") == "" {
			// Order, names and duplicate-looking prefixes are kept exactly: no normalization here.
			_, _ = w.Write([]byte(`{"entries":[
				{"id":"c1","user_id":"u1","email":"a@example.com","created_at":"2026-09-01T10:00:00Z","membership":null,
				 "tags":[{"id":"tag-2","name":"Interest: NLP"},{"id":"tag-1","name":"Field: Computer Science"},{"id":"tag-3","name":"interest: nlp"}]},
				{"id":"c2","user_id":"u2","email":"b@example.com","created_at":"2026-09-01T10:00:00Z","membership":null,"tags":[]}
			],"has_more":true,"next_cursor":"page-2"}`))
			return
		}
		_, _ = w.Write([]byte(`{"entries":[
			{"id":"c3","user_id":"u3","email":"c@example.com","created_at":"2026-09-01T10:00:00Z","membership":null,"tags":null},
			{"id":"c4","user_id":"u4","email":"d@example.com","created_at":"2026-09-01T10:00:00Z","membership":null,
			 "tags":[{"id":"tag-9","name":"Profile: Missing registration data"}]},
			{"id":"c5","user_id":"u5","email":"e@example.com","created_at":"2026-09-01T10:00:00Z","membership":null}
		],"has_more":false}`))
	}))
	defer srv.Close()

	members, err := New("test-key", srv.URL).ListMembers(context.Background(), "tier-community")
	require.NoError(t, err)

	require.Len(t, members, 5)
	assert.Equal(t, []Tag{
		{ID: "tag-2", Name: "Interest: NLP"},
		{ID: "tag-1", Name: "Field: Computer Science"},
		{ID: "tag-3", Name: "interest: nlp"},
	}, members[0].Tags)
	assert.Equal(t, []Tag{}, members[1].Tags, "empty list")
	assert.Equal(t, []Tag{}, members[2].Tags, "null becomes an empty list")
	assert.Equal(t, []Tag{{ID: "tag-9", Name: "Profile: Missing registration data"}}, members[3].Tags, "tags on a later page")
	assert.Equal(t, []Tag{}, members[4].Tags, "missing becomes an empty list")
}

func TestListTiersMapsQuestionSettingsAndApproval(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v1/memberships/tiers/list", r.URL.Path)
		assert.Equal(t, "test-key", r.Header.Get("x-luma-api-key"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"entries":[
			{"id":"tier-community","name":"Community","description":null,"tint_color":"#000000","is_hidden":false,
			 "access_info":{"type":"free","require_approval":false},
			 "registration_questions":[
				{"id":"q1","label":"Graduation year","question_type":"select","required":true,"options":["2026","2027"]},
				{"id":"q2","label":"Areas of interest","question_type":"select","required":true,"options":["NLP","Robotics"],"multiple":true},
				{"id":"q3","label":"Programme","question_type":"select","required":false,"options":["CS"],"multiple":null},
				{"id":"q4","label":"Anything else?","question_type":"text","required":false,"multiline":true},
				{"id":"q5","label":"Terms","question_type":"terms","required":true,"terms":{"content_type":"link","url":"https://example.com","collect_signature":false}}
			 ]},
			{"id":"tier-paid","name":"Paid","description":"Paid tier","tint_color":"#000000","is_hidden":true,
			 "access_info":{"type":"payment-once","amount":100,"currency":"sek","require_approval":true},
			 "registration_questions":[]},
			{"id":"tier-old","name":"No access info","description":null,"registration_questions":[]}
		],"has_more":false}`))
	}))
	defer srv.Close()

	tiers, err := New("test-key", srv.URL).ListTiers(context.Background())
	require.NoError(t, err)

	require.Len(t, tiers, 3)
	assert.Equal(t, Tier{
		ID: "tier-community", Name: "Community", RequireApproval: false, AccessType: "free",
		Questions: []Question{
			{ID: "q1", Label: "Graduation year", Type: "select", Required: true, Options: []string{"2026", "2027"}, Multiple: false},
			{ID: "q2", Label: "Areas of interest", Type: "select", Required: true, Options: []string{"NLP", "Robotics"}, Multiple: true},
			{ID: "q3", Label: "Programme", Type: "select", Required: false, Options: []string{"CS"}, Multiple: false},
			{ID: "q4", Label: "Anything else?", Type: "text", Required: false, Options: []string{}, Multiple: false},
			{ID: "q5", Label: "Terms", Type: "terms", Required: true, Options: []string{}, Multiple: false},
		},
	}, tiers[0])
	assert.Equal(t, Tier{ID: "tier-paid", Name: "Paid", Description: "Paid tier", RequireApproval: true, Questions: []Question{}, AccessType: "payment-once"}, tiers[1])
	assert.Equal(t, Tier{ID: "tier-old", Name: "No access info", Questions: []Question{}}, tiers[2])
}

func TestNon2xxIsAnAPIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"invalid api key"}`, http.StatusUnauthorized)
	}))
	defer srv.Close()

	_, err := New("bad-key", srv.URL).ListTiers(context.Background())

	var apiErr *APIError
	require.True(t, errors.As(err, &apiErr))
	assert.Equal(t, http.StatusUnauthorized, apiErr.Status)
}
