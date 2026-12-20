package profile

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
)

// ValidateHTTPSProxy accepts an optional proxy origin without embedded credentials.
func ValidateHTTPSProxy(value string) error {
	if value == "" {
		return nil
	}
	invalid := errors.New("codex.httpsProxy must be an HTTP or HTTPS origin without credentials")
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || (u.Path != "" && u.Path != "/") || strings.ContainsAny(value, "?#") || strings.HasSuffix(u.Host, ":") {
		return invalid
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return invalid
		}
	}
	return nil
}
