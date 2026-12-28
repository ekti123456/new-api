package imagewire

import (
	"os"
	"strconv"
	"time"
)

const Lifetime = 15 * time.Minute

// A zero limit stops accepting new references. Existing senders still get
// a pre-dispatch miss and can return to the normal JSON path.
func ConfiguredCache() *Cache {
	size := 256
	if raw, ok := os.LookupEnv("ACCODE_IMAGE_CACHE_MIB"); ok {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || n > 4096 {
			return nil
		}
		size = n
	}
	return NewCache(int64(size)<<20, Lifetime)
}
