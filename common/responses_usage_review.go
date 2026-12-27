package common

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

const responsesReviewContextKey = "codex_responses_usage_review"

type responsesReview struct {
	id                string
	userID, channelID int
}

// The same operation is observed by the verified Codex2 handler. Do not
// put the correlation ID on the wire or use it to authorize a request.
func BindResponsesUsageReview(c *gin.Context, platform, instance string, userID, channelID int, requestID string) {
	if c == nil || userID <= 0 || channelID <= 0 || platform == "" || requestID == "" {
		return
	}
	parts := []string{"responses-usage-v1", strings.ToLower(strings.TrimSpace(platform)), instance, strconv.Itoa(userID), strconv.Itoa(channelID), requestID}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	c.Set(responsesReviewContextKey, responsesReview{hex.EncodeToString(sum[:]), userID, channelID})
}

func ClearResponsesUsageReview(c *gin.Context) {
	if c != nil {
		c.Set(responsesReviewContextKey, nil)
	}
}

func ResponsesUsageReviewID(c *gin.Context, userID, channelID int) string {
	if c == nil {
		return ""
	}
	value, _ := c.Get(responsesReviewContextKey)
	review, ok := value.(responsesReview)
	if !ok || review.userID != userID || review.channelID != channelID {
		return ""
	}
	return review.id
}
