package subscription

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kthaisociety/luma-service/internal/luma"
)

// A tier shaped like the real Community tier, with made-up options: the schema comes from Luma, never
// from this code.
func communityTier() luma.Tier {
	return luma.Tier{ID: "tier-community", Name: "Community", AccessType: "free", Questions: []luma.Question{
		{ID: "9wix9hco", Label: "Gender", Type: "select", Required: true, Options: []string{"Female", "Male", "Other"}},
		{ID: "gnkczeuz", Label: "Areas of interest", Type: "select", Required: true, Multiple: true, Options: []string{"Machine Learning", "Robotics", "Cybersecurity & AI Safety Engineering"}},
		{ID: "3sktiffj", Label: "Expected graduation year", Type: "select", Required: true, Options: []string{"2027", "2028"}},
		{ID: "txt", Label: "Anything else?", Type: "text", Options: []string{}},
	}}
}

func validAnswers() []Answer {
	return []Answer{
		{QuestionID: "gnkczeuz", Values: []string{"Machine Learning", "Cybersecurity & AI Safety Engineering"}},
		{QuestionID: "9wix9hco", Values: []string{"Female"}},
		{QuestionID: "3sktiffj", Values: []string{"2028"}},
	}
}

func yes() *bool { b := true; return &b }

func validRequest() Request {
	return Request{FirstName: "Jane", LastName: "Doe", Email: "  Jane.Doe@Example.com ", NewsletterConsent: yes(), Answers: validAnswers()}
}

func TestCheckRequestNormalizesTheEmail(t *testing.T) {
	email, err := CheckRequest(validRequest())
	require.NoError(t, err)
	assert.Equal(t, "jane.doe@example.com", email)
}

func TestCheckRequestRefuses(t *testing.T) {
	no := false
	for name, mutate := range map[string]func(*Request){
		"no first name":     func(r *Request) { r.FirstName = "  " },
		"no last name":      func(r *Request) { r.LastName = "" },
		"long name":         func(r *Request) { r.FirstName = strings.Repeat("a", 101) },
		"control in name":   func(r *Request) { r.LastName = "Doe\x00" },
		"invalid email":     func(r *Request) { r.Email = "jane@" },
		"email with spaces": func(r *Request) { r.Email = "jane doe@example.com" },
		"long email":        func(r *Request) { r.Email = strings.Repeat("a", 250) + "@example.com" },
		"consent missing":   func(r *Request) { r.NewsletterConsent = nil },
		"consent false":     func(r *Request) { r.NewsletterConsent = &no },
		"too many answers":  func(r *Request) { r.Answers = make([]Answer, 51) },
	} {
		r := validRequest()
		mutate(&r)
		_, err := CheckRequest(r)
		var reqErr *RequestError
		assert.ErrorAs(t, err, &reqErr, name)
	}
}

func TestCheckAnswersInTheTiersOrder(t *testing.T) {
	got, err := CheckAnswers(communityTier(), validAnswers())

	require.NoError(t, err)
	assert.Equal(t, []luma.MembershipAnswer{
		{QuestionID: "9wix9hco", Label: "Gender", Type: "select", Values: []string{"Female"}},
		{QuestionID: "gnkczeuz", Label: "Areas of interest", Type: "select", Multiple: true, Values: []string{"Machine Learning", "Cybersecurity & AI Safety Engineering"}},
		{QuestionID: "3sktiffj", Label: "Expected graduation year", Type: "select", Values: []string{"2028"}},
	}, got, "the optional text question is left out when unanswered")
}

func TestCheckAnswersRefuses(t *testing.T) {
	with := func(id string, values ...string) []Answer {
		out := []Answer{}
		for _, a := range validAnswers() {
			if a.QuestionID != id {
				out = append(out, a)
			}
		}
		return append(out, Answer{QuestionID: id, Values: values})
	}
	for name, tc := range map[string]struct {
		answers []Answer
		id      string
	}{
		"unknown question":      {append(validAnswers(), Answer{QuestionID: "nope", Values: []string{"x"}}), "nope"},
		"duplicate question":    {append(validAnswers(), Answer{QuestionID: "9wix9hco", Values: []string{"Male"}}), "9wix9hco"},
		"missing required":      {validAnswers()[:2], "3sktiffj"},
		"invalid option":        {with("3sktiffj", "2099"), "3sktiffj"},
		"option not trimmed":    {with("3sktiffj", " 2028"), "3sktiffj"},
		"option wrong case":     {with("9wix9hco", "female"), "9wix9hco"},
		"two for single choice": {with("9wix9hco", "Female", "Male"), "9wix9hco"},
		"no values":             {with("gnkczeuz"), "gnkczeuz"},
		"empty value":           {with("gnkczeuz", "Robotics", " "), "gnkczeuz"},
		"duplicate value":       {with("gnkczeuz", "Robotics", "Robotics"), "gnkczeuz"},
		"two text values":       {with("txt", "a", "b"), "txt"},
		"long text":             {with("txt", strings.Repeat("a", 1001)), "txt"},
	} {
		_, err := CheckAnswers(communityTier(), tc.answers)
		var ansErr *AnswerError
		if assert.ErrorAs(t, err, &ansErr, name) {
			assert.Equal(t, tc.id, ansErr.QuestionID, name)
		}
	}
}

func TestAnswersToUnsupportedQuestionsAreRefused(t *testing.T) {
	tier := communityTier()
	tier.Questions = append(tier.Questions, luma.Question{ID: "agree", Label: "Code of conduct", Type: "agree-check"})

	_, err := CheckAnswers(tier, append(validAnswers(), Answer{QuestionID: "agree", Values: []string{"true"}}))
	var ansErr *AnswerError
	require.ErrorAs(t, err, &ansErr)
	assert.Equal(t, "agree", ansErr.QuestionID)

	_, err = CheckAnswers(tier, validAnswers())
	assert.NoError(t, err, "an optional unsupported question can stay unanswered")
}

func TestCheckTierFailsClosed(t *testing.T) {
	assert.NoError(t, CheckTier(communityTier()))

	paid := communityTier()
	paid.AccessType = "payment-once"
	unknown := communityTier()
	unknown.AccessType = ""
	required := communityTier()
	required.Questions = append(required.Questions, luma.Question{ID: "terms", Type: "terms", Required: true})
	for name, tier := range map[string]luma.Tier{"paid": paid, "no access info": unknown, "required unsupported": required} {
		var schemaErr *SchemaError
		assert.ErrorAs(t, CheckTier(tier), &schemaErr, name)
	}
}
