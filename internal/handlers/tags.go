package handlers

import (
	"context"
	"crypto/subtle"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/kthaisociety/luma-service/internal/luma"
)

// Which tag goes on whom is the caller's decision (growth-portal's taxonomy), not this service's
// (docs/adr/0003).

func listContactTags(l LumaReader) gin.HandlerFunc {
	return func(c *gin.Context) {
		tags, err := l.ListContactTags(c.Request.Context())
		if err != nil {
			lumaError(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"tags": tags})
	}
}

// requireWriteSecret: an empty configured secret rejects every write, never "no secret required".
func requireWriteSecret(secret string) gin.HandlerFunc {
	return func(c *gin.Context) {
		provided := c.GetHeader("X-Service-Write-Secret")
		if secret == "" || provided == "" || subtle.ConstantTimeCompare([]byte(provided), []byte(secret)) != 1 {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
			return
		}
		c.Next()
	}
}

func requireWritesEnabled(enabled bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !enabled {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "tag writes are disabled"})
			return
		}
		c.Next()
	}
}

type tagChangeRequest struct {
	TagID   string   `json:"tag_id"`
	UserIDs []string `json:"user_ids"`
}

const maxIDLength = 128

// changeTag validates the whole request before Luma is called.
func changeTag(do func(ctx context.Context, tagID string, userIDs []string) (luma.TagChange, error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
		var req tagChangeRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "body must be JSON {tag_id, user_ids}"})
			return
		}
		if req.TagID == "" || len(req.TagID) > maxIDLength {
			c.JSON(http.StatusBadRequest, gin.H{"error": "tag_id is required"})
			return
		}
		seen := make(map[string]bool, len(req.UserIDs))
		ids := make([]string, 0, len(req.UserIDs))
		for _, id := range req.UserIDs {
			if id == "" || len(id) > maxIDLength {
				c.JSON(http.StatusBadRequest, gin.H{"error": "user_ids must be non-empty IDs"})
				return
			}
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 || len(ids) > luma.MaxTagBatch {
			c.JSON(http.StatusBadRequest, gin.H{"error": "user_ids must have 1 to 100 IDs"})
			return
		}
		change, err := do(c.Request.Context(), req.TagID, ids)
		if err != nil {
			lumaError(c, err)
			return
		}
		c.JSON(http.StatusOK, change)
	}
}
