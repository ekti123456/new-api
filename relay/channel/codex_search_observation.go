package channel

import (
	"crypto/hmac"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
)

const searchObservationHeader = "X-Codex2API-Search-Observation"

// Strip private headers even on an untrusted destination or an error. Verify
// against this attempt's signed body, user, channel and local request ID.
func captureSearchObservation(resp *http.Response, info *relaycommon.RelayInfo) {
	if info != nil {
		info.SearchObservation = nil
	}
	if resp == nil {
		return
	}
	var values []string
	for name, v := range resp.Header {
		if strings.EqualFold(name, searchObservationHeader) {
			values = append(values, v...)
			delete(resp.Header, name)
		}
	}
	if len(values) != 1 || len(values[0]) > 120 || info == nil || info.ChannelMeta == nil || info.RelayMode != relayconstant.RelayModeAlphaSearch ||
		resp.StatusCode != http.StatusOK || resp.Request == nil || resp.Request.URL == nil || resp.Request.Method != http.MethodPost ||
		!strings.HasSuffix(resp.Request.URL.Path, "/alpha/search") {
		return
	}
	req, ok := resp.Request.Context().Value(newAPIPolicyRequestContextKey{}).(newAPIPolicyRequestContext)
	if !ok || req.Secret == "" || req.RequestID == "" || req.RequestID != info.RequestId || req.UserID <= 0 || req.UserID != info.UserId ||
		req.ChannelID <= 0 || req.ChannelID != info.ChannelId || len(req.SearchBodyDigest) != 64 || !IsCodex2APIPolicyDestination(resp.Request.URL.String(), info.ApiKey) {
		return
	}
	parts := strings.Split(values[0], ".")
	if len(parts) != 5 || parts[0] != "v1" || len(parts[4]) != 64 {
		return
	}
	canonical := fmt.Sprintf("search-observation-v1\n%s\n%d\n%d\n%s\n%s", req.RequestID, req.UserID, req.ChannelID, req.SearchBodyDigest, strings.Join(parts[:4], "."))
	if !hmac.Equal([]byte(parts[4]), []byte(newAPIHMAC(req.Secret, canonical))) {
		return
	}
	var counts [3]int
	for i, v := range parts[1:4] {
		n, err := strconv.ParseUint(v, 10, 31)
		if err != nil || strconv.FormatUint(n, 10) != v {
			return
		}
		counts[i] = int(n)
	}
	if counts[1] > counts[0] {
		return
	}
	info.SearchObservation = &relaycommon.InternalSearchUsage{Input: counts[0], Cached: counts[1], Output: counts[2]}
}
