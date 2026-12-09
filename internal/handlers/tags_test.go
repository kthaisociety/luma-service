package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kthaisociety/luma-service/internal/luma"
)

type fakeTags struct {
	calls []string
	err   error
}

func (f *fakeTags) ApplyTag(_ context.Context, tagID string, ids []string) (luma.TagChange, error) {
	f.calls = append(f.calls, fmt.Sprintf("apply %s %v", tagID, ids))
	return luma.TagChange{Changed: len(ids)}, f.err
}

func (f *fakeTags) UnapplyTag(_ context.Context, tagID string, ids []string) (luma.TagChange, error) {
	f.calls = append(f.calls, fmt.Sprintf("unapply %s %v", tagID, ids))
	return luma.TagChange{Changed: len(ids)}, f.err
}

const writeSecret = "w-secret"

func writeRouter(tags *fakeTags, enabled bool) *gin.Engine {
	gin.SetMode(gin.TestMode)
	return NewRouter(Deps{
		Luma: &fakeLuma{contactTags: []luma.ContactTag{{ID: "tag-1", Name: "Field: AI / Data"}}}, Tags: tags,
		PingDB: func(context.Context) error { return nil }, ServiceSecret: "s3cret", WriteSecret: writeSecret, TagWritesEnabled: enabled,
	})
}

func post(r http.Handler, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

var bothSecrets = map[string]string{"X-Service-Secret": "s3cret", "X-Service-Write-Secret": writeSecret}

func TestListContactTags(t *testing.T) {
	w := get(writeRouter(&fakeTags{}, false), "/v1/contact-tags", "s3cret")

	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"tags":[{"id":"tag-1","name":"Field: AI / Data"}]}`, w.Body.String())
	assert.Equal(t, http.StatusUnauthorized, get(writeRouter(&fakeTags{}, false), "/v1/contact-tags", "").Code)
}

func TestApplyAndUnapply(t *testing.T) {
	tags := &fakeTags{}
	r := writeRouter(tags, true)

	a := post(r, "/v1/contact-tags/apply", `{"tag_id":"tag-1","user_ids":["usr-a","usr-b","usr-a"]}`, bothSecrets)
	u := post(r, "/v1/contact-tags/unapply", `{"tag_id":"tag-2","user_ids":["usr-c"]}`, bothSecrets)

	require.Equal(t, http.StatusOK, a.Code)
	assert.JSONEq(t, `{"changed":2,"skipped":0}`, a.Body.String())
	require.Equal(t, http.StatusOK, u.Code)
	assert.Equal(t, []string{"apply tag-1 [usr-a usr-b]", "unapply tag-2 [usr-c]"}, tags.calls, "duplicates dropped")
}

func TestWritesNeedBothSecrets(t *testing.T) {
	for name, h := range map[string]map[string]string{
		"no secrets":         nil,
		"read secret only":   {"X-Service-Secret": "s3cret"},
		"write secret only":  {"X-Service-Write-Secret": writeSecret},
		"wrong write secret": {"X-Service-Secret": "s3cret", "X-Service-Write-Secret": "guess"},
		"read secret twice":  {"X-Service-Secret": "s3cret", "X-Service-Write-Secret": "s3cret"},
	} {
		t.Run(name, func(t *testing.T) {
			tags := &fakeTags{}
			w := post(writeRouter(tags, true), "/v1/contact-tags/apply", `{"tag_id":"tag-1","user_ids":["usr-a"]}`, h)
			assert.Equal(t, http.StatusUnauthorized, w.Code)
			assert.Empty(t, tags.calls)
		})
	}
}

func TestEmptyWriteSecretRefusesEveryWrite(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tags := &fakeTags{}
	r := NewRouter(Deps{Luma: &fakeLuma{}, Tags: tags, PingDB: func(context.Context) error { return nil }, ServiceSecret: "s3cret", TagWritesEnabled: true})

	w := post(r, "/v1/contact-tags/apply", `{"tag_id":"tag-1","user_ids":["usr-a"]}`, map[string]string{"X-Service-Secret": "s3cret", "X-Service-Write-Secret": ""})

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Empty(t, tags.calls)
}

func TestWritesDisabledByTheSwitch(t *testing.T) {
	tags := &fakeTags{}
	r := writeRouter(tags, false)

	for _, path := range []string{"/v1/contact-tags/apply", "/v1/contact-tags/unapply"} {
		w := post(r, path, `{"tag_id":"tag-1","user_ids":["usr-a"]}`, bothSecrets)
		assert.Equal(t, http.StatusForbidden, w.Code, path)
		assert.Contains(t, w.Body.String(), "disabled")
	}
	assert.Empty(t, tags.calls, "nothing reaches Luma")
	assert.Equal(t, http.StatusOK, get(r, "/v1/contact-tags", "s3cret").Code, "reads still work")
}

func TestBadWriteRequestsNeverReachLuma(t *testing.T) {
	ids := make([]string, 101)
	for i := range ids {
		ids[i] = fmt.Sprintf(`"usr-%d"`, i)
	}
	for name, body := range map[string]string{
		"not JSON":      `tag-1`,
		"no tag":        `{"user_ids":["usr-a"]}`,
		"no users":      `{"tag_id":"tag-1","user_ids":[]}`,
		"empty user id": `{"tag_id":"tag-1","user_ids":["usr-a",""]}`,
		"too many":      `{"tag_id":"tag-1","user_ids":[` + strings.Join(ids, ",") + `]}`,
		"huge id":       `{"tag_id":"` + strings.Repeat("x", 200) + `","user_ids":["usr-a"]}`,
		"tag by name":   `{"tag":"Field: AI / Data","user_ids":["usr-a"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			tags := &fakeTags{}
			w := post(writeRouter(tags, true), "/v1/contact-tags/apply", body, bothSecrets)
			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.Empty(t, tags.calls)
		})
	}
}

func TestWriteFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		code int
		body string
	}{
		"rate limited": {fmt.Errorf("%w: after 4 attempts", luma.ErrRateLimited), http.StatusServiceUnavailable, "rate limited"},
		"luma error":   {&luma.APIError{Status: 500, Body: "usr-a internal detail"}, http.StatusBadGateway, "luma request failed"},
		"timeout":      {context.DeadlineExceeded, http.StatusBadGateway, "luma request failed"},
		"other":        {errors.New("boom"), http.StatusBadGateway, "luma request failed"},
	} {
		t.Run(name, func(t *testing.T) {
			w := post(writeRouter(&fakeTags{err: tc.err}, true), "/v1/contact-tags/apply", `{"tag_id":"tag-1","user_ids":["usr-a"]}`, bothSecrets)
			assert.Equal(t, tc.code, w.Code)
			assert.Contains(t, w.Body.String(), tc.body)
			assert.NotContains(t, w.Body.String(), "internal detail")
		})
	}
}
