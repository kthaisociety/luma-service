// Package subscription registers newsletter subscribers in the Community tier (docs/adr/0006). It checks
// a request against the tier's own questions as Luma has them, then adds the membership once, behind a
// per-email lock, and reports only what Luma confirms.
package subscription

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/kthaisociety/luma-service/internal/luma"
)

// Request is the website backend's body. Unknown fields, including any tier ID, are refused when it's
// decoded: the tier is always LUMA_COMMUNITY_TIER_ID.
type Request struct {
	FirstName         string   `json:"first_name"`
	LastName          string   `json:"last_name"`
	Email             string   `json:"email"`
	NewsletterConsent *bool    `json:"newsletter_consent"`
	Answers           []Answer `json:"answers"`
}

// Answer is a list of strings, as everywhere in this service (docs/adr/0001).
type Answer struct {
	QuestionID string   `json:"question_id"`
	Values     []string `json:"values"`
}

const (
	maxNameRunes   = 100
	maxEmailLength = 254
	maxTextRunes   = 1000
	maxAnswers     = 50
	maxValues      = 100
)

// emailPattern is Luma's own pattern for Add Member to Tier's email (its OpenAPI spec), so nothing this
// service accepts is refused by Luma for its shape.
var emailPattern = regexp.MustCompile(`^(?:[A-Za-z0-9_'+\-]+\.)*[A-Za-z0-9_'+\-]*[A-Za-z0-9_+-]@(?:[A-Za-z0-9][A-Za-z0-9\-]*\.)+[A-Za-z]{2,}$`)

// RequestError is a 400: the request itself is wrong, whatever the tier asks.
type RequestError struct{ Message string }

func (e *RequestError) Error() string { return e.Message }

// AnswerError is a 422: an answer doesn't fit the tier's questions.
type AnswerError struct {
	Message    string
	QuestionID string
}

func (e *AnswerError) Error() string { return e.Message }

// SchemaError means the tier can't be registered into safely (missing, paid, or with a required
// question this service can't answer). Nothing is written.
type SchemaError struct{ Reason string }

func (e *SchemaError) Error() string { return "community tier unusable: " + e.Reason }

// Checked is a valid request: the normalized email and the answers ready for Luma, in the tier's
// question order. Names are checked but not sent: Luma's Add Member to Tier takes none.
type Checked struct {
	Email   string
	Answers []luma.MembershipAnswer
}

// NormalizeEmail trims and lowercases: Luma matches emails without case.
func NormalizeEmail(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

// CheckRequest validates everything that doesn't depend on the tier.
func CheckRequest(r Request) (string, error) {
	for _, n := range []struct{ field, value string }{{"first_name", r.FirstName}, {"last_name", r.LastName}} {
		v := strings.TrimSpace(n.value)
		if v == "" || utf8.RuneCountInString(v) > maxNameRunes || hasControl(v) {
			return "", &RequestError{fmt.Sprintf("%s is required: 1 to %d characters", n.field, maxNameRunes)}
		}
	}
	email := NormalizeEmail(r.Email)
	if len(email) > maxEmailLength || !emailPattern.MatchString(email) {
		return "", &RequestError{"email must be a valid email address"}
	}
	if r.NewsletterConsent == nil || !*r.NewsletterConsent {
		return "", &RequestError{"newsletter_consent must be true"}
	}
	if len(r.Answers) > maxAnswers {
		return "", &RequestError{fmt.Sprintf("at most %d answers", maxAnswers)}
	}
	return email, nil
}

// CheckTier refuses a tier this service mustn't register into on its own: a paid one (Add Member to
// Tier would need skip_payment, which this service never sends) or one whose access Luma didn't say.
func CheckTier(t luma.Tier) error {
	if t.AccessType != "free" {
		return &SchemaError{fmt.Sprintf("access type %q, not free", t.AccessType)}
	}
	for _, q := range t.Questions {
		if q.Required && !supported(q) {
			return &SchemaError{fmt.Sprintf("required question %s has unsupported type %q", q.ID, q.Type)}
		}
	}
	return nil
}

func supported(q luma.Question) bool { return q.Type == "select" || luma.StringAnswerTypes[q.Type] }

// CheckAnswers validates answers against the tier's questions exactly: every required question
// answered, every value one of the options, nothing mapped or trimmed into another value.
func CheckAnswers(t luma.Tier, answers []Answer) ([]luma.MembershipAnswer, error) {
	byID := map[string]Answer{}
	for _, a := range answers {
		if _, dup := byID[a.QuestionID]; dup {
			return nil, &AnswerError{"question answered twice", a.QuestionID}
		}
		if !slices.ContainsFunc(t.Questions, func(q luma.Question) bool { return q.ID == a.QuestionID }) {
			return nil, &AnswerError{"unknown question", a.QuestionID}
		}
		byID[a.QuestionID] = a
	}
	var out []luma.MembershipAnswer
	for _, q := range t.Questions {
		a, answered := byID[q.ID]
		if !answered {
			if q.Required {
				return nil, &AnswerError{fmt.Sprintf("%q is required", q.Label), q.ID}
			}
			continue
		}
		values, err := checkValues(q, a.Values)
		if err != nil {
			return nil, err
		}
		out = append(out, luma.MembershipAnswer{QuestionID: q.ID, Label: q.Label, Type: q.Type, Multiple: q.Multiple, Values: values})
	}
	return out, nil
}

func checkValues(q luma.Question, values []string) ([]string, error) {
	invalid := func(why string) error {
		return &AnswerError{fmt.Sprintf("invalid answer to %q: %s", q.Label, why), q.ID}
	}
	if !supported(q) {
		return nil, invalid(fmt.Sprintf("questions of type %q can't be answered here", q.Type))
	}
	if len(values) == 0 {
		return nil, invalid("no value")
	}
	if len(values) > maxValues {
		return nil, invalid("too many values")
	}
	seen := map[string]bool{}
	for _, v := range values {
		if strings.TrimSpace(v) == "" {
			return nil, invalid("empty value")
		}
		if seen[v] {
			return nil, invalid("duplicate value")
		}
		seen[v] = true
	}
	if q.Type != "select" {
		if len(values) != 1 {
			return nil, invalid("exactly one value")
		}
		if utf8.RuneCountInString(values[0]) > maxTextRunes || hasControl(strings.ReplaceAll(values[0], "\n", "")) {
			return nil, invalid(fmt.Sprintf("at most %d characters", maxTextRunes))
		}
		return values, nil
	}
	if !q.Multiple && len(values) != 1 {
		return nil, invalid("choose exactly one option")
	}
	for _, v := range values {
		if !slices.Contains(q.Options, v) {
			return nil, invalid("not one of the options")
		}
	}
	return values, nil
}

func hasControl(s string) bool { return strings.ContainsFunc(s, unicode.IsControl) }
