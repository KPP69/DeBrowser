package logging

import (
	"strings"
	"testing"
)

func TestSanitizeAuthAndCookieWhitespaceAfterDelimiter(t *testing.T) {
	cases := []struct {
		name       string
		in         string
		mustNotHas []string
		mustHas    []string
	}{
		{
			name:       "bearer with extra spaces",
			in:         `Authorization: Bearer    super-secret-token-123`,
			mustNotHas: []string{"super-secret-token-123"},
			mustHas:    []string{"Bearer", "***"},
		},
		{
			name:       "bearer preserves unrelated trailing quoted text",
			in:         `Authorization: Bearer tok123 "keep this context"`,
			mustNotHas: []string{"tok123"},
			mustHas:    []string{`"keep this context"`},
		},
		{
			name:       "unknown scheme with extra spaces and quoted secret",
			in:         `Authorization: CustomScheme   "quoted-secret-value"`,
			mustNotHas: []string{"quoted-secret-value"},
			mustHas:    []string{"***"},
		},
		{
			name:       "cookie value with spaces after equals",
			in:         `Cookie: session=   my-secret-cookie-val; theme=light`,
			mustNotHas: []string{"my-secret-cookie-val"},
			mustHas:    []string{"***"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := scrubCredentials(tc.in)
			for _, bad := range tc.mustNotHas {
				if strings.Contains(got, bad) {
					t.Errorf("scrubCredentials(%q) = %q still contains %q", tc.in, got, bad)
				}
			}
			for _, want := range tc.mustHas {
				if !strings.Contains(got, want) {
					t.Errorf("scrubCredentials(%q) = %q missing %q", tc.in, got, want)
				}
			}
		})
	}
}
