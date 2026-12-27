package app

import (
	"strings"
	"testing"
	"time"

	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/stretchr/testify/require"
)

type timeoutTx struct {
	sdk.Tx
	height uint64
	stamp  time.Time
}

func (t timeoutTx) GetTimeoutHeight() uint64       { return t.height }
func (t timeoutTx) GetTimeoutTimeStamp() time.Time { return t.stamp }

func TestNextBlockTimeoutDecorator(t *testing.T) {
	const committed = 100
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	base := sdk.Context{}.WithBlockHeader(cmtproto.Header{Height: committed, Time: now}).WithBlockHeight(committed)
	modes := map[string]struct {
		ctx      sdk.Context
		simulate bool
		mempool  bool
	}{
		"check":    {base.WithIsCheckTx(true), false, true},
		"recheck":  {base.WithIsReCheckTx(true), false, true},
		"execute":  {base, false, false},
		"simulate": {base.WithIsCheckTx(true), true, false},
	}
	for name, mode := range modes {
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				name           string
				tx             timeoutTx
				mempool, block error // want in the mempool, and otherwise
			}{
				{"none", timeoutTx{}, nil, nil},
				{"unix zero stamp", timeoutTx{stamp: time.Unix(0, 0)}, nil, nil},
				{"past height", timeoutTx{height: committed - 1}, sdkerrors.ErrTxTimeoutHeight, sdkerrors.ErrTxTimeoutHeight},
				{"this height", timeoutTx{height: committed}, sdkerrors.ErrTxTimeoutHeight, nil},
				{"next height", timeoutTx{height: committed + 1}, nil, nil},
				{"past stamp", timeoutTx{stamp: now.Add(-time.Second)}, sdkerrors.ErrTxTimeout, sdkerrors.ErrTxTimeout},
				{"stamp inside the margin", timeoutTx{stamp: now.Add(minMempoolTimeoutMargin - 1)}, sdkerrors.ErrTxTimeout, nil},
				{"stamp at the margin", timeoutTx{stamp: now.Add(minMempoolTimeoutMargin)}, nil, nil},
			} {
				want := tc.block
				if mode.mempool {
					want = tc.mempool
				}
				called := false
				_, err := newNextBlockTimeoutDecorator().AnteHandle(mode.ctx, tc.tx, mode.simulate,
					func(ctx sdk.Context, _ sdk.Tx, _ bool) (sdk.Context, error) { called = true; return ctx, nil })
				if want == nil {
					require.NoError(t, err, tc.name)
				} else {
					require.ErrorIs(t, err, want, tc.name)
				}
				require.Equal(t, want == nil, called, tc.name)
				if want == sdkerrors.ErrTxTimeoutHeight {
					require.True(t, strings.HasPrefix(err.Error(), "block height: 100, timeout height: "), "%s: %v", tc.name, err)
				}
			}
		})
	}
}
