package lumamock

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
)

// communityQuestionsJSON is the production Community tier's questionnaire as Luma configures it: question
// IDs, labels, settings and every option, in Luma's order. Only the questions, never any member. Replace
// the file to follow a change in Luma; seed.go stays as it is.
//
//go:embed data/community-tier-questions.json
var communityQuestionsJSON []byte

type fixtureQuestion struct {
	ID       string   `json:"id"`
	Label    string   `json:"label"`
	Type     string   `json:"type"`
	Required bool     `json:"required"`
	Multiple bool     `json:"multiple"`
	Options  []string `json:"options"`
}

// communityQuestions reads the fixture, and refuses one that doesn't fit what the seed and Orbit's
// tagging rely on: the five question IDs, each a select with distinct, non-empty options.
func communityQuestions() ([]question, error) {
	var f struct {
		Name      string            `json:"name"`
		Questions []fixtureQuestion `json:"questions"`
	}
	if err := json.Unmarshal(communityQuestionsJSON, &f); err != nil {
		return nil, fmt.Errorf("community questions fixture: %w", err)
	}
	if f.Name != "Community" {
		return nil, fmt.Errorf("community questions fixture: tier %q, want Community", f.Name)
	}
	want := []string{qGender, qUniversity, qGraduation, qProgramme, qInterests}
	var ids []string
	qs := make([]question, 0, len(f.Questions))
	for _, q := range f.Questions {
		ids = append(ids, q.ID)
		if q.Type != "select" || len(q.Options) == 0 {
			return nil, fmt.Errorf("community questions fixture: %s must be a select with options", q.ID)
		}
		for i, o := range q.Options {
			if o == "" || slices.Contains(q.Options[:i], o) {
				return nil, fmt.Errorf("community questions fixture: %s has an empty or repeated option", q.ID)
			}
		}
		qs = append(qs, question{id: q.ID, label: q.Label, kind: q.Type, options: q.Options, multiple: q.Multiple, required: q.Required})
	}
	if !slices.Equal(ids, want) {
		return nil, fmt.Errorf("community questions fixture: question IDs %v, want %v", ids, want)
	}
	return qs, nil
}

// optionsOf is a question's options in the fixture.
func optionsOf(qs []question, id string) []string {
	for _, q := range qs {
		if q.id == id {
			return q.options
		}
	}
	panic("lumamock: no question " + id)
}
