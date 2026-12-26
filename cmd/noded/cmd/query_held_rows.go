package cmd

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strconv"

	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/client/flags"
	"github.com/cosmos/cosmos-sdk/types/kv"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protowire"

	shieldkeeper "github.com/TrueOpen/node/x/shield/keeper"
	shieldtypes "github.com/TrueOpen/node/x/shield/types"
	taskkeeper "github.com/TrueOpen/node/x/task/keeper"
	tasktypes "github.com/TrueOpen/node/x/task/types"
)

type heldRow struct {
	Module      string `json:"module"`
	Index       string `json:"index"`
	Key         string `json:"key"`
	Attempts    uint64 `json:"attempts"`
	RetryHeight uint64 `json:"retry_height,omitempty"`
	Stopped     bool   `json:"stopped"`
}

type failureCount struct {
	Name       string `json:"name"`
	Failures   uint64 `json:"failures"`
	LastHeight uint64 `json:"last_height"`
}

type heldRowsReport struct {
	Held     []heldRow      `json:"held"`
	Failures []failureCount `json:"failures"`
}

// subspaceQuery returns every row of a module store under a prefix.
type subspaceQuery func(store string, prefix []byte) ([]kv.Pair, error)

func queryHeldRowsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "held-rows",
		Short: "List the block queue rows that failed and wait for another attempt",
		Long: "List the rows of the task and shield block queues that failed and are held, and how often each\n" +
			"queue or step failed. A row whose queue moved it to a later height is counted but not listed. A row\n" +
			"that a message settled since it failed may still be listed; it is not tried again.\n\n" +
			"The answer is the current state of the node in one piece: --height has no effect and there are no\n" +
			"pages. Ask a query node, not a validator.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			clientCtx, err := client.GetClientQueryContext(cmd)
			if err != nil {
				return err
			}
			report, err := readHeldRows(func(store string, prefix []byte) ([]kv.Pair, error) {
				raw, _, err := clientCtx.QueryWithData(fmt.Sprintf("/store/%s/subspace", store), prefix)
				if err != nil {
					return nil, err
				}
				return decodePairs(raw)
			})
			if err != nil {
				return err
			}
			out, err := json.MarshalIndent(report, "", "  ")
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), string(out))
			return err
		},
	}
	flags.AddQueryFlagsToCmd(cmd)
	return cmd
}

// decodePairs reads the answer of a subspace query, a list of (key, value)
// messages whose generated type the store module keeps internal.
func decodePairs(raw []byte) ([]kv.Pair, error) {
	var pairs []kv.Pair
	err := eachBytesField(raw, func(number protowire.Number, message []byte) error {
		if number != 1 {
			return nil
		}
		pairs = append(pairs, kv.Pair{})
		return eachBytesField(message, func(number protowire.Number, field []byte) error {
			switch number {
			case 1:
				pairs[len(pairs)-1].Key = field
			case 2:
				pairs[len(pairs)-1].Value = field
			}
			return nil
		})
	})
	return pairs, err
}

func eachBytesField(raw []byte, visit func(protowire.Number, []byte) error) error {
	for len(raw) != 0 {
		number, kind, n := protowire.ConsumeTag(raw)
		if n < 0 {
			return protowire.ParseError(n)
		}
		if kind != protowire.BytesType {
			return fmt.Errorf("unexpected wire type %d", kind)
		}
		raw = raw[n:]
		field, n := protowire.ConsumeBytes(raw)
		if n < 0 {
			return protowire.ParseError(n)
		}
		raw = raw[n:]
		if err := visit(number, field); err != nil {
			return err
		}
	}
	return nil
}

func readHeldRows(query subspaceQuery) (heldRowsReport, error) {
	report := heldRowsReport{Held: []heldRow{}, Failures: []failureCount{}}
	hold := func(module, index, key string, attempts, retry uint64) {
		row := heldRow{Module: module, Index: index, Key: key, Attempts: attempts, RetryHeight: retry}
		if retry == math.MaxUint64 {
			row.RetryHeight, row.Stopped = 0, true
		}
		report.Held = append(report.Held, row)
	}
	for _, source := range []struct {
		store  string
		prefix []byte
		read   func(kv.Pair) error
	}{
		{tasktypes.StoreKey, tasktypes.SweepRowHoldsKey, func(pair kv.Pair) error {
			index, key, attempts, retry, err := taskkeeper.DecodeSweepRowHold(pair.Key, pair.Value)
			if err == nil {
				hold(tasktypes.ModuleName, index, hex.EncodeToString(key), attempts, retry)
			}
			return err
		}},
		{shieldtypes.StoreKey, shieldtypes.RefundHoldsPrefix, func(pair kv.Pair) error {
			queueID, attempts, retry, err := shieldkeeper.DecodeRefundHold(pair.Key, pair.Value)
			if err == nil {
				hold(shieldtypes.ModuleName, "pending_refunds", strconv.FormatUint(queueID, 10), attempts, retry)
			}
			return err
		}},
		{tasktypes.StoreKey, tasktypes.SweepFailureCountsKey, func(pair kv.Pair) error {
			name, failures, last, err := taskkeeper.DecodeSweepFailureCount(pair.Key, pair.Value)
			if err == nil {
				report.Failures = append(report.Failures, failureCount{name, failures, last})
			}
			return err
		}},
	} {
		pairs, err := query(source.store, source.prefix)
		if err != nil {
			return heldRowsReport{}, err
		}
		for _, pair := range pairs {
			if err := source.read(pair); err != nil {
				return heldRowsReport{}, fmt.Errorf("read a row of the %s store: %w", source.store, err)
			}
		}
	}
	return report, nil
}
