package github

import (
	"net/http"
	"testing"
)

func TestSSOAuthorizationURL(t *testing.T) {
	for _, tc := range []struct {
		name, header, want string
	}{
		{"required", "required; url=https://github.com/orgs/acme/sso?authorization_request=x", "https://github.com/orgs/acme/sso?authorization_request=x"},
		{"partial results", "partial-results; organizations=21955855,20582480", ""},
		{"absent", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			if tc.header != "" {
				h.Set("X-GitHub-SSO", tc.header)
			}
			if got := ssoAuthorizationURL(h); got != tc.want {
				t.Errorf("ssoAuthorizationURL(%q) = %q, want %q", tc.header, got, tc.want)
			}
		})
	}
}
