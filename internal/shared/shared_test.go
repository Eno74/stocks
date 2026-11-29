package shared

import "testing"

func TestURLOverridesRequireHTTPS(t *testing.T) {
	for value, want := range map[string]string{
		"":                          "https://default.test",
		"https://override.test/":    "https://override.test",
		"http://127.0.0.1:8080":     "http://127.0.0.1:8080",
		"http://evil.example":       "https://default.test",
		"https://user:pw@evil.test": "https://default.test",
		"ftp://override.test":       "https://default.test",
	} {
		t.Setenv("TEST_BASE_URL", value)
		if got := EnvOr("TEST_BASE_URL", "https://default.test"); got != want {
			t.Errorf("%q -> %q, want %q", value, got, want)
		}
	}
}
