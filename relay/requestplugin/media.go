package requestplugin

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/MoeForge/moego/webp"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/requestpatch"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/tidwall/gjson"
	"golang.org/x/image/draw"
	"golang.org/x/image/riff"
	"golang.org/x/image/vp8"
	"golang.org/x/image/vp8l"
	_ "golang.org/x/image/webp"
	"golang.org/x/sync/semaphore"
)

// Limits of media.reencode.
const (
	maxReencodeBytes  = 20 << 20
	maxReencodePixels = 40_000_000
)

type imageReencodePool struct {
	slots  *semaphore.Weighted
	encode func(context.Context, inlineMedia, requestpatch.Effect) (*encodedImage, error)
	cache  *imageResultCache
}

// Read the process limit after startup has loaded .env.
var processImageEncoders = sync.OnceValue(func() *imageReencodePool {
	limit := common.GetEnvOrDefault("IMAGE_REENCODE_CONCURRENCY", 0)
	if limit <= 0 {
		limit = min(4, runtime.GOMAXPROCS(0))
	}
	cacheMiB := common.GetEnvOrDefault("IMAGE_REENCODE_CACHE_MIB", 128)
	return &imageReencodePool{
		slots:  semaphore.NewWeighted(int64(limit)),
		encode: reencodeMedia,
		cache:  newImageResultCache(int64(min(max(cacheMiB, 0), 4096))<<20, 5*time.Minute),
	}
})

// inlineMedia is one inline media string of a JSON body: a base64 data URL,
// or the data of a Claude base64 source, a Gemini inline data part or a chat
// input_audio part, whose mime type or audio format is a sibling member.
type inlineMedia struct {
	// path is the JSON Pointer of the media string.
	path string
	// mimePath is the JSON Pointer of the sibling mime type member; empty
	// for a data URL and for input_audio.
	mimePath string
	mime     string
	// data is the base64 payload.
	data string
	sha  [32]byte // request-local; only set by the trusted image compressor
	// filename is the sibling filename member of a chat or Responses file.
	filename string
	// audio marks input_audio data, whose format names its mime type.
	audio         bool
	preserveImage bool // Keep explicit original detail and file references intact.
}

// size is the decoded byte length of the payload.
func (m inlineMedia) size() int {
	return len(m.data)*3/4 - strings.Count(m.data[max(0, len(m.data)-2):], "=")
}

// dimensions reads the pixel size of an image from its header; zero when the
// media is not an image the host decodes.
func (m inlineMedia) dimensions() (int, int) {
	if !strings.HasPrefix(m.mime, "image/") {
		return 0, 0
	}
	config, _, err := image.DecodeConfig(base64.NewDecoder(base64.StdEncoding, strings.NewReader(m.data)))
	if err != nil {
		return 0, 0
	}
	return config.Width, config.Height
}

// scanMedia finds the inline media of a JSON body and returns the body with
// each media string replaced by "[media:N]", the view a stage hook reads.
func scanMedia(body []byte) ([]byte, []inlineMedia) {
	if !mayContainMedia(body) {
		return body, nil
	}
	var view bytes.Buffer
	// Reserve space for the text view, not another copy of the original
	// images. This estimate only sizes the buffer. walkMedia still handles
	// escaped strings and identifies the actual media in the parsed JSON.
	capacity := len(body)
	if capacity >= 1<<20 {
		for rest := body; len(rest) > 0; {
			_, payload, found := bytes.Cut(rest, []byte(";base64,"))
			if !found {
				break
			}
			end := bytes.IndexByte(payload, '"')
			if end < 0 {
				break
			}
			capacity -= max(0, end-32)
			rest = payload[end+1:]
		}
	}
	view.Grow(capacity)
	var media []inlineMedia
	walkMedia(gjson.ParseBytes(body), "", "", mediaView{&view}, &media)
	if len(media) == 0 {
		return body, nil
	}
	return view.Bytes(), media
}

func mayContainMedia(body []byte) bool {
	return bytes.Contains(body, []byte("base64")) || bytes.Contains(body, []byte("nlineData")) || bytes.Contains(body, []byte("nline_data")) || bytes.Contains(body, []byte("input_audio"))
}

// Below the threshold only look for images. Avoid copying the JSON body or
// building a JS view of a potentially multi-megabyte conversation.
// The borrowed strings are consumed synchronously, before body can change.
func historyMedia(body []byte) []inlineMedia {
	if !mayContainMedia(body) {
		return nil
	}
	raw := unsafe.String(unsafe.SliceData(body), len(body))
	var media []inlineMedia
	walkMedia(gjson.Parse(raw), "", "", mediaView{}, &media)
	return media
}

type mediaView struct{ buf *bytes.Buffer }

func (v mediaView) put(b byte) {
	if v.buf != nil {
		v.buf.WriteByte(b)
	}
}
func (v mediaView) write(s string) {
	if v.buf != nil {
		v.buf.WriteString(s)
	}
}

func walkMedia(value gjson.Result, pointer, key string, view mediaView, media *[]inlineMedia) {
	switch {
	case value.IsObject():
		mimeMember := ""
		if value.Get("type").Str == "base64" && value.Get("media_type").Type == gjson.String {
			mimeMember = "media_type"
		} else if key == "inlineData" || key == "inline_data" {
			for _, name := range []string{"mimeType", "mime_type"} {
				if value.Get(name).Type == gjson.String {
					mimeMember = name
				}
			}
		} else if key == "input_audio" && value.Get("format").Type == gjson.String {
			mimeMember = "format"
		}
		view.put('{')
		first := true
		own := len(*media)
		filename := ""
		preserveImage := false
		value.ForEach(func(name, member gjson.Result) bool {
			if !first {
				view.put(',')
			}
			first = false
			view.write(name.Raw)
			view.put(':')
			memberPointer := pointer + "/" + escapePointer(name.String())
			if mimeMember != "" && name.String() == "data" && member.Type == gjson.String {
				item := inlineMedia{path: memberPointer, mimePath: pointer + "/" + mimeMember, mime: value.Get(mimeMember).Str, data: member.Str}
				if mimeMember == "format" {
					item.mimePath, item.mime, item.audio = "", "audio/"+strings.ToLower(item.mime), true
				}
				writePlaceholder(view, media, item)
				return true
			}
			switch name.Str {
			case "detail":
				if member.Str != "high" && member.Str != "auto" && member.Str != "low" {
					preserveImage = true
				}
			case "file_id", "file_url":
				preserveImage = true
			}
			if name.String() == "filename" && member.Type == gjson.String {
				filename = member.Str
			}
			walkMedia(member, memberPointer, name.String(), view, media)
			return true
		})
		view.put('}')
		// A file's name is a sibling of its data URL.
		for index := own; (filename != "" || preserveImage) && index < len(*media); index++ {
			if item := &(*media)[index]; strings.LastIndexByte(item.path, '/') == len(pointer) && strings.HasPrefix(item.path, pointer) {
				item.filename = filename
				item.preserveImage = preserveImage && item.path == pointer+"/image_url"
			}
		}
	case value.IsArray():
		view.put('[')
		index := 0
		value.ForEach(func(_, item gjson.Result) bool {
			if index > 0 {
				view.put(',')
			}
			walkMedia(item, fmt.Sprintf("%s/%d", pointer, index), "", view, media)
			index++
			return true
		})
		view.put(']')
	case value.Type == gjson.String:
		if header, data, found := strings.Cut(value.Str, ","); found && strings.HasPrefix(header, "data:") && strings.HasSuffix(header, ";base64") {
			mime, _, _ := strings.Cut(strings.TrimPrefix(header, "data:"), ";")
			writePlaceholder(view, media, inlineMedia{path: pointer, mime: mime, data: data})
			return
		}
		view.write(value.Raw)
	default:
		view.write(value.Raw)
	}
}

func writePlaceholder(view mediaView, media *[]inlineMedia, item inlineMedia) {
	if view.buf != nil {
		fmt.Fprintf(view.buf, `"[media:%d]"`, len(*media))
	}
	*media = append(*media, item)
}

func escapePointer(token string) string {
	return strings.ReplaceAll(strings.ReplaceAll(token, "~", "~0"), "/", "~1")
}

type mediaReencodeResult struct {
	image *encodedImage
	err   error
}

// reencode returns one result per effect, in the order the plugin supplied.
// Each request waits for only its next image so other requests can take a turn.
func (p *imageReencodePool) reencode(ctx context.Context, media []inlineMedia, effects []requestpatch.Effect, publish func(int, *encodedImage)) []mediaReencodeResult {
	results := make([]mediaReencodeResult, len(effects))
	admission, stop := context.WithCancel(ctx)
	defer stop()
	var workers sync.WaitGroup
	for i, effect := range effects {
		item := media[effect.Media]
		if item.size() > maxReencodeBytes {
			if publish != nil {
				publish(i, nil)
			}
			continue
		}
		if err := p.slots.Acquire(admission, 1); err != nil {
			results[i].err = err
			// Unstarted images may already have another request waiting.
			if publish != nil {
				for j := i; j < len(effects); j++ {
					publish(j, nil)
				}
			}
			break
		}
		result := &results[i]
		encode := func() {
			defer func() {
				if recover() != nil {
					result.err = fmt.Errorf("media %s cannot be encoded", item.path)
				}
				if result.err == nil {
					result.err = ctx.Err()
				}
				if result.err != nil {
					result.image = nil
					// Stop admitting work. Earlier images finish so their errors
					// are still reported in effect order.
					stop()
				}
				p.slots.Release(1)
				if publish != nil {
					publish(i, result.image)
				}
			}()
			result.image, result.err = p.encode(ctx, item, effect)
		}
		if i == len(effects)-1 {
			encode()
		} else {
			workers.Go(encode)
		}
	}
	workers.Wait()
	return results
}

// The reusable result contains no input paths, original data, request or
// audit pointers. An empty value records a successful no-op. A nil pointer
// means a failed or unattempted job and must never enter the cache.
type encodedImage struct {
	mime, data    string
	before, after int
}

// reencodeMedia decodes and converts one image independently of its position.
func reencodeMedia(ctx context.Context, item inlineMedia, effect requestpatch.Effect) (*encodedImage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	raw, err := base64.StdEncoding.DecodeString(item.data)
	if err != nil {
		return nil, fmt.Errorf("media %s is not valid base64", item.path)
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("media %s is not a jpeg, png, gif or webp image", item.path)
	}
	if int64(config.Width)*int64(config.Height) > maxReencodePixels || format == "gif" && gifAnimated(raw) {
		return &encodedImage{}, nil
	}
	// With a VP8X chunk the size read above is the canvas the chunk declares,
	// while the decoder decodes the frame at its own size: the two must agree
	// for the pixel bound to hold.
	if format == "webp" {
		if width, height, err := webpFrameSize(raw); err != nil || width != config.Width || height != config.Height {
			return nil, fmt.Errorf("media %s cannot be decoded", item.path)
		}
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("media %s cannot be decoded", item.path)
	}
	bounds := img.Bounds()
	if longest := max(bounds.Dx(), bounds.Dy()); effect.MaxSide > 0 && longest > effect.MaxSide {
		width := max(1, bounds.Dx()*effect.MaxSide/longest)
		height := max(1, bounds.Dy()*effect.MaxSide/longest)
		scaled := image.NewNRGBA(image.Rect(0, 0, width, height))
		draw.CatmullRom.Scale(scaled, scaled.Bounds(), img, bounds, draw.Src, nil)
		img = scaled
	}
	opaque, known := img.(interface{ Opaque() bool })
	transparent := !known || !opaque.Opaque()
	target := effect.Format
	if target == "auto" {
		target = "jpeg"
		if transparent {
			target = "png"
		}
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	var encoded bytes.Buffer
	switch target {
	case "jpeg":
		if transparent {
			canvas := image.NewRGBA(img.Bounds())
			draw.Draw(canvas, canvas.Bounds(), image.White, image.Point{}, draw.Src)
			draw.Draw(canvas, canvas.Bounds(), img, img.Bounds().Min, draw.Over)
			img = canvas
		} else if opaqueImage, ok := img.(*image.NRGBA); ok {
			// For alpha 255 the premultiplied and straight bytes are identical.
			// Give jpeg.Encode its RGBA fast path without allocating another
			// canvas or calling Image.At and boxing a color for every pixel.
			img = &image.RGBA{Pix: opaqueImage.Pix, Stride: opaqueImage.Stride, Rect: opaqueImage.Rect}
		}
		quality := effect.Quality
		if quality == 0 {
			quality = jpeg.DefaultQuality
		}
		err = jpeg.Encode(&encoded, img, &jpeg.Options{Quality: quality})
	case "png":
		err = png.Encode(&encoded, img)
	case "webp":
		err = webp.Encode(&encoded, img)
	default:
		return nil, fmt.Errorf("format %q is not supported", effect.Format)
	}
	if err != nil {
		return nil, fmt.Errorf("media %s cannot be encoded as %s", item.path, target)
	}
	if encoded.Len() >= len(raw) {
		return &encodedImage{}, nil
	}

	return &encodedImage{mime: "image/" + target, data: base64.StdEncoding.EncodeToString(encoded.Bytes()), before: len(raw), after: encoded.Len()}, nil
}

// patch binds the immutable result to this occurrence only. A duplicate can
// be a data URL in one turn and a separate data/MIME pair in another.
func (img *encodedImage) patch(item inlineMedia, index int) ([]requestpatch.Operation, *relaycommon.RequestPluginMediaChange, error) {
	if img == nil || img.data == "" {
		return nil, nil, nil
	}
	payload := img.data
	if item.mimePath == "" {
		payload = "data:" + img.mime + ";base64," + payload
	}
	value, err := common.Marshal(payload)
	if err != nil {
		return nil, nil, err
	}
	ops := []requestpatch.Operation{{Op: "replace", Path: item.path, Value: value}}
	if item.mimePath != "" {
		mimeValue, err := common.Marshal(img.mime)
		if err != nil {
			return nil, nil, err
		}
		ops = append(ops, requestpatch.Operation{Op: "replace", Path: item.mimePath, Value: mimeValue})
	}
	return ops, &relaycommon.RequestPluginMediaChange{
		Index:    index,
		From:     relaycommon.RequestPluginMediaForm{Mime: strings.Clone(item.mime), Bytes: img.before},
		To:       relaycommon.RequestPluginMediaForm{Mime: img.mime, Bytes: img.after},
		Lossless: img.mime != "image/jpeg",
	}, nil
}

// webpFrameSize reads the size of a WebP image's frame from the header of
// its first VP8 or VP8L chunk.
func webpFrameSize(data []byte) (int, int, error) {
	_, chunks, err := riff.NewReader(bytes.NewReader(data))
	if err != nil {
		return 0, 0, err
	}
	for {
		id, length, chunk, err := chunks.Next()
		if err != nil {
			return 0, 0, err
		}
		switch id {
		case riff.FourCC{'V', 'P', '8', ' '}:
			decoder := vp8.NewDecoder()
			decoder.Init(chunk, int(length))
			header, err := decoder.DecodeFrameHeader()
			return header.Width, header.Height, err
		case riff.FourCC{'V', 'P', '8', 'L'}:
			config, err := vp8l.DecodeConfig(chunk)
			return config.Width, config.Height, err
		}
	}
}

// gifAnimated reports a GIF with more than one image. It walks the block
// structure without decoding any pixels.
func gifAnimated(data []byte) bool {
	if len(data) < 13 {
		return false
	}
	position := 13
	if data[10]&0x80 != 0 {
		position += 3 << (data[10]&7 + 1)
	}
	frames := 0
	for position < len(data) {
		switch data[position] {
		case 0x21: // extension: introducer and label, then data sub-blocks
			position += 2
		case 0x2C: // image descriptor
			if frames++; frames > 1 {
				return true
			}
			if position+10 > len(data) {
				return false
			}
			flags := data[position+9]
			position += 10
			if flags&0x80 != 0 {
				position += 3 << (flags&7 + 1)
			}
			position++ // LZW minimum code size
		default: // trailer
			return false
		}
		for position < len(data) && data[position] != 0 {
			position += int(data[position]) + 1
		}
		position++
	}
	return false
}
