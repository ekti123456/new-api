package middleware

import (
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/imagewire"
	"github.com/stretchr/testify/require"
)

func TestImageHistoryBoundaries(t *testing.T) {
	now := time.Unix(100, 0)
	history := imageHistory{capacity: 4, now: func() time.Time { return now }}
	image := "data:image/png;base64," + strings.Repeat("A", 5120)
	raw := []byte(`{"input":[{"type":"message","content":[{"type":"input_image","image_url":"` + image + `"}]},{"type":"function_call_output","output":[{"type":"input_image","image_url":"` + image + `"}]}]}`)
	expected := int64(2 * len(image))
	for _, tc := range []struct {
		user, token int
		session     string
		want        int64
	}{
		{1, 2, "first", 0}, {1, 2, "first", expected}, {1, 3, "first", 0}, {2, 2, "first", 0}, {1, 2, "other", 0}, {1, 2, "", 0}, {1, 2, "", 0},
	} {
		flow := common.Traffic{}
		flow.SetSession(tc.user, tc.token, tc.session)
		total, repeat := history.observe(flow.Session, raw)
		require.Equal(t, expected, total)
		require.Equal(t, tc.want, repeat)
	}
	flow := common.Traffic{}
	flow.SetSession(1, 2, "first")
	now = now.Add(imagewire.Lifetime)
	_, repeat := history.observe(flow.Session, raw)
	require.Zero(t, repeat)
	history.observe("another", raw)
	_, repeat = history.observe(flow.Session, raw)
	require.Equal(t, expected, repeat)
}
