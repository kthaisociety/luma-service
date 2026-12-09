package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kthaisociety/luma-service/internal/luma"
	"github.com/kthaisociety/luma-service/internal/lumamock"
)

// mockRouter is the whole service in mock mode, as cmd/api wires it.
func mockRouter(writes bool) *gin.Engine {
	gin.SetMode(gin.TestMode)
	c := luma.NewWithTransport(lumamock.APIKey, "http://luma-mock.invalid", lumamock.New().Transport())
	return NewRouter(Deps{Luma: c, Tags: c, PingDB: func(context.Context) error { return nil }, ServiceSecret: "s3cret",
		WriteSecret: writeSecret, TagWritesEnabled: writes, CommunityTierID: lumamock.CommunityTierID})
}

func TestMockModeServesTheSyntheticCommunity(t *testing.T) {
	r := mockRouter(false)

	w := get(r, "/v1/community/members", "s3cret")

	require.Equal(t, http.StatusOK, w.Code)
	var body struct {
		TierID  string `json:"tier_id"`
		Members []luma.Member
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, lumamock.CommunityTierID, body.TierID)
	assert.Len(t, body.Members, 24)
	assert.Equal(t, http.StatusOK, get(r, "/v1/tiers", "s3cret").Code)
	assert.Equal(t, http.StatusOK, get(r, "/v1/contact-tags", "s3cret").Code)
	assert.Equal(t, http.StatusUnauthorized, get(r, "/v1/community/members", "").Code, "the service secret still applies")
}

func TestMockModeWritesChangeWhatIsReadNext(t *testing.T) {
	r := mockRouter(true)

	w := post(r, "/v1/contact-tags/apply", `{"tag_id":"tag-mock-01","user_ids":["usr-mock-21"]}`, bothSecrets)
	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"changed":1,"skipped":0}`, w.Body.String())

	var body struct{ Members []luma.Member }
	require.NoError(t, json.Unmarshal(get(r, "/v1/community/members", "s3cret").Body.Bytes(), &body))
	var tags []string
	for _, m := range body.Members {
		if m.UserID == "usr-mock-21" {
			for _, t := range m.Tags {
				tags = append(tags, t.ID)
			}
		}
	}
	assert.Contains(t, tags, "tag-mock-01")
}

func TestMockModeKeepsTheWriteSafeguards(t *testing.T) {
	assert.Equal(t, http.StatusForbidden,
		post(mockRouter(false), "/v1/contact-tags/apply", `{"tag_id":"tag-mock-01","user_ids":["usr-mock-21"]}`, bothSecrets).Code,
		"the switch still applies")
	assert.Equal(t, http.StatusUnauthorized,
		post(mockRouter(true), "/v1/contact-tags/apply", `{"tag_id":"tag-mock-01","user_ids":["usr-mock-21"]}`, map[string]string{"X-Service-Secret": "s3cret"}).Code,
		"the write secret still applies")
}
