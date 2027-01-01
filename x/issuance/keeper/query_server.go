package keeper

import (
	"context"
	"errors"

	"cosmossdk.io/collections"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/node/x/issuance/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

const (
	defaultPage = uint32(50)
	maxPage     = uint32(200)
)

type queryServer struct {
	types.UnimplementedQueryServer
	k Keeper
}

func NewQueryServerImpl(k Keeper) types.QueryServer { return &queryServer{k: k} }

func (q *queryServer) Params(ctx context.Context, _ *types.QueryParamsRequest) (*types.QueryParamsResponse, error) {
	params, err := q.k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	meta, err := q.k.ParamsMeta.Get(ctx)
	if err != nil {
		return nil, err
	}
	return &types.QueryParamsResponse{Params: params, Meta: meta}, nil
}

func (q *queryServer) Status(ctx context.Context, _ *types.QueryStatusRequest) (*types.QueryStatusResponse, error) {
	supply := q.k.deps.Bank.GetSupply(ctx, q.k.denom(ctx))
	if !supply.Amount.IsUint64() {
		return nil, status.Error(codes.Internal, "the supply is outside uint64")
	}
	response := &types.QueryStatusResponse{Denom: supply.Denom, Supply: shared.NewAmount(supply.Amount.Uint64())}
	var err error
	if response.Totals, err = q.k.Totals.Get(ctx); err != nil {
		return nil, err
	}
	expected, err := expectedSupply(response.Totals)
	if err != nil {
		return nil, err
	}
	response.Balanced = supply.Amount.Equal(expected)
	if response.Pause, err = q.k.Pause.Get(ctx); err != nil {
		return nil, err
	}
	if response.DayUsage, err = q.k.today(ctx); err != nil {
		return nil, err
	}
	return response, nil
}

// Mint also finds a mint whose reference has other separators: it is the one for which
// the chain would refuse this reference.
func (q *queryServer) Mint(ctx context.Context, req *types.QueryMintRequest) (*types.QueryMintResponse, error) {
	if req == nil {
		return nil, errEmptyRequest
	}
	sequence, err := q.k.MintByDeposit.Get(ctx, types.DepositKey(req.DepositReference))
	if errors.Is(err, collections.ErrNotFound) {
		return nil, status.Errorf(codes.NotFound, "deposit %q was not minted", req.DepositReference)
	}
	if err != nil {
		return nil, err
	}
	mint, err := q.k.Mints.Get(ctx, sequence)
	return &types.QueryMintResponse{Mint: mint}, err
}

func (q *queryServer) Mints(ctx context.Context, req *types.QueryMintsRequest) (*types.QueryMintsResponse, error) {
	if req == nil {
		return nil, errEmptyRequest
	}
	mints, next, err := page(req.Limit, func(visit func(uint64) (bool, error)) error {
		return q.k.Mints.Walk(ctx, new(collections.Range[uint64]).StartExclusive(req.StartAfter),
			func(sequence uint64, _ types.MintRecord) (bool, error) { return visit(sequence) })
	}, func(sequence uint64) (types.MintRecord, error) { return q.k.Mints.Get(ctx, sequence) })
	return &types.QueryMintsResponse{Mints: mints, Next: next}, err
}

func (q *queryServer) Burn(ctx context.Context, req *types.QueryBurnRequest) (*types.QueryBurnResponse, error) {
	if req == nil {
		return nil, errEmptyRequest
	}
	burn, err := q.k.burn(ctx, req.Sequence)
	if errors.Is(err, types.ErrNotFound) {
		return nil, status.Error(codes.NotFound, err.Error())
	}
	return &types.QueryBurnResponse{Burn: burn}, err
}

func (q *queryServer) Burns(ctx context.Context, req *types.QueryBurnsRequest) (*types.QueryBurnsResponse, error) {
	if req == nil {
		return nil, errEmptyRequest
	}
	burns, next, err := q.burns(ctx, req.Limit, func(visit func(uint64) (bool, error)) error {
		return q.k.Burns.Walk(ctx, new(collections.Range[uint64]).StartExclusive(req.StartAfter),
			func(sequence uint64, _ types.BurnRecord) (bool, error) { return visit(sequence) })
	})
	return &types.QueryBurnsResponse{Burns: burns, Next: next}, err
}

func (q *queryServer) BurnsByAddress(ctx context.Context, req *types.QueryBurnsByAddressRequest) (*types.QueryBurnsByAddressResponse, error) {
	if req == nil {
		return nil, errEmptyRequest
	}
	if _, err := types.ParseAddress("burner_address", req.BurnerAddress); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	burns, next, err := q.burns(ctx, req.Limit, func(visit func(uint64) (bool, error)) error {
		return q.k.BurnsByAddress.Walk(ctx, collections.NewPrefixedPairRange[string, uint64](req.BurnerAddress).StartExclusive(req.StartAfter),
			func(key addressKey) (bool, error) { return visit(key.K2()) })
	})
	return &types.QueryBurnsByAddressResponse{Burns: burns, Next: next}, err
}

func (q *queryServer) BurnByReference(ctx context.Context, req *types.QueryBurnByReferenceRequest) (*types.QueryBurnByReferenceResponse, error) {
	if req == nil {
		return nil, errEmptyRequest
	}
	if _, err := types.ParseAddress("burner_address", req.BurnerAddress); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	sequence, err := q.k.BurnByWithdrawal.Get(ctx, collections.Join(req.BurnerAddress, req.WithdrawalReference))
	if errors.Is(err, collections.ErrNotFound) {
		return nil, status.Errorf(codes.NotFound, "%s made no burn with %q", req.BurnerAddress, req.WithdrawalReference)
	}
	if err != nil {
		return nil, err
	}
	burn, err := q.k.Burns.Get(ctx, sequence)
	return &types.QueryBurnByReferenceResponse{Burn: burn}, err
}

func (q *queryServer) BurnsByDay(ctx context.Context, req *types.QueryBurnsByDayRequest) (*types.QueryBurnsByDayResponse, error) {
	if req == nil {
		return nil, errEmptyRequest
	}
	burns, next, err := q.burns(ctx, req.Limit, func(visit func(uint64) (bool, error)) error {
		return q.k.BurnsByDay.Walk(ctx, collections.NewPrefixedPairRange[uint64, uint64](req.Day).StartExclusive(req.StartAfter),
			func(key dayKey) (bool, error) { return visit(key.K2()) })
	})
	return &types.QueryBurnsByDayResponse{Burns: burns, Next: next}, err
}

var errEmptyRequest = status.Error(codes.InvalidArgument, "empty request")

func (q *queryServer) burns(ctx context.Context, limit uint32, walk func(func(uint64) (bool, error)) error) ([]types.BurnRecord, uint64, error) {
	return page(limit, walk, func(sequence uint64) (types.BurnRecord, error) { return q.k.Burns.Get(ctx, sequence) })
}

// page reads the first rows walk visits. next is set only when a further one exists.
func page[T any](limit uint32, walk func(visit func(uint64) (bool, error)) error, read func(uint64) (T, error)) (rows []T, next uint64, err error) {
	if limit == 0 {
		limit = defaultPage
	}
	if limit > maxPage {
		return nil, 0, status.Errorf(codes.InvalidArgument, "limit must be at most %d", maxPage)
	}
	var sequences []uint64
	err = walk(func(sequence uint64) (bool, error) {
		if uint32(len(sequences)) == limit {
			next = sequences[limit-1]
			return true, nil
		}
		sequences = append(sequences, sequence)
		return false, nil
	})
	if err != nil {
		return nil, 0, err
	}
	for _, sequence := range sequences {
		row, err := read(sequence)
		if err != nil {
			return nil, 0, err
		}
		rows = append(rows, row)
	}
	return rows, next, nil
}
