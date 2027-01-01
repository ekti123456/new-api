package common

import (
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/tidwall/gjson"
)

const CodexPolicyDeviceContextKey = "codex_policy_installation_id"

func NormalizeCodexInstallationID(value string) string {
	value = strings.TrimSpace(value)
	if len(value) != 36 {
		return ""
	}
	id, err := uuid.Parse(value)
	if err != nil || id == uuid.Nil {
		return ""
	}
	return id.String()
}

// Bind penalties only to an unambiguous native installation UUID. In
// particular, session IDs and arbitrary IDs inside input are not devices.
func CodexPolicyInstallationID(headers http.Header, body []byte) string {
	id, _ := codexPolicyInstallationID(headers, body, false)
	return id
}

// Search has no typed fallback at signing time. A missing ID is ordinary,
// but conflicting or incomplete original evidence must never be signed.
func SearchInstallationID(headers http.Header, body []byte) (string, bool) {
	return codexPolicyInstallationID(headers, body, true)
}

func codexPolicyInstallationID(headers http.Header, body []byte, strict bool) (string, bool) {
	var installationID string
	valid := true
	collect := func(value string) {
		id := NormalizeCodexInstallationID(value)
		if id == "" || installationID != "" && installationID != id {
			valid = false
			return
		}
		installationID = id
	}
	for _, value := range headers.Values("X-Codex-Installation-Id") {
		collect(value)
	}
	var visit func(gjson.Result, int)
	visit = func(meta gjson.Result, depth int) {
		if depth > 3 || !meta.IsObject() {
			if strict {
				valid = false
			}
			return
		}
		meta.ForEach(func(key, value gjson.Result) bool {
			switch key.Str {
			case "installation_id", "x-codex-installation-id", "x_codex_installation_id":
				collect(value.Str)
			case "client_metadata", "x-codex-turn-metadata", "x_codex_turn_metadata":
				if value.Type == gjson.Null {
					return valid
				}
				if value.Type == gjson.String {
					if strict && !gjson.Valid(value.Str) {
						valid = false
						return false
					}
					value = gjson.Parse(value.Str)
				}
				visit(value, depth+1)
			}
			return valid
		})
	}
	for _, value := range headers.Values("X-Codex-Turn-Metadata") {
		if strict && !gjson.Valid(value) {
			return "", false
		}
		visit(gjson.Parse(value), 0)
	}
	if strict && !gjson.ValidBytes(body) {
		return "", false
	}
	if len(body) != 0 {
		visit(gjson.ParseBytes(body), 0)
	}
	if !valid {
		return "", false
	}
	return installationID, true
}
