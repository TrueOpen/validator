package keeper

import (
	"context"

	"cosmossdk.io/collections"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/stakebook/types"
)

const (
	defaultChannelPage = 50
	// maxChannelPage bounds the rows of one page and the rows read for it.
	maxChannelPage = 200
)

// channelPage walks one list of a query. Its rows are keyed by address.
type channelPage struct {
	limit, rows, read int
	last, next        string
}

func newChannelPage(limit uint32) channelPage {
	if limit == 0 {
		limit = defaultChannelPage
	}
	return channelPage{limit: int(min(limit, maxChannelPage))}
}

// full reports that key belongs to the next page. A page can hold fewer rows
// than the limit when it read rows that no longer count.
func (p *channelPage) full(key string) bool {
	if p.rows == p.limit || p.read == maxChannelPage {
		p.next = p.last
		return true
	}
	p.read++
	p.last = key
	return false
}

// pageRange covers the rows of owner after the address startAfter.
func (q *queryServer) pageRange(owner, field, startAfter string) (*collections.PairRange[string, string], error) {
	rows := collections.NewPrefixedPairRange[string, string](owner)
	if startAfter == "" {
		return rows, nil
	}
	return rows.StartExclusive(startAfter), q.queryAddress(field, startAfter)
}

func queueTier(params types.StakebookParamsV1, stake types.ChannelStake) (types.QueueTier, error) {
	real, bootstrap, err := stakeSlots(stake)
	if err != nil {
		return 0, err
	}
	tier2, err := shared.ParseAmount(params.ChannelTier2MinReal)
	if err != nil {
		return 0, err
	}
	tier3, err := shared.ParseAmount(params.ChannelTier3MinReal)
	if err != nil {
		return 0, err
	}
	switch {
	case real+bootstrap == 0:
		return types.QueueTier_QUEUE_TIER_P3, nil
	case real >= tier3:
		return types.QueueTier_QUEUE_TIER_P0, nil
	case real >= tier2:
		return types.QueueTier_QUEUE_TIER_P1, nil
	default:
		return types.QueueTier_QUEUE_TIER_P2, nil
	}
}

func (q *queryServer) queryAddress(field, value string) error {
	if _, err := q.k.address(field, value); err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	return nil
}

// ChannelSlot answers for an address without a stake with zeros and tier P3.
// payers are the bindings that use the channel now or from the next day on.
func (q *queryServer) ChannelSlot(ctx context.Context, req *types.QueryChannelSlotRequest) (*types.QueryChannelSlotResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "empty request")
	}
	if err := q.queryAddress("channel_address", req.ChannelAddress); err != nil {
		return nil, err
	}
	payers, proposals := newChannelPage(req.Limit), newChannelPage(req.Limit)
	payerRows, err := q.pageRange(req.ChannelAddress, "payers_start_after", req.PayersStartAfter)
	if err != nil {
		return nil, err
	}
	proposalRows, err := q.pageRange(req.ChannelAddress, "proposals_start_after", req.ProposalsStartAfter)
	if err != nil {
		return nil, err
	}
	params, err := q.k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	stake, err := q.k.channelStake(ctx, req.ChannelAddress)
	if err != nil {
		return nil, err
	}
	quota, err := q.k.channelQuota(ctx, stake)
	if err != nil {
		return nil, err
	}
	tier, err := queueTier(params, stake)
	if err != nil {
		return nil, err
	}
	day, err := utcDay(ctx)
	if err != nil {
		return nil, err
	}
	usage, _, err := q.k.channelUsage(ctx, req.ChannelAddress, day)
	if err != nil {
		return nil, err
	}
	response := &types.QueryChannelSlotResponse{
		Stake: stake, Day: day, Quota: shared.NewAmount(quota),
		Used: shared.NewAmount(usage.used), Reserved: shared.NewAmount(usage.reserved), Remaining: shared.NewAmount(usage.free(quota)),
		QueueTier: tier, NextResetTime: (day + 1) * secondsPerDay,
	}
	if err := q.k.ChannelPayers.Walk(ctx, payerRows, func(key collections.Pair[string, string]) (bool, error) {
		if payers.full(key.K2()) {
			return true, nil
		}
		binding, err := q.k.PayerBindings.Get(ctx, key.K2())
		if err != nil {
			return true, err
		}
		if binding.ChannelAddress == req.ChannelAddress || channelInForce(binding, day) == req.ChannelAddress {
			response.Payers = append(response.Payers, binding)
			payers.rows++
		}
		return false, nil
	}); err != nil {
		return nil, err
	}
	if err := q.k.PayerProposals.Walk(ctx, proposalRows, func(key collections.Pair[string, string], offer types.PayerProposal) (bool, error) {
		if proposals.full(key.K2()) {
			return true, nil
		}
		response.Proposals = append(response.Proposals, offer)
		proposals.rows++
		return false, nil
	}); err != nil {
		return nil, err
	}
	response.NextPayers, response.NextProposals = payers.next, proposals.next
	return response, nil
}

// PayerChannel returns the payer's binding and its open offers.
func (q *queryServer) PayerChannel(ctx context.Context, req *types.QueryPayerChannelRequest) (*types.QueryPayerChannelResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "empty request")
	}
	if err := q.queryAddress("payer_address", req.PayerAddress); err != nil {
		return nil, err
	}
	day, err := utcDay(ctx)
	if err != nil {
		return nil, err
	}
	page := newChannelPage(req.Limit)
	offers, err := q.pageRange(req.PayerAddress, "start_after", req.StartAfter)
	if err != nil {
		return nil, err
	}
	response := &types.QueryPayerChannelResponse{}
	binding, found, err := q.k.payerBinding(ctx, req.PayerAddress)
	if err != nil {
		return nil, err
	}
	// A row that only remembers a channel the payer has left is no binding.
	if found && (binding.ChannelAddress != "" || channelInForce(binding, day) != "") {
		response.Binding = &binding
	}
	if err := q.k.PayerOffers.Walk(ctx, offers, func(key collections.Pair[string, string]) (bool, error) {
		if page.full(key.K2()) {
			return true, nil
		}
		offer, err := q.k.PayerProposals.Get(ctx, collections.Join(key.K2(), key.K1()))
		if err != nil {
			return true, err
		}
		response.Proposals = append(response.Proposals, offer)
		page.rows++
		return false, nil
	}); err != nil {
		return nil, err
	}
	response.Next = page.next
	return response, nil
}

// Positions returns what this module and x/bank know about one address. The GPU
// stake and claimable_earnings are the hub module's and claimable_rewards and
// pending_rewards the emission module's; they stay zero until those modules
// offer a reader.
func (q *queryServer) Positions(ctx context.Context, req *types.QueryPositionsRequest) (*types.QueryPositionsResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "empty request")
	}
	if err := q.queryAddress("address", req.Address); err != nil {
		return nil, err
	}
	holder, err := q.k.address("address", req.Address)
	if err != nil {
		return nil, err
	}
	available := q.k.bankKeeper.GetBalance(ctx, holder, shared.NativeDenom).Amount
	if !available.IsUint64() {
		return nil, status.Error(codes.Internal, "balance is outside uint64")
	}
	zero := shared.NewAmount(0)
	response := &types.QueryPositionsResponse{
		Available: shared.NewAmount(available.Uint64()), DelegatedTotal: zero, UnbondingTotal: zero,
		ClaimableEarnings: zero, ClaimableRewards: zero, PendingRewards: zero,
	}
	channel, err := q.k.channelStake(ctx, req.Address)
	if err != nil {
		return nil, err
	}
	real, bootstrap, err := stakeSlots(channel)
	if err != nil {
		return nil, err
	}
	if real+bootstrap > 0 || len(channel.Unbonding) > 0 {
		response.Stakes = append(response.Stakes, types.StakePosition{
			Role: types.StakeRole_STAKE_ROLE_CHANNEL, Real: channel.Real, Bootstrap: channel.Bootstrap, Unbonding: channel.Unbonding,
		})
	}
	unbonding := uint64(0)
	for _, entry := range channel.Unbonding {
		amount, err := shared.ParseAmount(entry.Amount)
		if err != nil {
			return nil, err
		}
		unbonding = shared.SaturatingAddUint64(unbonding, amount)
	}
	response.UnbondingTotal = shared.NewAmount(unbonding)
	return response, q.k.addOperatorPositions(ctx, req.Address, response)
}
