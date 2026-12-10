package lumamock

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Add Member to Tier, as Luma's OpenAPI spec describes the request and response. What Luma does with an
// email that already has a membership isn't documented; the mock's choices below are its own, made to
// exercise luma-service's handling, and are no evidence of Luma's behaviour:
//   - same tier: answers the existing membership, unchanged;
//   - another tier: refuses with 400, leaving the membership as it is;
//   - a contact without a membership: gives them one.

var emailPattern = regexp.MustCompile(`^(?:[A-Za-z0-9_'+\-]+\.)*[A-Za-z0-9_'+\-]*[A-Za-z0-9_+-]@(?:[A-Za-z0-9][A-Za-z0-9\-]*\.)+[A-Za-z]{2,}$`)

type wireAddAnswer struct {
	QuestionID   string          `json:"question_id"`
	Label        string          `json:"label"`
	QuestionType string          `json:"question_type"`
	Value        json.RawMessage `json:"value"`
	Multiple     *bool           `json:"multiple"`
}

func (m *Mock) addMember(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email               string          `json:"email"`
		MembershipTierID    string          `json:"membership_tier_id"`
		RegistrationAnswers []wireAddAnswer `json:"registration_answers"`
		SkipPayment         *bool           `json:"skip_payment"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "invalid body: " + err.Error()})
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.addCalls++
	if !emailPattern.MatchString(body.Email) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "invalid email"})
		return
	}
	i := slices.IndexFunc(m.tiers, func(t tier) bool { return t.id == body.MembershipTierID })
	if i < 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "membership tier not found"})
		return
	}
	t := m.tiers[i]
	answers, msg := checkAnswers(t, body.RegistrationAnswers)
	if msg != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": msg})
		return
	}

	status := "approved"
	if t.requireApproval {
		status = "pending"
	}
	ci := slices.IndexFunc(m.contacts, func(c contact) bool { return strings.EqualFold(c.email, body.Email) })
	switch {
	case ci >= 0 && m.contacts[ci].tierID == t.id:
		status = m.contacts[ci].status
	case ci >= 0 && m.contacts[ci].tierID != "":
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "already a member of another tier (mock)"})
		return
	case ci >= 0:
		m.contacts[ci].tierID, m.contacts[ci].status, m.contacts[ci].answers = t.id, status, answers
	default:
		m.added++
		m.contacts = append(m.contacts, contact{
			id: fmt.Sprintf("cont-mock-new-%02d", m.added), userID: fmt.Sprintf("usr-mock-new-%02d", m.added),
			email: strings.ToLower(body.Email), createdAt: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC),
			status: status, tierID: t.id, answers: answers,
		})
		ci = len(m.contacts) - 1
	}
	if m.afterAdd != 0 {
		st := m.afterAdd
		m.afterAdd = 0
		writeJSON(w, st, map[string]string{"message": "simulated failure after the add"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"membership_id": "mem-" + m.contacts[ci].id, "status": status})
}

// checkAnswers holds a request's answers to the tier's questions, in Luma's write format: a string for
// single choice and text, a list with "multiple": true for multiple choice. It returns them in the read
// format, or a message for the 400.
func checkAnswers(t tier, in []wireAddAnswer) ([]answer, string) {
	seen := map[string]bool{}
	var out []answer
	for _, a := range in {
		qi := slices.IndexFunc(t.questions, func(q question) bool { return q.id == a.QuestionID })
		if qi < 0 || seen[a.QuestionID] {
			return nil, "unknown or repeated question " + a.QuestionID
		}
		seen[a.QuestionID] = true
		q := t.questions[qi]
		if a.Label != q.label || a.QuestionType != q.kind {
			return nil, "label or question_type doesn't match question " + q.id
		}
		multiple := a.Multiple != nil && *a.Multiple
		if multiple != (q.kind == "select" && q.multiple) {
			return nil, "multiple doesn't match question " + q.id
		}
		if multiple {
			var vs []string
			if json.Unmarshal(a.Value, &vs) != nil || len(vs) == 0 {
				return nil, "a list of options is required for question " + q.id
			}
			for _, v := range vs {
				if !slices.Contains(q.options, v) {
					return nil, "not an option of question " + q.id
				}
			}
			out = append(out, answer{q.id, q.label, q.kind, vs})
			continue
		}
		var v string
		if json.Unmarshal(a.Value, &v) != nil || v == "" {
			return nil, "a string is required for question " + q.id
		}
		if q.kind == "select" && !slices.Contains(q.options, v) {
			return nil, "not an option of question " + q.id
		}
		out = append(out, answer{q.id, q.label, q.kind, v})
	}
	for _, q := range t.questions {
		if q.required && !seen[q.id] {
			return nil, "question " + q.id + " is required"
		}
	}
	return out, ""
}

// FailAfterNextAdd makes the next members/add do the add, then answer status, so the caller can't tell
// whether it worked.
func (m *Mock) FailAfterNextAdd(status int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.afterAdd = status
}

// AddCalls is how many members/add requests reached the mock.
func (m *Mock) AddCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.addCalls
}

// AddContact adds a synthetic contact for a test scenario: tierID "" for no membership, hidden to leave
// them out of contacts/list (as Luma does with some unsubscribed people). Use example.com emails.
func (m *Mock) AddContact(email, tierID, status string, hidden bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.added++
	m.contacts = append(m.contacts, contact{
		id: fmt.Sprintf("cont-mock-new-%02d", m.added), userID: fmt.Sprintf("usr-mock-new-%02d", m.added),
		email: email, createdAt: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC), status: status, tierID: tierID, hidden: hidden,
	})
}

// Membership is a contact's tier and status as the mock holds them, hidden or not (tests only).
func (m *Mock) Membership(email string) (tierID, status string, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.contacts {
		if strings.EqualFold(c.email, email) {
			return c.tierID, c.status, true
		}
	}
	return "", "", false
}
