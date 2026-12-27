package main

import (
	"bytes"
	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
)

func TestReadOnlyReconciliation(t *testing.T) {
	id := strings.Repeat("a", 64)
	rec := `{"id":"` + id + `","row_id":1,"terminal":"response.completed","usage_source":"upstream","input":18,"output":1,"cached":0,"drain_start_ms":100,"drain_end_ms":130}` + "\n"
	charge := strings.Replace(rec, `"row_id":1`, `"row_id":1,"settlement":"settled"`, 1)
	errorLog := `{"id":"` + id + `","row_id":2,"settlement":"error_log"}` + "\n"
	delayed := `{"id":"` + id + `","row_id":3,"settlement":"pending_usage","usage_source":"missing","input":0,"output":0,"cached":0}` + "\n"
	for _, tt := range []struct{ name, first, second, why string }{
		{"success", rec, charge, ""},
		{"overlapping exports", rec + rec, charge + charge, ""},
		{"error then success", rec, errorLog + charge, ""},
		{"late receipt", rec, delayed, "main_receipt_pending_at_gateway"},
		{"only error", rec, errorLog, "gateway_error_only"},
		{"unmatched", rec, "", "missing_gateway"},
		{"no main", "", charge, "missing_main"},
		{"different counts", rec, strings.Replace(charge, `"cached":0`, `"cached":3`, 1), "usage_mismatch"},
		{"null read", rec, strings.Replace(charge, `"cached":0`, `"cached":null`, 1), "incomplete_counts"},
		{"failed settlement", rec, strings.Replace(charge, "settled", "settlement_failed", 1), "settlement_failed"},
		{"duplicate consumption", rec, charge + delayed, "multiple_consume_rows"},
		{"different physical receipts", rec + strings.Replace(rec, `"row_id":1`, `"row_id":4`, 1), charge, "multiple_confirmed_receipts"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var b bytes.Buffer
			require.NoError(t, reconcile(strings.NewReader(tt.first), strings.NewReader(tt.second), &b))
			if tt.why == "" {
				assert.Empty(t, b.String())
				return
			}
			var got review
			require.NoError(t, common.Unmarshal(b.Bytes(), &got))
			assert.Equal(t, tt.why, got.Reason)
			assert.Equal(t, id, got.ID)
			if got.Confirmed == 1 {
				require.NotNil(t, got.MainDelay)
				assert.EqualValues(t, 30, *got.MainDelay)
			}
			assert.NotContains(t, b.String(), `"input"`)
		})
	}
	for _, bad := range []string{`{"id":"private-text"}`, rec + strings.Replace(rec, `"cached":0`, `"cached":1`, 1), charge} {
		var out bytes.Buffer
		err := reconcile(strings.NewReader(bad), strings.NewReader(charge), &out)
		require.Error(t, err)
		assert.Empty(t, out.String())
		assert.NotContains(t, err.Error(), "private-text")
	}
}
