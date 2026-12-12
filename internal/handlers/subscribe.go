package handlers

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/kthaisociety/luma-service/internal/luma"
	"github.com/kthaisociety/luma-service/internal/subscription"
)

// Community subscriptions (docs/adr/0006): the website backend registers newsletter subscribers in the
// Community tier. The route has its own secret and switch and doesn't sit under the read secret's group,
// so neither credential opens the other's routes.

// Subscriber is what the handler needs. *subscription.Service implements it.
type Subscriber interface {
	Register(ctx context.Context, r subscription.Request) (subscription.Result, error)
}

const maxSubscribeBody = 16 << 10

func subscribeError(c *gin.Context, status int, code, message string) {
	body := gin.H{"error": code}
	if message != "" {
		body["message"] = message
	}
	c.AbortWithStatusJSON(status, body)
}

// requireSubscribeSecret: only X-Service-Subscribe-Secret counts, and an empty configured secret
// refuses every request.
func requireSubscribeSecret(secret string) gin.HandlerFunc {
	return func(c *gin.Context) {
		provided := c.GetHeader("X-Service-Subscribe-Secret")
		if secret == "" || provided == "" || subtle.ConstantTimeCompare([]byte(provided), []byte(secret)) != 1 {
			subscribeError(c, http.StatusUnauthorized, "unauthorized", "")
			return
		}
		c.Next()
	}
}

func requireSubscriptionsEnabled(enabled bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !enabled {
			subscribeError(c, http.StatusForbidden, "subscriptions_disabled", "community subscriptions are switched off")
			return
		}
		c.Next()
	}
}

// decodeStrict refuses malformed JSON, unknown fields (a tier ID among them), trailing data and oversized
// bodies.
func decodeStrict(c *gin.Context, out any) bool {
	if ct := c.ContentType(); ct != "application/json" {
		subscribeError(c, http.StatusBadRequest, "invalid_request", "Content-Type must be application/json")
		return false
	}
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxSubscribeBody))
	if err != nil {
		subscribeError(c, http.StatusBadRequest, "invalid_request", "body too large")
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil || dec.More() {
		subscribeError(c, http.StatusBadRequest, "invalid_request", "body must be one JSON object with only the documented fields")
		return false
	}
	return true
}

func subscribe(s Subscriber) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req subscription.Request
		if !decodeStrict(c, &req) {
			return
		}
		res, err := s.Register(c.Request.Context(), req)
		if err != nil {
			registerError(c, err)
			return
		}
		status := http.StatusOK
		if res.Status == subscription.Pending || res.Status == subscription.Unconfirmed {
			status = http.StatusAccepted
		}
		body := gin.H{"status": res.Status, "answers_saved": res.AnswersSaved}
		if res.MembershipStatus != "" {
			body["membership_status"] = res.MembershipStatus
		}
		c.JSON(status, body)
	}
}

// registerError never returns Luma's body or the member's data. The cause goes to the log; the errors
// below carry no email, names or answers.
func registerError(c *gin.Context, err error) {
	var reqErr *subscription.RequestError
	var ansErr *subscription.AnswerError
	var schemaErr *subscription.SchemaError
	var conflict *subscription.ConflictError
	var limited *luma.RateLimitedError
	switch {
	case errors.As(err, &reqErr):
		subscribeError(c, http.StatusBadRequest, "invalid_request", reqErr.Message)
	case errors.As(err, &ansErr):
		c.AbortWithStatusJSON(http.StatusUnprocessableEntity, gin.H{"error": "invalid_answers", "message": ansErr.Message, "question_id": ansErr.QuestionID})
	case errors.As(err, &conflict):
		_ = c.Error(err)
		subscribeError(c, http.StatusConflict, "membership_conflict", conflict.Reason)
	case errors.As(err, &schemaErr):
		_ = c.Error(err)
		c.Header("Retry-After", "300")
		subscribeError(c, http.StatusServiceUnavailable, "temporarily_unavailable", "the Community tier can't take registrations right now")
	case errors.Is(err, subscription.ErrBusy):
		c.Header("Retry-After", "10")
		subscribeError(c, http.StatusServiceUnavailable, "temporarily_unavailable", "another registration for this email is in progress")
	case errors.As(err, &limited):
		_ = c.Error(err)
		c.Header("Retry-After", retryAfter(limited.RetryAfter))
		subscribeError(c, http.StatusServiceUnavailable, "temporarily_unavailable", "Luma is rate limiting")
	case errors.Is(err, luma.ErrRateLimited):
		_ = c.Error(err)
		c.Header("Retry-After", "60")
		subscribeError(c, http.StatusServiceUnavailable, "temporarily_unavailable", "Luma is rate limiting")
	case errors.Is(err, luma.ErrOutcomeUnknown):
		// No Retry-After: repeating could add a second time, because the check before an add can't see
		// every contact (docs/adr/0006). A person resolves it in Luma.
		_ = c.Error(err)
		c.AbortWithStatusJSON(http.StatusBadGateway, gin.H{"error": "outcome_unknown",
			"message": "Luma may or may not have registered the member; don't retry automatically, check in Luma",
			"retry":   "manual"})
	default:
		_ = c.Error(err)
		subscribeError(c, http.StatusBadGateway, "luma_request_failed", "")
	}
}

// retryAfter passes Luma's Retry-After on only when it's a plain number of seconds.
func retryAfter(v string) string {
	if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 0 && n <= 3600 {
		return strconv.Itoa(n)
	}
	return "60"
}
