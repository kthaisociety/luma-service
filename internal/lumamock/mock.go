// Package lumamock is a stateful, in-process imitation of the parts of the Luma API this service uses,
// for staging without a real calendar (docs/adr/0004). It speaks Luma's wire format, so the real client,
// its pagination and retries, and every handler run unchanged against it. It's never served on a port:
// mock mode sends the client's requests straight to it (Transport), so they can't reach Luma.
package lumamock

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// APIKey is what mock mode sends as x-luma-api-key; the mock refuses anything else, like Luma does.
const APIKey = "mock-luma-api-key"

// Mock is the fake Luma calendar. Safe for concurrent use.
type Mock struct {
	mu       sync.Mutex
	contacts []contact
	tags     []tagDef
	tiers    []tier
	// fail, when set, answers the next requests with this status (tests: rate limits, outages).
	fail      int
	failCount int
	// pageSize caps a page, like Luma's own limit. Tests lower it to make the client page.
	pageSize int
	// afterAdd, when set, answers the next members/add with this status after doing the add, so the
	// caller can't tell whether it worked (tests: ambiguous outcomes).
	afterAdd int
	// addCalls counts members/add requests that reached the mock.
	addCalls int
	// added numbers contacts created by members/add.
	added int
}

// New is a mock holding the deterministic synthetic seed (seed.go).
func New() *Mock {
	m := &Mock{pageSize: 100}
	m.contacts, m.tags, m.tiers = seed()
	return m
}

// SetPageSize caps every page at n entries, so a test sees the client follow several pages.
func (m *Mock) SetPageSize(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pageSize = n
}

// FailNext makes the next n requests answer status, as Luma does when rate limiting (429) or down.
func (m *Mock) FailNext(status, n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fail, m.failCount = status, n
}

// Transport sends every request to the mock in process. Nothing goes over the network.
func (m *Mock) Transport() http.RoundTripper {
	return roundTripper{m}
}

type roundTripper struct{ m *Mock }

func (rt roundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	rt.m.ServeHTTP(w, r)
	resp := w.Result()
	resp.Request = r
	return resp, nil
}

// ServeHTTP answers Luma's endpoints. Unknown paths are 404, as in Luma.
func (m *Mock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("x-luma-api-key") != APIKey {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"message": "invalid API key"})
		return
	}
	m.mu.Lock()
	if m.failCount > 0 {
		m.failCount--
		status := m.fail
		m.mu.Unlock()
		if status == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "0")
		}
		writeJSON(w, status, map[string]string{"message": "simulated failure"})
		return
	}
	m.mu.Unlock()

	route := r.Method + " " + r.URL.Path
	switch route {
	case "GET /v1/calendars/get":
		writeJSON(w, http.StatusOK, map[string]string{
			"id": "cal-mock", "name": "KTH AI Society (staging mock)", "slug": "kthais-staging-mock", "url": "https://lu.ma/kthais-staging-mock",
		})
	case "GET /v1/calendars/events/list":
		m.writePage(w, r, []any{})
	case "GET /v1/memberships/tiers/list":
		m.mu.Lock()
		entries := make([]any, len(m.tiers))
		for i, t := range m.tiers {
			entries[i] = t.wire()
		}
		m.mu.Unlock()
		m.writePage(w, r, entries)
	case "GET /v1/calendars/contacts/list":
		m.listContacts(w, r)
	case "GET /v1/calendars/contact-tags/list":
		m.mu.Lock()
		entries := make([]any, len(m.tags))
		for i, t := range m.tags {
			entries[i] = map[string]string{"id": t.id, "name": t.name, "color": t.color}
		}
		m.mu.Unlock()
		m.writePage(w, r, entries)
	case "POST /v1/memberships/members/add":
		m.addMember(w, r)
	case "POST /v1/calendars/contact-tags/apply":
		m.changeTag(w, r, true)
	case "POST /v1/calendars/contact-tags/unapply":
		m.changeTag(w, r, false)
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "not found"})
	}
}

func (m *Mock) listContacts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	tier, status := q.Get("calendar_membership_tier_id"), q.Get("membership_status")
	search := strings.ToLower(q.Get("query"))
	m.mu.Lock()
	var entries []any
	for _, c := range m.contacts {
		if c.hidden {
			continue
		}
		if search != "" && !strings.Contains(strings.ToLower(c.email), search) && !strings.Contains(strings.ToLower(c.name), search) {
			continue
		}
		if tier != "" && c.tierID != tier {
			continue
		}
		if status != "" && c.status != status {
			continue
		}
		entries = append(entries, c.wire(m.tags))
	}
	m.mu.Unlock()
	m.writePage(w, r, entries)
}

// changeTag is Luma's apply/unapply: tag is an ID (or a name), user_ids are users; a user who isn't a
// calendar contact is skipped, and one who already has (or lacks) the tag is a no-op.
func (m *Mock) changeTag(w http.ResponseWriter, r *http.Request, apply bool) {
	var body struct {
		Tag     string   `json:"tag"`
		UserIDs []string `json:"user_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Tag == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "tag is required"})
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	tagID := ""
	for _, t := range m.tags {
		if t.id == body.Tag || t.name == body.Tag {
			tagID = t.id
		}
	}
	if tagID == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "tag not found"})
		return
	}
	changed, skipped := 0, 0
	for _, id := range body.UserIDs {
		i := slices.IndexFunc(m.contacts, func(c contact) bool { return c.userID == id })
		if i < 0 {
			skipped++
			continue
		}
		has := slices.Contains(m.contacts[i].tagIDs, tagID)
		switch {
		case apply && !has:
			m.contacts[i].tagIDs = append(m.contacts[i].tagIDs, tagID)
			changed++
		case !apply && has:
			m.contacts[i].tagIDs = slices.DeleteFunc(m.contacts[i].tagIDs, func(t string) bool { return t == tagID })
			changed++
		}
	}
	key := "removed_count"
	if apply {
		key = "applied_count"
	}
	writeJSON(w, http.StatusOK, map[string]int{key: changed, "skipped_count": skipped})
}

// writePage is Luma's cursor pagination: pagination_limit entries (capped) from the cursor, which is an
// offset here.
func (m *Mock) writePage(w http.ResponseWriter, r *http.Request, all []any) {
	m.mu.Lock()
	limitCap := m.pageSize
	m.mu.Unlock()
	limit, err := strconv.Atoi(r.URL.Query().Get("pagination_limit"))
	if err != nil || limit <= 0 {
		limit = 50
	}
	limit = min(limit, limitCap)
	start, _ := strconv.Atoi(r.URL.Query().Get("pagination_cursor"))
	start = min(max(start, 0), len(all))
	end := min(start+limit, len(all))
	page := map[string]any{"entries": append([]any{}, all[start:end]...), "has_more": end < len(all)}
	if end < len(all) {
		page["next_cursor"] = strconv.Itoa(end)
	}
	writeJSON(w, http.StatusOK, page)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
