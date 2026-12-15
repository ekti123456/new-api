package requestplugin

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/QuantumNous/new-api/pkg/requestpatch"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"golang.org/x/image/draw"
	"golang.org/x/sync/semaphore"
)

func TestOpaqueImageCompressionPreservesJPEGPayload(t *testing.T) {
	original := image.NewNRGBA(image.Rect(0, 0, 173, 93))
	for y := range 93 {
		for x := range 173 {
			original.SetNRGBA(x, y, color.NRGBA{R: uint8(3 * x), G: uint8(5 * y), B: uint8(x + y), A: 255})
		}
	}
	var source bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.NoCompression}
	require.NoError(t, encoder.Encode(&source, original))
	input, err := png.Decode(bytes.NewReader(source.Bytes()))
	require.NoError(t, err)
	// Reference is the pre-optimization NRGBA encoder, including odd dimensions.
	scaled := image.NewNRGBA(image.Rect(0, 0, 97, 93*97/173))
	draw.CatmullRom.Scale(scaled, scaled.Bounds(), input, input.Bounds(), draw.Src, nil)
	var want bytes.Buffer
	require.NoError(t, jpeg.Encode(&want, scaled, &jpeg.Options{Quality: 85}))
	got, err := reencodeMedia(t.Context(), inlineMedia{data: base64.StdEncoding.EncodeToString(source.Bytes())}, requestpatch.Effect{Format: "auto", MaxSide: 97, Quality: 85})
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "image/jpeg", got.mime)
	assert.Equal(t, base64.StdEncoding.EncodeToString(want.Bytes()), got.data)
}

func TestRepeatedImageRetainsEachPointerAndAuditIndex(t *testing.T) {
	image := compressionTestImage(t)
	media := []inlineMedia{
		{path: "/a/url", data: image, mime: "image/png"},
		{path: "/b/source/data", mimePath: "/b/source/media_type", data: image, mime: "image/png"},
	}
	effects := []requestpatch.Effect{{Type: "media.reencode", Media: 0, Format: "jpeg", Quality: 85}, {Type: "media.reencode", Media: 1, Format: "jpeg", Quality: 85}}
	pool := imageReencodePool{slots: semaphore.NewWeighted(2), encode: reencodeMedia, cache: newImageResultCache(1<<20, time.Minute)}
	for _, scope := range [][32]byte{{}, {}, {1}, {1}, {2}} {
		stats := &relaycommon.ImageCompressionStats{}
		results := pool.compress(t.Context(), media, effects, scope, "v1", stats)
		require.Len(t, results, 2)
		require.Equal(t, 1, stats.Duplicates)
		for i, r := range results {
			require.NoError(t, r.err)
			require.NotNil(t, r.image)
			ops, change, err := r.image.patch(media[i], i)
			require.NoError(t, err)
			require.NotNil(t, change)
			assert.Equal(t, i, change.Index)
			assert.Equal(t, "image/png", change.From.Mime)
			assert.Equal(t, "image/jpeg", change.To.Mime)
			require.NotEmpty(t, ops)
			assert.Equal(t, media[i].path, ops[0].Path)
			if i == 0 {
				require.Len(t, ops, 1)
				assert.True(t, strings.HasPrefix(gjson.ParseBytes(ops[0].Value).Str, "data:image/jpeg;base64,"))
			} else {
				require.Len(t, ops, 2)
				assert.Equal(t, media[i].mimePath, ops[1].Path)
				assert.JSONEq(t, `"image/jpeg"`, string(ops[1].Value))
				assert.Equal(t, results[0].image.data, gjson.ParseBytes(ops[0].Value).Str)
			}
		}
	}
}

func TestImageReuseSeparatesSettingsContentSessionsAndExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		p := imageReencodePool{slots: semaphore.NewWeighted(2), cache: newImageResultCache(8, time.Minute),
			encode: func(ctx context.Context, item inlineMedia, eff requestpatch.Effect) (*encodedImage, error) {
				calls.Add(1)
				return &encodedImage{data: "ABCD"}, nil
			}}
		encode := func(scope byte, content, version, format string, quality, side int, hit bool) {
			t.Helper()
			stats := &relaycommon.ImageCompressionStats{}
			n := calls.Load()
			result := p.compress(t.Context(), []inlineMedia{{data: content}}, []requestpatch.Effect{{Format: format, Quality: quality, MaxSide: side}}, [32]byte{scope}, version, stats)
			require.NoError(t, result[0].err)
			require.NotNil(t, result[0].image)
			assert.Equal(t, hit, stats.CacheHits == 1)
			assert.Equal(t, hit, n == calls.Load())
		}
		encode(0, "AAAA", "v1", "jpeg", 80, 512, false)
		encode(0, "AAAA", "v1", "jpeg", 80, 512, false)
		encode(1, "AAAA", "v1", "jpeg", 80, 512, false)
		encode(1, "AAAA", "v1", "jpeg", 80, 512, true)
		encode(2, "AAAA", "v1", "jpeg", 80, 512, false)
		encode(1, "BBBB", "v1", "jpeg", 80, 512, false)
		// A third encoded image evicts the oldest entry from the 8-byte budget.
		encode(1, "AAAA", "v1", "jpeg", 80, 512, false)
		encode(1, "AAAA", "v2", "jpeg", 80, 512, false)
		encode(1, "AAAA", "v2", "png", 80, 512, false)
		encode(1, "AAAA", "v2", "png", 85, 512, false)
		encode(1, "AAAA", "v2", "png", 85, 1024, false)
		encode(1, "AAAA", "v2", "png", 85, 1024, true)
		<-time.After(time.Minute)
		synctest.Wait()
		encode(1, "AAAA", "v2", "png", 85, 1024, false)
	})
}

func TestImageCoalescingDoesNotWaitForUnrelatedJobs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		releaseFirst := make(chan struct{})
		pool := imageReencodePool{
			slots: semaphore.NewWeighted(1),
			cache: newImageResultCache(1024, time.Minute),
			encode: func(ctx context.Context, item inlineMedia, _ requestpatch.Effect) (*encodedImage, error) {
				switch item.data {
				case "AAAA":
					<-releaseFirst
				case "BBBB":
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return &encodedImage{data: "done"}, nil
			},
		}
		media := []inlineMedia{{data: "AAAA"}, {data: "BBBB"}, {data: "CCCC"}}
		effects := []requestpatch.Effect{{Media: 0}, {Media: 1}, {Media: 2}}
		submit := func(ctx context.Context, batch []requestpatch.Effect) <-chan []mediaReencodeResult {
			result := make(chan []mediaReencodeResult, 1)
			go func() {
				result <- pool.compress(ctx, media, batch, [32]byte{1}, "v1", &relaycommon.ImageCompressionStats{})
			}()
			synctest.Wait()
			return result
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		owner := submit(ctx, effects)
		first := submit(t.Context(), effects[:1])
		last := submit(t.Context(), effects[2:])
		close(releaseFirst)
		synctest.Wait()
		require.Len(t, first, 1)
		assert.Equal(t, "done", (<-first)[0].image.data)
		require.Empty(t, owner)
		stop()
		require.ErrorIs(t, (<-owner)[1].err, context.Canceled)
		// The third image never acquired a slot. Its waiter must be released
		// and allowed to produce an independent result.
		result := <-last
		require.NoError(t, result[0].err)
		require.NotNil(t, result[0].image)
		assert.Equal(t, "done", result[0].image.data)
	})
}

func TestConcurrentImageReuseCancellationAndRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		finish := make(chan struct{})
		p := imageReencodePool{slots: semaphore.NewWeighted(1), cache: newImageResultCache(1024, time.Minute),
			encode: func(ctx context.Context, item inlineMedia, eff requestpatch.Effect) (*encodedImage, error) {
				calls.Add(1)
				select {
				case <-finish:
					return &encodedImage{data: "ABCD"}, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}}
		type response struct {
			item  mediaReencodeResult
			stats relaycommon.ImageCompressionStats
		}
		run := func(ctx context.Context, data string) <-chan response {
			ch := make(chan response, 1)
			go func() {
				var s relaycommon.ImageCompressionStats
				a := p.compress(ctx, []inlineMedia{{data: data}}, []requestpatch.Effect{{Format: "jpeg"}}, [32]byte{1}, "v", &s)
				ch <- response{a[0], s}
			}()
			synctest.Wait()
			return ch
		}
		owner, stop := context.WithCancel(t.Context())
		first := run(owner, "AAAA")
		waiter, drop := context.WithCancel(t.Context())
		canceled := run(waiter, "AAAA")
		retry := run(t.Context(), "AAAA")
		require.Equal(t, int32(1), calls.Load())
		drop()
		require.ErrorIs(t, (<-canceled).item.err, context.Canceled)
		stop()
		require.ErrorIs(t, (<-first).item.err, context.Canceled)
		synctest.Wait()
		require.Equal(t, int32(2), calls.Load())
		shared := run(t.Context(), "BBBB")
		peer := run(t.Context(), "BBBB")
		close(finish)
		require.NoError(t, (<-retry).item.err)
		require.NoError(t, (<-shared).item.err)
		got := <-peer
		require.NoError(t, got.item.err)
		require.NotNil(t, got.item.image)
		assert.Equal(t, 1, got.stats.Coalesced)
		assert.Equal(t, int32(3), calls.Load())
	})
}
