//go:build !windows

package mihomo

import (
	"net/http"
	"net/url"
)

func readSystemProxyURL(_ *http.Request) (*url.URL, error) {
	return nil, nil
}
