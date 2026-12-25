package model

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/system_setting"
)

var endpointPath = regexp.MustCompile(`(?i)/(v1(beta[0-9]*|alpha[0-9]*)?|chat/completions|responses|messages|embeddings|models)(/|$)`)

func normalizePublicAddress(key, value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	invalid := fmt.Errorf("%s must be an HTTP(S) base URL", key)
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" ||
		u.User != nil || strings.HasSuffix(u.Host, ":") || strings.ContainsAny(value, " \t\r\n?#\\\"'`$<>") {
		return "", invalid
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", invalid
		}
	}
	for _, part := range strings.Split(u.Path, "/") {
		if part == "." || part == ".." || strings.ContainsAny(part, "\\\r\n") {
			return "", invalid
		}
	}
	value = strings.TrimRight(value, "/")
	path := strings.TrimRight(u.Path, "/")
	if key == "ModelAPIAddress" && strings.HasSuffix(path, "/v1") && strings.HasSuffix(value, "/v1") {
		value = strings.TrimRight(strings.TrimSuffix(value, "/v1"), "/")
		path = strings.TrimSuffix(path, "/v1")
	}
	if endpointPath.MatchString(path) {
		return "", invalid
	}
	return value, nil
}

// Publish both addresses together so a status request never sees half a change.
func applyPublicAddresses(values map[string]string) {
	common.OptionMapRWMutex.Lock()
	defer common.OptionMapRWMutex.Unlock()
	if site, ok := values["ServerAddress"]; ok {
		common.OptionMap["ServerAddress"] = site
		system_setting.ServerAddress = site
	}
	if models, ok := values["ModelAPIAddress"]; ok {
		common.OptionMap["ModelAPIAddress"] = models
	}
}
