package common

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jinzhu/copier"
)

func DeepCopy[T any](src *T) (*T, error) {
	if src == nil {
		return nil, fmt.Errorf("copy source cannot be nil")
	}
	var dst T
	// RawMessage holds entire input histories, including inline images. Clone
	// its bytes in one pass. Reflection per byte costs millions of allocations
	// and sharing the backing array would allow one attempt to mutate a retry.
	err := copier.CopyWithOption(&dst, src, copier.Option{
		DeepCopy: true, IgnoreEmpty: true,
		Converters: []copier.TypeConverter{{
			SrcType: json.RawMessage(nil), DstType: json.RawMessage(nil),
			Fn: func(value any) (any, error) {
				return slices.Clone(value.(json.RawMessage)), nil
			},
		}},
	})
	if err != nil {
		return nil, err
	}
	return &dst, nil
}
