package keeper_test

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// The stored rows are private twins of the public ones, with hand-written
// conversions. A field the conversion forgets is lost without an error.
func TestStoredRowsKeepTheSchemaV4Fields(t *testing.T) {
	f := initFixture(t)
	require.NoError(t, f.keeper.InitGenesis(f.ctx, *types.DefaultGenesis()))
	operator := hubIdentity(t, 0x73).Address
	id := bytes.Repeat([]byte{7}, 32)
	amount := shared.NewAmount(5)

	bond := types.ServiceBondState{OperatorAddress: operator, BondFloorSnapshots: []types.BondFloorSnapshotV1{{ResourceTier: 2, MinBond: amount, SnapshotHeight: 9}}}
	require.NoError(t, f.keeper.WriteServiceBondValue(f.ctx, operator, bond))
	storedBond, err := f.keeper.ReadServiceBondValue(f.ctx, operator)
	require.NoError(t, err)
	require.Equal(t, bond.BondFloorSnapshots, storedBond.BondFloorSnapshots)

	unbondingKey := types.NewUnbondingKey(operator, shared.Hash32Key(id))
	require.NoError(t, f.keeper.WriteUnbondingValue(f.ctx, unbondingKey, types.UnbondingState{UnbondingId: id, OperatorAddress: operator, MatureTime: 11}))
	unbonding, err := f.keeper.ReadUnbondingValue(f.ctx, unbondingKey)
	require.NoError(t, err)
	require.Equal(t, uint64(11), unbonding.MatureTime)

	faultKey := shared.Hash32Key(id)
	require.NoError(t, f.keeper.WriteRoleFaultValue(f.ctx, faultKey, types.RoleFaultState{FaultId: id, OperatorAddress: operator, RecordedTime: 13}))
	fault, err := f.keeper.ReadRoleFaultValue(f.ctx, faultKey)
	require.NoError(t, err)
	require.Equal(t, uint64(13), fault.RecordedTime)

	zero := shared.NewAmount(0)
	slash := types.SlashSummaryState{
		SlashSummaryId: id, SourceKind: types.SlashSourceKind(1), SourceId: id, OperatorAddress: operator, RequestedAmount: amount,
		PendingTaskEarningsDebit: zero, ActiveBondDebit: zero, UnbondingDebit: zero, ClaimableEarningsDebit: zero,
		AppliedAmount: amount, UnfilledAmount: zero, BootstrapDebit: amount,
	}
	slashKey := types.NewSlashSummaryKey(slash.SourceKind, shared.Hash32Key(id), slash.EffectIndex)
	require.NoError(t, f.keeper.WriteSlashSummaryValue(f.ctx, slashKey, slash))
	storedSlash, err := f.keeper.ReadSlashSummaryValue(f.ctx, slashKey)
	require.NoError(t, err)
	require.Equal(t, amount, storedSlash.BootstrapDebit)

	model := types.ModelState{ModelId: id, ProposerAddress: operator, RegistrationDeposit: amount, StatusSinceTime: 17, RegistrationDepositStatus: types.ModelRegistrationDepositStatus_MODEL_REGISTRATION_DEPOSIT_STATUS_HELD}
	require.NoError(t, f.keeper.Model.Set(f.ctx, faultKey, model))
	storedModel, err := f.keeper.Model.Get(f.ctx, faultKey)
	require.NoError(t, err)
	require.Equal(t, model, storedModel)
}
