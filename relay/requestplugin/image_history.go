package requestplugin

import (
	"container/list"
	"crypto/sha256"
	"fmt"
	"strings"
	"sync"
	"time"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
)

// Only remember which rule produced the historical representation. No
// original payloads, client identifiers or JSON paths leave the request.
// The separately bounded encoder cache can evict a result at any time.
const maxImageDecisions = 8192

type imageHistory struct {
	mu      sync.Mutex
	entries map[[32]byte]*imageDecision
	order   list.List
}
type imageDecision struct {
	key     [32]byte
	encode  bool
	expires time.Time
}

// Bind to the verified conversation, credential and selected plugin instance.
// Keep this independent of item offset, which may change after compaction.
func (c *imageResultCache) chooseRepresentation(key [32]byte, above bool) (*imageDecision, bool, bool) {
	history := &c.history
	history.mu.Lock()
	defer history.mu.Unlock()
	now := time.Now()
	if history.entries == nil {
		history.entries = make(map[[32]byte]*imageDecision)
	}
	for head := history.order.Front(); head != nil; head = history.order.Front() {
		d := head.Value.(*imageDecision)
		if now.Before(d.expires) {
			break
		}
		delete(history.entries, d.key)
		history.order.Remove(head)
	}
	if prior := history.entries[key]; prior != nil {
		return prior, prior.encode, false
	}
	if history.order.Len() >= maxImageDecisions {
		oldest := history.order.Remove(history.order.Front()).(*imageDecision)
		delete(history.entries, oldest.key)
	}
	d := &imageDecision{key: key, encode: above, expires: now.Add(c.ttl)}
	history.entries[key] = d
	history.order.PushBack(d)
	return d, above, true
}

type imagePolicyBatch struct {
	history *imageHistory
	// Selection is request-local. Workers never read a shared entry unlocked.
	allowed []bool
	fresh   map[int]*imageDecision
}

// Images processed for the first time above the threshold only retain an
// encoded policy if the validated plugin result actually replaced the image.
// Optional failure, no gain and the plugin's effect cap all preserve originals.
func (batch *imagePolicyBatch) finish(changed []relaycommon.RequestPluginMediaChange) {
	if len(batch.fresh) == 0 {
		return
	}
	batch.history.mu.Lock()
	defer batch.history.mu.Unlock()
	for _, d := range batch.fresh {
		d.encode = false
	}
	for _, change := range changed {
		if d := batch.fresh[change.Index]; d != nil {
			d.encode = true
		}
	}
}

func (batch *imagePolicyBatch) prepare(cache *imageResultCache, call Call, instance, version string, config []byte, media []inlineMedia, stats *relaycommon.ImageCompressionStats, above bool) bool {
	if len(media) == 0 {
		return above
	}
	batch.history = &cache.history
	batch.allowed = make([]bool, len(media))
	prefix := sha256.Sum256([]byte(fmt.Sprintf("representation.v1/%x/%q/%q/%q/%q/%x", call.imageScope, call.Model, call.UpstreamModel, instance, version, sha256.Sum256(config))))
	run := above
	// The built-in compressor emits at most 32 effects. Limit bookkeeping
	// even for untrusted bodies with a very large count of tiny attachments.
	tracked := 0
	for i := range media {
		m := &media[i]
		batch.allowed[i] = above
		if m.preserveImage {
			continue
		}
		if tracked >= 128 || len(m.mime) > 128 || !strings.HasPrefix(strings.ToLower(m.mime), "image/") || len(m.data) == 0 || m.size() > maxReencodeBytes {
			continue
		}
		tracked++
		key := sha256.Sum256([]byte(fmt.Sprintf("%x/%q/%x", prefix, m.mime, m.digest())))
		decision, encode, fresh := cache.chooseRepresentation(key, above)
		if fresh && above {
			if batch.fresh == nil {
				batch.fresh = make(map[int]*imageDecision)
			}
			batch.fresh[i] = decision
		}
		if encode && !above {
			stats.PreservedEncoding++
		}
		if !encode && above {
			stats.PreservedOriginal++
		}
		batch.allowed[i] = encode
		run = run || encode
	}
	return run
}
