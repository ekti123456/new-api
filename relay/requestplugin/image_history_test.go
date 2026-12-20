package requestplugin

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"image"
	"image/png"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/QuantumNous/new-api/setting/request_plugin_setting"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestImageHistoryThresholdStability(t *testing.T) {
	const config = `{"minRequestMiB":2,"mode":"lossy","minBytes":512000,"maxSide":2048,"format":"auto","quality":85}`
	photo := "data:image/png;base64," + compressionTestImage(t)
	other := image.NewGray(image.Rect(0, 0, 768, 768))
	other.Pix[1] = 55
	var b bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.NoCompression}
	require.NoError(t, enc.Encode(&b, other))
	second := "data:image/png;base64," + base64.StdEncoding.EncodeToString(b.Bytes())
	const lim = 2 << 20
	run := func(size int, scope [32]byte, cfg string, extra bool, model string) (string, string) {
		t.Helper()
		body := `{"model":"x","input":[{"role":"user","content":[{"type":"input_image","image_url":"` + photo + `"}`
		if extra {
			body += `,{"type":"input_image","image_url":"` + second + `"}`
		}
		body += `,{"type":"input_text","text":"`
		end := `"}]}]}`
		raw := []byte(body + strings.Repeat("z", size-len(body)-len(end)) + end)
		instance := request_plugin_setting.Instance{ID: "pinned", Name: "photo", Plugin: "image-compress", Enabled: true, Global: true, Config: []byte(cfg)}
		out := newPlanOf([]request_plugin_setting.Instance{instance}).Run(t.Context(), Call{Stage: StageOutbound, Body: raw, Model: model, codex2Responses: true, imageScope: scope})
		require.Nil(t, out.Failed)
		require.Len(t, out.Steps, 1)
		return gjson.GetBytes(out.Body, "input.0.content.0.image_url").Str, gjson.GetBytes(out.Body, "input.0.content.1.image_url").Str
	}
	// A fresh scope even when -count runs this test multiple times.
	a := sha256.Sum256([]byte(t.TempDir()))
	c := sha256.Sum256([]byte(t.TempDir()))
	original, _ := run(lim-1, a, config, false, "x")
	require.True(t, original == photo)
	original2, newImage := run(lim, a, config, true, "x")
	require.True(t, original2 == photo, "do not change old images at the threshold")
	require.True(t, strings.HasPrefix(newImage, "data:image/jpeg;base64,"), "new images still follow the current policy")
	first, _ := run(lim, c, config, false, "x")
	require.True(t, strings.HasPrefix(first, "data:image/jpeg;base64,"))
	again, unseen := run(lim-1, c, config, true, "x")
	require.True(t, again == first, "do not revert a previously encoded image")
	require.True(t, unseen == second, "no new encodes below threshold")
	changed, _ := run(lim, a, strings.Replace(config, "85", "86", 1), false, "x")
	require.True(t, changed != photo, "settings must not share policy")
	changed, _ = run(lim, a, config, false, "y")
	require.True(t, changed != photo, "models must not share policy")
	zero, _ := run(lim-1, a, strings.Replace(config, "MiB\":2", "MiB\":0", 1), false, "x")
	require.True(t, zero != photo)
	for _, n := range []int{lim - 1, lim, lim + 1, lim - 1} {
		got, _ := run(n, [32]byte{}, config, false, "x")
		require.Equal(t, n < lim, got == photo, "unverified scope")
	}
}

func TestImageHistoryCapacityConcurrencyAndExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newImageResultCache(1024, time.Minute)
		key := [32]byte{1}
		const n = 24
		results := make(chan bool, n)
		owners := make(chan bool, n)
		var group sync.WaitGroup
		for i := 0; i < n; i++ {
			group.Go(func() {
				_, encode, newKey := cache.chooseRepresentation(key, i%2 == 0)
				results <- encode
				owners <- newKey
			})
		}
		group.Wait()
		first := <-results
		for i := 1; i < n; i++ {
			require.Equal(t, first, <-results)
		}
		count := 0
		for i := 0; i < n; i++ {
			if <-owners {
				count++
			}
		}
		require.Equal(t, 1, count)
		time.Sleep(time.Minute)
		_, encoded, fresh := cache.chooseRepresentation(key, !first)
		require.True(t, fresh)
		require.NotEqual(t, first, encoded)
		for i := 0; i <= maxImageDecisions; i++ {
			cache.chooseRepresentation([32]byte{2, byte(i), byte(i >> 8)}, false)
		}
		require.Len(t, cache.history.entries, maxImageDecisions)
		require.NotContains(t, cache.history.entries, key)
	})
}

func TestImageHistoryUnchangedResultIsNotAnEncoding(t *testing.T) {
	cache := newImageResultCache(64, time.Minute)
	prepare := func(above bool) (*imagePolicyBatch, bool) {
		batch := new(imagePolicyBatch)
		run := batch.prepare(cache, Call{imageScope: [32]byte{5}}, "i", "v", nil, []inlineMedia{{mime: "image/png", data: "ABC="}}, &relaycommon.ImageCompressionStats{}, above)
		return batch, run
	}
	batch, run := prepare(true)
	require.True(t, run)
	batch.finish(nil)
	_, run = prepare(false)
	require.False(t, run)
}

func BenchmarkScopedHistoryBelowThreshold(b *testing.B) {
	for _, tc := range []struct {
		name string
		size int
	}{{"text", 0}, {"image", 4 << 20}} {
		body := []byte(`{"input":[{"image_url":"data:image/png;base64,` + strings.Repeat("A", tc.size) + `","text":"` + strings.Repeat("z", (14<<20)-tc.size) + `"}]}`)
		if tc.size == 0 {
			body = []byte(`{"input":"` + strings.Repeat("z", 14<<20) + `"}`)
		}
		b.Run(tc.name, func(b *testing.B) {
			cache := newImageResultCache(1024, time.Minute)
			b.ReportAllocs()
			b.SetBytes(int64(len(body)))
			for b.Loop() {
				var batch imagePolicyBatch
				batch.prepare(cache, Call{imageScope: [32]byte{1}}, "i", "v", nil, historyMedia(body), &relaycommon.ImageCompressionStats{}, false)
			}
		})
	}
}
