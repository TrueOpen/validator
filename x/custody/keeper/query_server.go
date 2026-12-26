package keeper

import (
	"context"
	"errors"

	"cosmossdk.io/collections"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/node/x/custody/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

const (
	defaultProposalPage = 50
	maxProposalPage     = 200
	// maxProposalScan bounds the rows one call reads when a status filter skips
	// most of them. The page then ends early with next set.
	maxProposalScan = 2_000
)

type queryServer struct {
	types.UnimplementedQueryServer
	k Keeper
}

func NewQueryServerImpl(k Keeper) types.QueryServer { return &queryServer{k: k} }

func (q *queryServer) Custody(ctx context.Context, req *types.QueryCustodyRequest) (*types.QueryCustodyResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "empty request")
	}
	custody, err := q.k.custody(ctx, req.CustodyId)
	if err != nil {
		return nil, queryError(err)
	}
	view, err := q.view(ctx, custody)
	if err != nil {
		return nil, err
	}
	return &types.QueryCustodyResponse{Custody: view}, nil
}

func (q *queryServer) Custodies(ctx context.Context, _ *types.QueryCustodiesRequest) (*types.QueryCustodiesResponse, error) {
	response := &types.QueryCustodiesResponse{}
	err := q.k.Custodies.Walk(ctx, nil, func(_ uint64, custody types.Custody) (bool, error) {
		view, err := q.view(ctx, custody)
		response.Custodies = append(response.Custodies, view)
		return err != nil, err
	})
	if err != nil {
		return nil, err
	}
	return response, nil
}

func (q *queryServer) view(ctx context.Context, custody types.Custody) (types.CustodyView, error) {
	view := types.CustodyView{Custody: custody}
	balance := q.k.balance(ctx, custody.Id)
	if !balance.IsUint64() {
		return view, status.Error(codes.Internal, "balance is outside uint64")
	}
	view.Balance = shared.NewAmount(balance.Uint64())
	var err error
	if view.DayUsage, err = q.k.today(ctx, custody.Id); err != nil {
		return view, err
	}
	view.Totals, err = q.k.totals(ctx, custody.Id)
	return view, err
}

func (q *queryServer) CustodyProposal(ctx context.Context, req *types.QueryCustodyProposalRequest) (*types.QueryCustodyProposalResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "empty request")
	}
	proposal, err := q.k.proposal(ctx, req.ProposalId)
	if err != nil {
		return nil, queryError(err)
	}
	return &types.QueryCustodyProposalResponse{Proposal: proposal}, nil
}

func (q *queryServer) CustodyProposals(ctx context.Context, req *types.QueryCustodyProposalsRequest) (*types.QueryCustodyProposalsResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "empty request")
	}
	limit := int(req.Limit)
	if limit == 0 {
		limit = defaultProposalPage
	}
	if req.Limit > maxProposalPage {
		return nil, status.Errorf(codes.InvalidArgument, "limit must be at most %d", maxProposalPage)
	}
	response := &types.QueryCustodyProposalsResponse{}
	scanned, last := 0, uint64(0)
	// visit is called with one id at a time, newest first. next is set only when
	// a further row exists.
	visit := func(id uint64) (bool, error) {
		if len(response.Proposals) == limit || scanned == maxProposalScan {
			response.Next = last
			return true, nil
		}
		scanned++
		last = id
		proposal, err := q.k.Proposals.Get(ctx, id)
		if err != nil {
			return true, err
		}
		if req.Status == types.CustodyProposalStatus_CUSTODY_PROPOSAL_STATUS_UNSPECIFIED || req.Status == proposal.Status {
			response.Proposals = append(response.Proposals, proposal)
		}
		return false, nil
	}

	var err error
	if req.CustodyId == 0 {
		window := new(collections.Range[uint64]).Descending()
		if req.StartBefore != 0 {
			window.EndExclusive(req.StartBefore)
		}
		err = q.k.Proposals.Walk(ctx, window, func(id uint64, _ types.CustodyProposal) (bool, error) { return visit(id) })
	} else {
		window := collections.NewPrefixedPairRange[uint64, uint64](req.CustodyId).Descending()
		if req.StartBefore != 0 {
			window.EndExclusive(req.StartBefore)
		}
		err = q.k.ProposalsByCustody.Walk(ctx, window, func(key custodyKey) (bool, error) { return visit(key.K2()) })
	}
	if err != nil {
		return nil, err
	}
	return response, nil
}

func queryError(err error) error {
	if errors.Is(err, types.ErrNotFound) {
		return status.Error(codes.NotFound, err.Error())
	}
	return err
}
