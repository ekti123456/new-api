// Command usage-review joins two local, minimal JSONL exports. It has no
// database, network or billing client. See README.md for the projections.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"

	"github.com/QuantumNous/new-api/common"
)

// Rows contain no credentials, messages, account IDs or original request IDs.
// The stable row number distinguishes a duplicated export from a second entry.
type receipt struct {
	ID       string `json:"id"`
	Row      int64  `json:"row_id"`
	Terminal string `json:"terminal"`
	Source   string `json:"usage_source"`
	State    string `json:"settlement"`
	Input    *int64 `json:"input"`
	Output   *int64 `json:"output"`
	Cached   *int64 `json:"cached"`
	Start    int64  `json:"drain_start_ms"`
	End      int64  `json:"drain_end_ms"`
}

type operation struct {
	mainRows, gatewayRows int
	main, api             *receipt
	receipts, settlements int
}

type review struct {
	ID          string `json:"id"`
	Reason      string `json:"reason"`
	MainRows    int    `json:"main_rows"`
	GatewayRows int    `json:"gateway_rows"`
	Confirmed   int    `json:"main_receipts"`
	Settlements int    `json:"gateway_consume_rows"`
	MainDelay   *int64 `json:"main_drain_ms,omitempty"`
	APIDelay    *int64 `json:"gateway_drain_ms,omitempty"`
}

func duration(r *receipt) *int64 {
	if r == nil || r.Start <= 0 || r.End < r.Start {
		return nil
	}
	n := r.End - r.Start
	return &n
}

func (r *receipt) confirmed() bool {
	return r != nil && r.Source == "upstream" && (r.Terminal == "response.completed" || r.Terminal == "response.done" || r.Terminal == "response.incomplete")
}

func (r *receipt) hasCounts() bool {
	return r != nil && r.Input != nil && r.Output != nil && r.Cached != nil && *r.Input >= 0 && *r.Output >= 0 && *r.Cached >= 0 && *r.Cached <= *r.Input
}

func (op *operation) reason() string {
	switch {
	case op.settlements > 1:
		return "multiple_consume_rows"
	case op.receipts > 1:
		return "multiple_confirmed_receipts"
	case op.mainRows == 0:
		return "missing_main"
	case op.gatewayRows == 0:
		return "missing_gateway"
	case op.settlements == 0:
		return "gateway_error_only"
	case op.api.State == "settlement_failed":
		return "settlement_failed"
	case op.api.State == "pending_usage" || op.api.State == "no_receipt":
		if op.receipts > 0 {
			return "main_receipt_pending_at_gateway"
		}
		return "usage_pending"
	case op.api.State != "settled" || !op.api.confirmed() || !op.main.confirmed():
		return "unconfirmed"
	case !op.main.hasCounts() || !op.api.hasCounts():
		return "incomplete_counts"
	case *op.main.Input != *op.api.Input || *op.main.Output != *op.api.Output || *op.main.Cached != *op.api.Cached:
		return "usage_mismatch"
	case (op.main.Terminal == "response.incomplete") != (op.api.Terminal == "response.incomplete"):
		return "terminal_mismatch"
	}
	return ""
}

var reviewID = regexp.MustCompile(`^[0-9a-f]{64}$`)

func collect(reader io.Reader, mainSide bool, groups map[string]*operation) error {
	scanner := bufio.NewScanner(reader)
	seen := make(map[int64]string)
	line := 0
	for scanner.Scan() {
		line++
		var r receipt
		if common.Unmarshal(scanner.Bytes(), &r) != nil || !reviewID.MatchString(r.ID) || r.Row <= 0 {
			return fmt.Errorf("invalid review row at line %d", line)
		}
		if (mainSide && r.State != "") || (!mainSide && r.State == "") {
			return fmt.Errorf("wrong or missing settlement source at line %d", line)
		}
		encoded, err := common.Marshal(r)
		if err != nil {
			return err
		}
		if previous, dup := seen[r.Row]; dup {
			if previous != string(encoded) {
				return fmt.Errorf("inconsistent repeated row at line %d", line)
			}
			continue
		}
		seen[r.Row] = string(encoded)
		op := groups[r.ID]
		if op == nil {
			op = &operation{}
			groups[r.ID] = op
		}
		if mainSide {
			op.mainRows++
			if r.confirmed() {
				op.receipts++
				op.main = &r
			}
		} else {
			op.gatewayRows++
			if r.State != "error_log" {
				op.settlements++
				op.api = &r
			}
		}
	}
	return scanner.Err()
}

func reconcile(mainInput, apiInput io.Reader, w io.Writer) error {
	groups := make(map[string]*operation)
	if err := collect(mainInput, true, groups); err != nil {
		return fmt.Errorf("main: %w", err)
	}
	if err := collect(apiInput, false, groups); err != nil {
		return fmt.Errorf("gateway: %w", err)
	}
	if len(groups) == 0 {
		return fmt.Errorf("no linked records in either export")
	}
	ids := make([]string, 0, len(groups))
	for id := range groups {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		op := groups[id]
		reason := op.reason()
		if reason == "" {
			continue
		}
		row := review{ID: id, Reason: reason, MainRows: op.mainRows, GatewayRows: op.gatewayRows, Confirmed: op.receipts, Settlements: op.settlements}
		if op.receipts == 1 {
			row.MainDelay = duration(op.main)
		}
		if op.settlements == 1 {
			row.APIDelay = duration(op.api)
		}
		data, err := common.Marshal(row)
		if err != nil {
			return err
		}
		if _, err = w.Write(append(data, '\n')); err != nil {
			return err
		}
	}
	return nil
}

func run() error {
	mainPath := flag.String("main", "", "Codex2 usage JSONL")
	apiPath := flag.String("gateway", "", "New API usage JSONL")
	flag.Parse()
	if *mainPath == "" || *apiPath == "" || flag.NArg() != 0 {
		return fmt.Errorf("usage-review -main main.jsonl -gateway gateway.jsonl")
	}
	a, err := os.Open(*mainPath)
	if err != nil {
		return err
	}
	defer a.Close()
	b, err := os.Open(*apiPath)
	if err != nil {
		return err
	}
	defer b.Close()
	return reconcile(a, b, os.Stdout)
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
