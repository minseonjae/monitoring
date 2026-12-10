package server

import "testing"

// MON_TRUST_PROXY must be a boolean: a typo stops the server instead of
// silently ignoring (or trusting) proxy headers.
func TestTrustProxyStrict(t *testing.T) {
	t.Setenv("MON_DB_DSN", "")
	t.Setenv("MON_SQLITE_PATH", "/data/monitoring.db")
	for v, want := range map[string]bool{"": false, "false": false, "true": true, "TRUE": true} {
		t.Setenv("MON_TRUST_PROXY", v)
		c, err := ConfigFromEnv()
		if err != nil || c.TrustProxy != want {
			t.Fatalf("MON_TRUST_PROXY=%q: %v %v, want %v", v, c.TrustProxy, err, want)
		}
	}
	t.Setenv("MON_TRUST_PROXY", "yes")
	if _, err := ConfigFromEnv(); err == nil {
		t.Fatal("MON_TRUST_PROXY=yes accepted")
	}
}
