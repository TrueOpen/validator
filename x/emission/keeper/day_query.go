package keeper

import (
	"context"
	"errors"

	"cosmossdk.io/collections"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/node/x/emission/types"
	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	stakebooktypes "github.com/TrueOpen/node/x/stakebook/types"
)

const (
	defaultQueryDays = uint32(30)
	maxQueryDays     = uint32(200)
)

func queryLimit(limit uint32) (int, error) {
	if limit == 0 {
		limit = defaultQueryDays
	}
	if limit > maxQueryDays {
		return 0, status.Errorf(codes.InvalidArgument, "limit must be at most %d", maxQueryDays)
	}
	return int(limit), nil
}

func (q *queryServer) Bucket(ctx context.Context, _ *types.QueryBucketRequest) (*types.QueryBucketResponse, error) {
	bucket, err := q.k.Bucket.Get(ctx)
	if err != nil {
		return nil, err
	}
	vault, err := q.k.OverflowVault.Get(ctx)
	if err != nil {
		return nil, err
	}
	params, err := q.k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	standard, err := shared.ParseAmount(bucket.SupplySideStandard)
	if err != nil {
		return nil, err
	}
	return &types.QueryBucketResponse{
		Bucket: bucket, OverflowVault: vault,
		Capacity: shared.NewAmount(shared.SaturatingMulUint64(standard, uint64(params.BucketCapDays))),
	}, nil
}

func (q *queryServer) DayRecord(ctx context.Context, req *types.QueryDayRecordRequest) (*types.QueryDayRecordResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "empty request")
	}
	record, err := q.k.DayRecords.Get(ctx, req.Day)
	if errors.Is(err, collections.ErrNotFound) {
		return nil, status.Errorf(codes.NotFound, "day %d has no record", req.Day)
	}
	if err != nil {
		return nil, err
	}
	models, err := q.k.dayModels(ctx, req.Day)
	if err != nil {
		return nil, err
	}
	return &types.QueryDayRecordResponse{Record: record, ModelFlows: models}, nil
}

func (q *queryServer) DayRecords(ctx context.Context, req *types.QueryDayRecordsRequest) (*types.QueryDayRecordsResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "empty request")
	}
	limit, err := queryLimit(req.Limit)
	if err != nil {
		return nil, err
	}
	days := new(collections.Range[uint64]).Descending()
	if req.StartBefore != 0 {
		days = days.EndExclusive(req.StartBefore)
	}
	response := &types.QueryDayRecordsResponse{}
	err = q.k.DayRecords.Walk(ctx, days, func(_ uint64, record types.DayRecord) (bool, error) {
		if len(response.Records) == limit {
			response.Next = response.Records[limit-1].Day
			return true, nil
		}
		response.Records = append(response.Records, record)
		return false, nil
	})
	return response, err
}

func (q *queryServer) BuilderPayees(ctx context.Context, _ *types.QueryBuilderPayeesRequest) (*types.QueryBuilderPayeesResponse, error) {
	response := &types.QueryBuilderPayeesResponse{}
	err := q.k.BuilderPayees.Walk(ctx, nil, func(_ uint32, payee types.BuilderPayee) (bool, error) {
		response.Payees = append(response.Payees, payee)
		return false, nil
	})
	return response, err
}

func (q *queryServer) ValidatorDayReward(ctx context.Context, req *types.QueryValidatorDayRewardRequest) (*types.QueryValidatorDayRewardResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "empty request")
	}
	if _, err := q.k.addressCodec.StringToBytes(req.ValidatorAddress); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "validator_address: %v", err)
	}
	reward, err := q.k.ValidatorDayRewards.Get(ctx, collections.Join(req.Day, req.ValidatorAddress))
	if errors.Is(err, collections.ErrNotFound) {
		return nil, status.Error(codes.NotFound, "the validator has no row on this day")
	}
	if err != nil {
		return nil, err
	}
	return &types.QueryValidatorDayRewardResponse{Reward: reward}, nil
}

// Supply needs balances other modules hold. It refuses to answer without them
// rather than report a circulating amount that is too high.
func (q *queryServer) Supply(ctx context.Context, _ *types.QuerySupplyRequest) (*types.QuerySupplyResponse, error) {
	k := q.k
	reader, ok := k.bankKeeper.(types.SupplyReader)
	if !ok {
		return nil, status.Error(codes.Unimplemented, "the bank access cannot read module balances")
	}
	ledger, err := k.MintLedger.Get(ctx)
	if err != nil {
		return nil, err
	}
	totals, err := ledger.Totals()
	if err != nil {
		return nil, err
	}
	supply, err := k.bankKeeper.NativeSupply(ctx)
	if err != nil {
		return nil, err
	}
	if supply > totals.Total() {
		return nil, status.Errorf(codes.Internal, "supply %d exceeds the minted total %d", supply, totals.Total())
	}
	balances := map[string]uint64{}
	for _, module := range []string{
		types.VestingModuleName, stakebooktypes.BootstrapPoolModuleName, hubtypes.TreasuryModuleName,
		types.OverflowVaultModuleName, types.ModuleName, types.ValidatorCashModuleName,
	} {
		if balances[module], err = reader.NativeModuleBalance(ctx, module); err != nil {
			return nil, err
		}
	}
	liquidity, err := reader.LiquidityCustodyBalance(ctx)
	if err != nil {
		return nil, err
	}
	treasury := balances[hubtypes.TreasuryModuleName] + balances[types.OverflowVaultModuleName]
	unclaimed := balances[types.ModuleName] + balances[types.ValidatorCashModuleName]
	locked, overflow := shared.CheckedSumUint64(balances[types.VestingModuleName], balances[stakebooktypes.BootstrapPoolModuleName], liquidity, treasury, unclaimed)
	if overflow || locked > supply {
		return nil, status.Errorf(codes.Internal, "locked amounts exceed the supply %d", supply)
	}
	return &types.QuerySupplyResponse{
		MaxSupply: shared.NewAmount(types.MaxSupply), MintedTotal: shared.NewAmount(totals.Total()),
		GenesisMinted: ledger.GenesisMinted, SupplySideMinted: ledger.SupplySideMinted, BuilderSideMinted: ledger.BuilderSideMinted,
		Burned: shared.NewAmount(totals.Total() - supply), VestingLocked: shared.NewAmount(balances[types.VestingModuleName]),
		BootstrapLocked: shared.NewAmount(balances[stakebooktypes.BootstrapPoolModuleName]), LiquidityCustodyLocked: shared.NewAmount(liquidity),
		TreasuryLocked: shared.NewAmount(treasury), UnclaimedRewards: shared.NewAmount(unclaimed), Circulating: shared.NewAmount(supply - locked),
	}, nil
}
