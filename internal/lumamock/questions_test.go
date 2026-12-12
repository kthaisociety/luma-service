package lumamock_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kthaisociety/luma-service/internal/luma"
	"github.com/kthaisociety/luma-service/internal/lumamock"
)

// fixture is data/community-tier-questions.json, read here on its own rather than through the mock.
func fixture(t *testing.T) []luma.Question {
	t.Helper()
	raw, err := os.ReadFile("data/community-tier-questions.json")
	require.NoError(t, err)
	var f struct {
		Name      string
		Questions []luma.Question
	}
	require.NoError(t, json.Unmarshal(raw, &f))
	require.Equal(t, "Community", f.Name)
	return f.Questions
}

func communityTier(t *testing.T, m *lumamock.Mock) luma.Tier {
	t.Helper()
	tiers, err := client(m).ListTiers(context.Background())
	require.NoError(t, err)
	i := slices.IndexFunc(tiers, func(tr luma.Tier) bool { return tr.ID == lumamock.CommunityTierID })
	require.GreaterOrEqual(t, i, 0)
	return tiers[i]
}

func TestTheCommunityTierIsTheProductionQuestionnaire(t *testing.T) {
	got := communityTier(t, lumamock.New())

	assert.Equal(t, fixture(t), got.Questions, "every question, setting and option, in Luma's order")

	// The settings Orbit's tagging and the subscription contract rely on.
	type settings struct {
		ID       string
		Required bool
		Multiple bool
	}
	var s []settings
	for _, q := range got.Questions {
		s = append(s, settings{q.ID, q.Required, q.Multiple})
		assert.Equal(t, "select", q.Type, q.ID)
	}
	assert.Equal(t, []settings{{"9wix9hco", true, false}, {"2ariqd6m", true, true}, {"3sktiffj", true, false},
		{"imcjrjsp", true, false}, {"gnkczeuz", true, true}}, s)

	programme := got.Questions[3]
	require.Equal(t, "Programme", programme.Label)
	assert.Len(t, programme.Options, 245)
	assert.Equal(t, "Aircraft Operations Engineer Programme", programme.Options[0], "Luma's order, not sorted")
	assert.Contains(t, programme.Options, "Degree Programme in Computer Engineering – Systems Development and Digital Infrastructure",
		"exact strings, en dash included")
	university := got.Questions[1]
	assert.Len(t, university.Options, 12)
	assert.Equal(t, "Södertörn University", university.Options[4])
}

// The seeded members answered with the old sample of programmes; every one of those is still an option.
func TestSeededAnswersAreStillOptions(t *testing.T) {
	q := communityTier(t, lumamock.New()).Questions
	for _, p := range []string{
		"Degree Programme in Computer Science and Engineering", "Master's Programme, Machine Learning",
		"Degree Programme in Industrial Engineering and Management", "Bachelor's Programme in Medical Informatics",
		"Degree Programme in Electrical Engineering", "Master's Programme, Systems, Control and Robotics",
		"Bachelor's Programme in Information and Communication Technology", "Degree Programme in Civil Engineering",
	} {
		assert.Contains(t, q[3].Options, p)
	}
}

func TestEveryQuestionnaireOptionHasATag(t *testing.T) {
	m := lumamock.New()
	tags, err := client(m).ListContactTags(context.Background())
	require.NoError(t, err)
	defined := map[string]bool{}
	for _, tag := range tags {
		defined[tag.Name] = true
	}
	for _, q := range communityTier(t, m).Questions {
		prefix := map[string]string{"9wix9hco": "Gender: ", "2ariqd6m": "University: ", "gnkczeuz": "Interest: ", "3sktiffj": "Graduation: "}[q.ID]
		if prefix == "" {
			continue // programmes become Field: tags, all defined (TestEveryTagCarriedHasADefinition)
		}
		for _, o := range q.Options {
			if o == "Already Graduated" {
				o = "Alumni"
			}
			assert.True(t, defined[prefix+o], "%s%s", prefix, o)
		}
	}
}

// Tag IDs are positions: adding Södertörn University appended one definition and moved none.
func TestTagDefinitionIDsDoNotMove(t *testing.T) {
	tags, err := client(lumamock.New()).ListContactTags(context.Background())
	require.NoError(t, err)
	byID := map[string]string{}
	for _, tag := range tags {
		byID[tag.ID] = tag.Name
	}
	assert.Len(t, tags, 60)
	for id, name := range map[string]string{
		"tag-mock-01": "University: KTH Royal Institute of Technology", "tag-mock-11": "University: Yrkeshögskola",
		"tag-mock-12": "Graduation: 2026", "tag-mock-57": "Profile: Missing registration data",
		"tag-mock-58": "Event Submitter", "tag-mock-59": "VIP Speaker",
		"tag-mock-60": "University: Södertörn University",
	} {
		assert.Equal(t, name, byID[id], id)
	}
}

// members/add holds answers to the full questionnaire, exactly.
func TestMembersAddUsesTheFullQuestionnaire(t *testing.T) {
	answers := func(uni, prog string) string {
		return `{"question_id":"9wix9hco","label":"Gender","question_type":"select","value":"Other"},
		{"question_id":"2ariqd6m","label":"University","question_type":"select","value":["` + uni + `"],"multiple":true},
		{"question_id":"3sktiffj","label":"Expected graduation year","question_type":"select","value":"2030"},
		{"question_id":"imcjrjsp","label":"Programme","question_type":"select","value":"` + prog + `"},
		{"question_id":"gnkczeuz","label":"Areas of interest","question_type":"select","value":["Robotics & Autonomous Systems"],"multiple":true}`
	}
	body := func(email, a string) string {
		return `{"email":"` + email + `","membership_tier_id":"` + lumamock.CommunityTierID + `","registration_answers":[` + a + `]}`
	}
	m := lumamock.New()
	const prog = "Subject Teacher Education Programme in Technology, Years 7–9"

	status, resp := addRaw(t, m, body("new1@example.com", answers("Södertörn University", prog)))
	require.Equal(t, http.StatusOK, status, resp)

	for name, a := range map[string]string{
		"case folded":     answers("Södertörn University", strings.ToLower(prog)),
		"hyphen for dash": answers("Södertörn University", strings.ReplaceAll(prog, "–", "-")),
		"trailing space":  answers("Södertörn University ", prog),
		"decomposed ö":    answers("So\u0308derto\u0308rn University", prog),
		"not in the list": answers("Södertörn University", "Degree Programme in Underwater Basket Weaving"),
	} {
		status, _ := addRaw(t, m, body("new2@example.com", a))
		assert.Equal(t, http.StatusBadRequest, status, name)
	}
	_, _, ok := m.Membership("new2@example.com")
	assert.False(t, ok, "nothing refused was added")
}
