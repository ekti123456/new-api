package common

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func TestResponsesUsageReviewMatchesOneAttempt(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	BindResponsesUsageReview(c, "test-platform", "test-instance", 42, 22, "request-1")
	const expected = "c0e7f7b9f8edcbe0e15615a01a1795222a5416953ccd3a49f2862f9cf7cb16e1"
	assert.Equal(t, expected, ResponsesUsageReviewID(c, 42, 22))
	assert.Empty(t, ResponsesUsageReviewID(c, 43, 22))
	assert.Empty(t, ResponsesUsageReviewID(c, 42, 23))
	ClearCodexUpstreamError(c)
	assert.Empty(t, ResponsesUsageReviewID(c, 42, 22))
	BindResponsesUsageReview(c, "test-platform", "other", 42, 22, "request-1")
	assert.NotEqual(t, expected, ResponsesUsageReviewID(c, 42, 22))
}
