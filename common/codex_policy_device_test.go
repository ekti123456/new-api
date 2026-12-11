package common

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCodexPolicyInstallationIDRequiresAgreement(t *testing.T) {
	const id = "93fbeba1-f721-4ad7-aeca-d09ade763ffe"
	headers := http.Header{"X-Codex-Installation-Id": {"93FBEBA1-F721-4AD7-AECA-D09ADE763FFE"}}
	body := []byte(`{"client_metadata":{"x-codex-turn-metadata":"{\"installation_id\":\"` + id + `\"}"}}`)
	assert.Equal(t, id, CodexPolicyInstallationID(nil, body))
	assert.Equal(t, id, CodexPolicyInstallationID(headers, body))
	assert.Empty(t, CodexPolicyInstallationID(headers, []byte(`{"client_metadata":{"installation_id":"541f75f0-cc52-4976-a2b4-c63098149211"}}`)))
	assert.Empty(t, CodexPolicyInstallationID(headers, []byte(`{"client_metadata":{"installation_id":false}}`)))
	assert.Empty(t, CodexPolicyInstallationID(nil, []byte(`{"input":[{"installation_id":"`+id+`"}]}`)))
	headers.Add("X-Codex-Installation-Id", "invalid")
	assert.Empty(t, CodexPolicyInstallationID(headers, body))
}
