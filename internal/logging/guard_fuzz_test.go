package logging

import (
	"fmt"
	"strings"
	"testing"
)

func scrubCanaryTemplates(canary string) []string {
	return []string{
		fmt.Sprintf("https://user:%s@proxy.example.com:8080/sub", canary),
		fmt.Sprintf("socks5://user:%s@127.0.0.1:7890", canary),
		fmt.Sprintf("dial tcp user:%s@proxy.example.com:1080: i/o timeout", canary),
		fmt.Sprintf("Authorization: Bearer %s", canary),
		fmt.Sprintf("Authorization: Bearer ***%s", canary),
		fmt.Sprintf("Authorization: Bearer tok$%s", canary),
		fmt.Sprintf("Authorization: Bearer v1:%s", canary),
		fmt.Sprintf("Authorization: ApiKey %s", canary),
		fmt.Sprintf("Authorization: HAWK id=\"1\", mac=\"%s\"", canary),
		fmt.Sprintf("map[Authorization:[ApiKey %s]]", canary),
		fmt.Sprintf("Authorization: Digest username=\"u\", response=\"%s\"", canary),
		fmt.Sprintf("Proxy-Authorization: Basic %s", canary),
		fmt.Sprintf("proxy_authorization: Bearer %s", canary),
		fmt.Sprintf("x_auth: Digest response=\"%s\"", canary),
		fmt.Sprintf("Cookie: theme=dark; sid=%s", canary),
		fmt.Sprintf("Set-Cookie: session=%s; HttpOnly; Secure", canary),
		fmt.Sprintf("Set-Cookie: a=1; Expires=Wed, 21 Oct 2015 07:28:00 GMT; Path=/, b=%s; HttpOnly", canary),
		fmt.Sprintf(`{"api_key":"%s","password":"%s","passphrase":"%s"}`, canary, canary, canary),
		fmt.Sprintf("token=%s&ok=1", canary),
		fmt.Sprintf("token%%3D%s&ok=1", canary),
		fmt.Sprintf("eyJhbGciOiJIUzI1NiJ9.%s.SflKxwRJSMeKKF2Q", canary),
	}
}

func isValidCanary(s string) bool {
	if len(s) < 12 || len(s) > 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func TestScrubErrorText_CanaryProperty(t *testing.T) {
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-"
	var state uint64 = 0x9e3779b97f4a7c15
	nextByte := func() byte {
		state ^= state << 13
		state ^= state >> 7
		state ^= state << 17
		return alphabet[state%uint64(len(alphabet))]
	}
	for i := 0; i < 64; i++ {
		n := 12 + (i % 20)
		var b strings.Builder
		b.Grow(n)
		for j := 0; j < n; j++ {
			b.WriteByte(nextByte())
		}
		canary := b.String()
		for _, sample := range scrubCanaryTemplates(canary) {
			got := ScrubErrorText(sample)
			if strings.Contains(got, canary) {
				t.Fatalf("secret canary %q leaked in %q -> %q", canary, sample, got)
			}
		}
	}
}

func FuzzScrubErrorText(f *testing.F) {
	f.Add("sEcReT_1234567890")
	f.Add("AbCdEfGhIjKlMnOpQrSt")
	f.Add("tok_9f8e7d6c5b4a3210")
	f.Fuzz(func(t *testing.T, canary string) {
		if !isValidCanary(canary) {
			return
		}
		for _, sample := range scrubCanaryTemplates(canary) {
			got := ScrubErrorText(sample)
			if strings.Contains(got, canary) {
				t.Fatalf("secret canary %q leaked in %q -> %q", canary, sample, got)
			}
		}
	})
}
