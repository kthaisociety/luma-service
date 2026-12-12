package lumamock_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kthaisociety/luma-service/internal/luma"
	"github.com/kthaisociety/luma-service/internal/lumamock"
)

func client(m *lumamock.Mock) *luma.Client {
	return luma.NewWithTransport(lumamock.APIKey, "http://luma-mock.invalid", m.Transport())
}

func tagNames(m luma.Member) []string {
	var out []string
	for _, t := range m.Tags {
		out = append(out, t.Name)
	}
	slices.Sort(out)
	return out
}

func byUser(members []luma.Member, userID string) luma.Member {
	for _, m := range members {
		if m.UserID == userID {
			return m
		}
	}
	return luma.Member{}
}

func tagID(t *testing.T, c *luma.Client, name string) string {
	t.Helper()
	tags, err := c.ListContactTags(context.Background())
	require.NoError(t, err)
	for _, tag := range tags {
		if tag.Name == name {
			return tag.ID
		}
	}
	t.Fatalf("no tag %q", name)
	return ""
}

func TestOnlyApprovedCommunityMembersAreListed(t *testing.T) {
	members, err := client(lumamock.New()).ListMembers(context.Background(), lumamock.CommunityTierID)

	require.NoError(t, err)
	assert.Len(t, members, 24, "27 people: 2 not approved, 1 in another tier")
	for _, u := range []string{"usr-mock-23", "usr-mock-24", "usr-mock-25"} {
		assert.Empty(t, byUser(members, u).UserID, "%s isn't an approved Community member", u)
	}
	for _, m := range members {
		assert.True(t, strings.HasSuffix(m.Email, "@example.com"), "synthetic only")
	}
}

func TestMembersInLumasWireFormat(t *testing.T) {
	members, err := client(lumamock.New()).ListMembers(context.Background(), lumamock.CommunityTierID)
	require.NoError(t, err)

	m := byUser(members, "usr-mock-02")
	answers := map[string][]string{}
	for _, a := range m.Answers {
		answers[a.QuestionID] = a.Values
	}
	assert.Equal(t, []string{"KTH Royal Institute of Technology", "Stockholm University"}, answers["2ariqd6m"], "multiple choice")
	assert.Equal(t, []string{"2028"}, answers["3sktiffj"])
	assert.Equal(t, []string{"Master's Programme, Machine Learning"}, answers["imcjrjsp"])
	assert.Contains(t, tagNames(m), "Field: AI / Data")
	assert.Empty(t, byUser(members, "usr-mock-21").Answers, "missing registration data")
}

func TestThePaginationIsFollowed(t *testing.T) {
	m := lumamock.New()
	m.SetPageSize(5)

	members, err := client(m).ListMembers(context.Background(), lumamock.CommunityTierID)
	require.NoError(t, err)
	tags, err := client(m).ListContactTags(context.Background())
	require.NoError(t, err)

	assert.Len(t, members, 24, "five pages")
	seen := map[string]bool{}
	for _, mem := range members {
		assert.False(t, seen[mem.UserID], "no member twice")
		seen[mem.UserID] = true
	}
	assert.Greater(t, len(tags), 50)
}

func TestTiersCarryTheQuestionSettings(t *testing.T) {
	tiers, err := client(lumamock.New()).ListTiers(context.Background())
	require.NoError(t, err)

	var community luma.Tier
	for _, tr := range tiers {
		if tr.ID == lumamock.CommunityTierID {
			community = tr
		}
	}
	require.Equal(t, "Community", community.Name)
	require.Len(t, community.Questions, 5)
	for _, q := range community.Questions {
		assert.True(t, q.Required)
		assert.NotEmpty(t, q.Options, q.Label)
		assert.Equal(t, q.Label == "University" || q.Label == "Areas of interest", q.Multiple, q.Label)
	}
}

func TestEveryTagCarriedHasADefinition(t *testing.T) {
	c := client(lumamock.New())
	tags, err := c.ListContactTags(context.Background())
	require.NoError(t, err)
	defined := map[string]bool{}
	for _, tag := range tags {
		defined[tag.ID] = true
	}
	members, err := c.ListMembers(context.Background(), lumamock.CommunityTierID)
	require.NoError(t, err)
	for _, m := range members {
		for _, tag := range m.Tags {
			assert.True(t, defined[tag.ID], tag.Name)
		}
	}
}

func TestApplyAndUnapplyChangeTheState(t *testing.T) {
	c := client(lumamock.New())
	ctx := context.Background()
	g2027, g2026 := tagID(t, c, "Graduation: 2027"), tagID(t, c, "Graduation: 2026")

	added, err := c.ApplyTag(ctx, g2027, []string{"usr-mock-07", "usr-mock-01", "usr-unknown"})
	require.NoError(t, err)
	removed, err := c.UnapplyTag(ctx, g2026, []string{"usr-mock-07"})
	require.NoError(t, err)

	assert.Equal(t, luma.TagChange{Changed: 1, Skipped: 1}, added, "01 already had it; an unknown user is skipped")
	assert.Equal(t, luma.TagChange{Changed: 1}, removed)
	members, err := c.ListMembers(ctx, lumamock.CommunityTierID)
	require.NoError(t, err)
	got := tagNames(byUser(members, "usr-mock-07"))
	assert.Contains(t, got, "Graduation: 2027")
	assert.NotContains(t, got, "Graduation: 2026")

	again, err := c.UnapplyTag(ctx, g2026, []string{"usr-mock-07"})
	require.NoError(t, err)
	assert.Zero(t, again.Changed, "idempotent")
}

func TestUnmanagedTagsAreOnlyChangedWhenAsked(t *testing.T) {
	c := client(lumamock.New())
	ctx := context.Background()

	_, err := c.ApplyTag(ctx, tagID(t, c, "Interest: Machine Learning"), []string{"usr-mock-01"})
	require.NoError(t, err)

	members, err := c.ListMembers(ctx, lumamock.CommunityTierID)
	require.NoError(t, err)
	assert.Contains(t, tagNames(byUser(members, "usr-mock-01")), "Event Submitter")
}

func TestUpstreamErrors(t *testing.T) {
	t.Run("a wrong API key is refused", func(t *testing.T) {
		c := luma.NewWithTransport("real-looking-key", "http://luma-mock.invalid", lumamock.New().Transport())
		_, err := c.ListContactTags(context.Background())
		var apiErr *luma.APIError
		require.ErrorAs(t, err, &apiErr)
		assert.Equal(t, http.StatusUnauthorized, apiErr.Status)
	})
	t.Run("a rate limit is retried by the real client", func(t *testing.T) {
		m := lumamock.New()
		m.FailNext(http.StatusTooManyRequests, 2)
		_, err := client(m).ListContactTags(context.Background())
		assert.NoError(t, err)
	})
	t.Run("a lasting rate limit becomes ErrRateLimited", func(t *testing.T) {
		m := lumamock.New()
		m.FailNext(http.StatusTooManyRequests, 10)
		_, err := client(m).ApplyTag(context.Background(), "tag-mock-01", []string{"usr-mock-01"})
		assert.ErrorIs(t, err, luma.ErrRateLimited)
	})
	t.Run("an outage is an APIError", func(t *testing.T) {
		m := lumamock.New()
		m.FailNext(http.StatusInternalServerError, 1)
		_, err := client(m).ListMembers(context.Background(), lumamock.CommunityTierID)
		var apiErr *luma.APIError
		require.ErrorAs(t, err, &apiErr)
		assert.Equal(t, http.StatusInternalServerError, apiErr.Status)
	})
	t.Run("an unknown tag is a 404", func(t *testing.T) {
		_, err := client(lumamock.New()).ApplyTag(context.Background(), "tag-nope", []string{"usr-mock-01"})
		var apiErr *luma.APIError
		require.ErrorAs(t, err, &apiErr)
		assert.Equal(t, http.StatusNotFound, apiErr.Status)
	})
}

func TestUnknownPathsAre404(t *testing.T) {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/v1/nope", nil)
	r.Header.Set("x-luma-api-key", lumamock.APIKey)
	lumamock.New().ServeHTTP(w, r)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestConcurrentWritesAndReads(t *testing.T) {
	m := lumamock.New()
	c := client(m)
	ctx := context.Background()
	id := tagID(t, c, "Interest: Natural Language Processing")
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			user := fmt.Sprintf("usr-mock-%02d", i%22+1)
			if i%2 == 0 {
				_, _ = c.ApplyTag(ctx, id, []string{user})
			} else {
				_, _ = c.UnapplyTag(ctx, id, []string{user})
			}
		}()
		go func() {
			defer wg.Done()
			_, err := c.ListMembers(ctx, lumamock.CommunityTierID)
			assert.NoError(t, err)
		}()
	}
	wg.Wait()
	members, err := c.ListMembers(ctx, lumamock.CommunityTierID)
	require.NoError(t, err)
	for _, mem := range members {
		count := 0
		for _, tag := range mem.Tags {
			if tag.ID == id {
				count++
			}
		}
		assert.LessOrEqual(t, count, 1, "never applied twice")
	}
}

func TestEachMockIsIndependentAndDeterministic(t *testing.T) {
	a, b := lumamock.New(), lumamock.New()
	_, err := client(a).ApplyTag(context.Background(), tagID(t, client(a), "Graduation: 2027"), []string{"usr-mock-21"})
	require.NoError(t, err)

	list := func(m *lumamock.Mock) string {
		members, err := client(m).ListMembers(context.Background(), lumamock.CommunityTierID)
		require.NoError(t, err)
		out, _ := json.Marshal(members)
		return string(out)
	}
	assert.NotEqual(t, list(a), list(b))
	assert.Equal(t, list(b), list(lumamock.New()), "the same seed every time")
}

func addRaw(t *testing.T, m *lumamock.Mock, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, "http://luma-mock.invalid/v1/memberships/members/add", strings.NewReader(body))
	req.Header.Set("x-luma-api-key", lumamock.APIKey)
	resp, err := m.Transport().RoundTrip(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestMembersAddChecksLumasWriteFormat(t *testing.T) {
	const ok = `{"question_id":"9wix9hco","label":"Gender","question_type":"select","value":"Female"},
		{"question_id":"2ariqd6m","label":"University","question_type":"select","value":["Lund University"],"multiple":true},
		{"question_id":"3sktiffj","label":"Expected graduation year","question_type":"select","value":"2028"},
		{"question_id":"imcjrjsp","label":"Programme","question_type":"select","value":"Degree Programme in Electrical Engineering"},
		{"question_id":"gnkczeuz","label":"Areas of interest","question_type":"select","value":["Machine Learning"],"multiple":true}`
	body := func(email, answers string) string {
		return `{"email":"` + email + `","membership_tier_id":"` + lumamock.CommunityTierID + `","registration_answers":[` + answers + `]}`
	}
	m := lumamock.New()

	status, resp := addRaw(t, m, body("w@example.com", ok))
	require.Equal(t, http.StatusOK, status, resp)
	assert.JSONEq(t, `{"membership_id":"mem-cont-mock-new-01","status":"approved"}`, resp)

	for name, b := range map[string]string{
		"single choice as a list": body("a@example.com", strings.Replace(ok, `"value":"Female"`, `"value":["Female"]`, 1)),
		"multiple without flag":   body("b@example.com", strings.Replace(ok, `"value":["Lund University"],"multiple":true`, `"value":["Lund University"]`, 1)),
		"not an option":           body("c@example.com", strings.Replace(ok, `"2028"`, `"2099"`, 1)),
		"missing question":        body("d@example.com", strings.SplitN(ok, "},", 2)[1]),
		"bad email":               body("not-an-email", ok),
		"names aren't a field":    strings.Replace(body("e@example.com", ok), `{"email"`, `{"first_name":"T","email"`, 1),
	} {
		status, _ := addRaw(t, m, b)
		assert.Equal(t, http.StatusBadRequest, status, name)
	}

	c := client(m)
	found, err := c.FindContactByEmail(context.Background(), "W@example.com")
	require.NoError(t, err)
	assert.Equal(t, "usr-mock-new-01", found.UserID)
	assert.Equal(t, lumamock.CommunityTierID, found.TierID)
	assert.Equal(t, "approved", found.Status)
	assert.Len(t, found.Answers, 5)
	members, err := c.ListMembers(context.Background(), lumamock.CommunityTierID)
	require.NoError(t, err)
	assert.Len(t, members, 25, "the 24 seeded members and the new one")
}
