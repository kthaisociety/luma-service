// Package config reads every setting from the environment, once, at boot.
package config

import (
	"fmt"
	"os"
	"slices"
	"strings"
)

// Upstreams: the real Luma API, or the in-process mock for staging (internal/lumamock, docs/adr/0004).
const (
	UpstreamReal = "real"
	UpstreamMock = "mock"
)

// The mock's Community tier ID, duplicated here (not imported) so config has no dependency on the mock.
const mockCommunityTierID = "calmemtier-mock-community"

type Config struct {
	// AppEnv is local, staging or production; unset means production, where the mock is refused.
	AppEnv string
	// LumaUpstream is real (the default) or mock.
	LumaUpstream string

	// Host is the bind address. Empty binds all interfaces, which the container needs. Set it to
	// 127.0.0.1 for local dev: a dev machine with a public IP exposes anything bound to 0.0.0.0.
	Host string
	Port string

	// DatabaseURL is a Postgres connection string, e.g.
	// postgres://luma:luma@127.0.0.1:5434/luma?sslmode=disable.
	DatabaseURL string

	// ServiceSecret is the secret callers send as X-Service-Secret for every /v1 request.
	ServiceSecret string
	// WriteSecret is held only by callers allowed to change Luma; writes need both. Empty refuses every
	// write.
	WriteSecret string
	// TagWritesEnabled is off by default.
	TagWritesEnabled bool
	// SubscribeSecret is held only by the website backend, sent as X-Service-Subscribe-Secret, and
	// authorizes POST /v1/community/subscribe and nothing else (docs/adr/0006). Empty refuses every
	// subscription.
	SubscribeSecret string
	// CommunitySubscriptionsEnabled is off by default, independent of TagWritesEnabled.
	CommunitySubscriptionsEnabled bool

	// LumaAPIKey is a calendar API key: it decides which Luma calendar this service reads.
	LumaAPIKey string
	// LumaCommunityTierID is the membership tier served at /v1/community/members.
	LumaCommunityTierID string
}

func Load() *Config {
	c := &Config{
		AppEnv:                        lowerOr("APP_ENV", "production"),
		LumaUpstream:                  lowerOr("LUMA_UPSTREAM", UpstreamReal),
		Host:                          getEnv("HOST", ""),
		Port:                          getEnv("PORT", "8000"),
		DatabaseURL:                   getEnv("DATABASE_URL", ""),
		ServiceSecret:                 getEnv("LUMA_SERVICE_SECRET", ""),
		WriteSecret:                   getEnv("LUMA_SERVICE_WRITE_SECRET", ""),
		TagWritesEnabled:              strings.EqualFold(strings.TrimSpace(getEnv("LUMA_TAG_WRITES_ENABLED", "false")), "true"),
		SubscribeSecret:               getEnv("LUMA_SERVICE_SUBSCRIBE_SECRET", ""),
		CommunitySubscriptionsEnabled: strings.EqualFold(strings.TrimSpace(getEnv("LUMA_COMMUNITY_SUBSCRIPTIONS_ENABLED", "false")), "true"),
		LumaAPIKey:                    getEnv("LUMA_API_KEY", ""),
		LumaCommunityTierID:           getEnv("LUMA_COMMUNITY_TIER_ID", ""),
	}
	if c.LumaUpstream == UpstreamMock && strings.TrimSpace(c.LumaCommunityTierID) == "" {
		c.LumaCommunityTierID = mockCommunityTierID
	}
	return c
}

// Mock says whether this instance serves the synthetic mock calendar.
func (c *Config) Mock() bool { return c.LumaUpstream == UpstreamMock }

// lowerOr is key lowercased, or fallback when it's unset or empty: an empty value is never a mode.
func lowerOr(key, fallback string) string {
	if v := strings.ToLower(strings.TrimSpace(os.Getenv(key))); v != "" {
		return v
	}
	return fallback
}

// Validate fails if a required setting is missing, naming every missing variable at once.
func (c *Config) Validate() error {
	switch c.AppEnv {
	case "local", "staging", "production":
	default:
		return fmt.Errorf("APP_ENV must be local, staging or production, not %q", c.AppEnv)
	}
	required := map[string]string{
		"DATABASE_URL":        c.DatabaseURL,
		"LUMA_SERVICE_SECRET": c.ServiceSecret,
	}
	switch c.LumaUpstream {
	case UpstreamReal:
		required["LUMA_API_KEY"] = c.LumaAPIKey
		required["LUMA_COMMUNITY_TIER_ID"] = c.LumaCommunityTierID
	case UpstreamMock:
		// Fail closed: production only ever reads the real calendar.
		if c.AppEnv == "production" {
			return fmt.Errorf("LUMA_UPSTREAM=mock is refused with APP_ENV=production (or APP_ENV unset)")
		}
		if c.LumaCommunityTierID != mockCommunityTierID {
			return fmt.Errorf("with LUMA_UPSTREAM=mock, LUMA_COMMUNITY_TIER_ID must be %s (or unset)", mockCommunityTierID)
		}
	default:
		return fmt.Errorf("LUMA_UPSTREAM must be real or mock, not %q", c.LumaUpstream)
	}
	var missing []string
	for name, value := range required {
		if strings.TrimSpace(value) == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return fmt.Errorf("missing required environment variables: %s", strings.Join(missing, ", "))
	}
	if c.TagWritesEnabled && strings.TrimSpace(c.WriteSecret) == "" {
		return fmt.Errorf("LUMA_TAG_WRITES_ENABLED needs LUMA_SERVICE_WRITE_SECRET")
	}
	if c.WriteSecret != "" && c.WriteSecret == c.ServiceSecret {
		return fmt.Errorf("LUMA_SERVICE_WRITE_SECRET must differ from LUMA_SERVICE_SECRET")
	}
	for _, name := range []string{"LUMA_TAG_WRITES_ENABLED", "LUMA_COMMUNITY_SUBSCRIPTIONS_ENABLED"} {
		if v := strings.TrimSpace(os.Getenv(name)); v != "" && !strings.EqualFold(v, "true") && !strings.EqualFold(v, "false") {
			return fmt.Errorf("%s must be true or false, not %q", name, v)
		}
	}
	if c.CommunitySubscriptionsEnabled && strings.TrimSpace(c.SubscribeSecret) == "" {
		return fmt.Errorf("LUMA_COMMUNITY_SUBSCRIPTIONS_ENABLED needs LUMA_SERVICE_SUBSCRIBE_SECRET")
	}
	if c.SubscribeSecret != "" && (c.SubscribeSecret == c.ServiceSecret || c.SubscribeSecret == c.WriteSecret) {
		return fmt.Errorf("LUMA_SERVICE_SUBSCRIBE_SECRET must differ from LUMA_SERVICE_SECRET and LUMA_SERVICE_WRITE_SECRET")
	}
	return nil
}

func getEnv(key, fallback string) string {
	if value, ok := os.LookupEnv(key); ok {
		return value
	}
	return fallback
}
