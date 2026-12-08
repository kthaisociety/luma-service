package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func base(t *testing.T) {
	t.Helper()
	for k, v := range map[string]string{
		"DATABASE_URL": "postgres://x", "LUMA_SERVICE_SECRET": "read", "LUMA_API_KEY": "k", "LUMA_COMMUNITY_TIER_ID": "t",
		"LUMA_SERVICE_WRITE_SECRET": "", "LUMA_TAG_WRITES_ENABLED": "",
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
