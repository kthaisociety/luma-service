package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func base(t *testing.T) {
	t.Helper()
	for k, v := range map[string]string{
		"DATABASE_URL": "postgres://x", "LUMA_SERVICE_SECRET": "read", "LUMA_API_KEY": "k", "LUMA_COMMUNITY_TIER_ID": "t",
		"LUMA_SERVICE_WRITE_SECRET": "", "LUMA_TAG_WRITES_ENABLED": "", "APP_ENV": "", "LUMA_UPSTREAM": "",
		"LUMA_SERVICE_SUBSCRIBE_SECRET": "", "LUMA_COMMUNITY_SUBSCRIPTIONS_ENABLED": "",
	} {
		t.Setenv(k, v)
	}
}

func TestTagWritesAreOffByDefault(t *testing.T) {
	base(t)

	c := Load()

	assert.NoError(t, c.Validate())
	assert.False(t, c.TagWritesEnabled)
}

func TestTagWritesNeedAWriteSecret(t *testing.T) {
	base(t)
	t.Setenv("LUMA_TAG_WRITES_ENABLED", "true")

	assert.ErrorContains(t, Load().Validate(), "LUMA_SERVICE_WRITE_SECRET")

	t.Setenv("LUMA_SERVICE_WRITE_SECRET", "write")
	c := Load()
	assert.NoError(t, c.Validate())
	assert.True(t, c.TagWritesEnabled)
}

func TestWriteSecretMustDifferFromTheReadSecret(t *testing.T) {
	base(t)
	t.Setenv("LUMA_SERVICE_WRITE_SECRET", "read")

	assert.ErrorContains(t, Load().Validate(), "must differ")
}

func TestTagWritesSwitchIsStrict(t *testing.T) {
	base(t)
	t.Setenv("LUMA_SERVICE_WRITE_SECRET", "write")
	for _, v := range []string{"yes", "1", "on", "enabled"} {
		t.Setenv("LUMA_TAG_WRITES_ENABLED", v)
		c := Load()
		assert.False(t, c.TagWritesEnabled, v)
		assert.ErrorContains(t, c.Validate(), "must be true or false", v)
	}
	t.Setenv("LUMA_TAG_WRITES_ENABLED", "TRUE")
	assert.True(t, Load().TagWritesEnabled)
}

func mockEnv(t *testing.T, env string) {
	t.Helper()
	base(t)
	t.Setenv("APP_ENV", env)
	t.Setenv("LUMA_UPSTREAM", "mock")
	t.Setenv("LUMA_API_KEY", "")
	t.Setenv("LUMA_COMMUNITY_TIER_ID", "")
}

func TestMockModeNeedsNoLumaKey(t *testing.T) {
	for _, env := range []string{"staging", "local"} {
		mockEnv(t, env)
		c := Load()
		assert.NoError(t, c.Validate(), env)
		assert.True(t, c.Mock())
		assert.Equal(t, mockCommunityTierID, c.LumaCommunityTierID, "defaults to the mock tier")
	}
}

func TestMockModeIsRefusedInProduction(t *testing.T) {
	mockEnv(t, "production")
	assert.ErrorContains(t, Load().Validate(), "refused with APP_ENV=production")

	t.Setenv("APP_ENV", "")
	assert.ErrorContains(t, Load().Validate(), "refused", "an unset APP_ENV is production")
}

func TestMockModeOnlyServesTheMockTier(t *testing.T) {
	mockEnv(t, "staging")
	t.Setenv("LUMA_COMMUNITY_TIER_ID", "calmemtier-i2fbc3urdm4hk5u")

	assert.ErrorContains(t, Load().Validate(), "must be calmemtier-mock-community")
}

func TestRealIsTheDefaultAndNeedsItsCredentials(t *testing.T) {
	base(t)
	t.Setenv("APP_ENV", "")
	t.Setenv("LUMA_UPSTREAM", "")
	c := Load()
	assert.False(t, c.Mock())
	assert.Equal(t, "production", c.AppEnv)
	assert.NoError(t, c.Validate())

	t.Setenv("LUMA_API_KEY", "")
	t.Setenv("LUMA_COMMUNITY_TIER_ID", "")
	err := Load().Validate()
	assert.ErrorContains(t, err, "LUMA_API_KEY")
	assert.ErrorContains(t, err, "LUMA_COMMUNITY_TIER_ID")
}

func TestUnknownModesAreRefused(t *testing.T) {
	base(t)
	t.Setenv("LUMA_UPSTREAM", "fake")
	assert.ErrorContains(t, Load().Validate(), "LUMA_UPSTREAM must be real or mock")

	t.Setenv("LUMA_UPSTREAM", "")
	t.Setenv("APP_ENV", "prod")
	assert.ErrorContains(t, Load().Validate(), "APP_ENV must be")
}

func TestSubscriptionsAreOffByDefault(t *testing.T) {
	base(t)
	c := Load()
	assert.NoError(t, c.Validate())
	assert.False(t, c.CommunitySubscriptionsEnabled)
}

func TestSubscriptionsNeedTheirOwnSecret(t *testing.T) {
	base(t)
	t.Setenv("LUMA_COMMUNITY_SUBSCRIPTIONS_ENABLED", "true")
	assert.ErrorContains(t, Load().Validate(), "LUMA_SERVICE_SUBSCRIBE_SECRET")

	t.Setenv("LUMA_SERVICE_SUBSCRIBE_SECRET", "read")
	assert.ErrorContains(t, Load().Validate(), "must differ", "not the read secret")

	t.Setenv("LUMA_SERVICE_WRITE_SECRET", "write")
	t.Setenv("LUMA_SERVICE_SUBSCRIBE_SECRET", "write")
	assert.ErrorContains(t, Load().Validate(), "must differ", "not the tag-write secret")

	t.Setenv("LUMA_SERVICE_SUBSCRIBE_SECRET", "subscribe")
	c := Load()
	assert.NoError(t, c.Validate())
	assert.True(t, c.CommunitySubscriptionsEnabled)
	assert.False(t, c.TagWritesEnabled, "independent of tag writes")
}

func TestSubscriptionsSwitchIsStrict(t *testing.T) {
	base(t)
	t.Setenv("LUMA_SERVICE_SUBSCRIBE_SECRET", "subscribe")
	t.Setenv("LUMA_COMMUNITY_SUBSCRIPTIONS_ENABLED", "yes")
	c := Load()
	assert.False(t, c.CommunitySubscriptionsEnabled)
	assert.ErrorContains(t, c.Validate(), "LUMA_COMMUNITY_SUBSCRIPTIONS_ENABLED must be true or false")
}
