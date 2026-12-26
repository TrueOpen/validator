package keeper

import (
	"context"
	"errors"
	"fmt"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/x/shared/modulekit"
	"github.com/TrueOpen/node/x/stakebook/types"
)

// expireBootstrap takes back a bounded number of loans that reached their last
// day. A slot that open work still needs is left alone and looked at
// again; the cursor makes sure that such slots do not keep the ones behind them
// waiting. A slot that fails does not hold up the others.
func (k Keeper) expireBootstrap(ctx context.Context) error {
	params, err := k.Params.Get(ctx)
	if err != nil {
		return err
	}
	keys, more, err := k.expiredSlots(ctx, bootstrapDay(ctx), int(params.MaxBootstrapExpiriesPerBlock))
	if err != nil {
		return err
	}
	steps := make([]modulekit.Step, len(keys))
	for i, key := range keys {
		steps[i] = modulekit.Step{
			Name: fmt.Sprintf("expire bootstrap of %s, role %d", key.K2(), key.K3()),
			Run:  func(ctx context.Context) error { return k.expireSlot(ctx, key) },
		}
	}
	modulekit.RunSteps(ctx, steps, func(ctx context.Context, step string, err error) {
		sdk.UnwrapSDKContext(ctx).Logger().Error("bootstrap slot kept", "module", types.ModuleName, "step", step, "err", err)
	})
	if more {
		return k.BootstrapExpiryCursor.Set(ctx, keys[len(keys)-1])
	}
	if set, err := k.BootstrapExpiryCursor.Has(ctx); err != nil || !set {
		return err
	}
	return k.BootstrapExpiryCursor.Remove(ctx)
}

// expiredSlots returns up to limit slots due by today, starting after the
// cursor and going round once, and whether there are more.
func (k Keeper) expiredSlots(ctx context.Context, today uint64, limit int) (keys []expiryKey, more bool, err error) {
	after := new(collections.Range[expiryKey])
	cursor, err := k.BootstrapExpiryCursor.Get(ctx)
	resumed := err == nil
	if resumed {
		after = after.StartExclusive(cursor)
	} else if !errors.Is(err, collections.ErrNotFound) {
		return nil, false, err
	}
	collect := func(from *collections.Range[expiryKey]) error {
		return k.BootstrapByExpiry.Walk(ctx, from, func(key expiryKey) (bool, error) {
			if key.K1() > today {
				return true, nil
			}
			if len(keys) == limit {
				more = true
				return true, nil
			}
			keys = append(keys, key)
			return false, nil
		})
	}
	if err := collect(after); err != nil {
		return nil, false, err
	}
	if resumed && !more {
		if err := collect(new(collections.Range[expiryKey]).EndInclusive(cursor)); err != nil {
			return nil, false, err
		}
	}
	return keys, more, nil
}

func (k Keeper) expireSlot(ctx context.Context, key expiryKey) error {
	holder, err := k.addressCodec.StringToBytes(key.K2())
	if err != nil {
		return err
	}
	slot, held, err := k.slotOf(ctx, holder, key.K3())
	if err != nil {
		return err
	}
	if held == 0 || slot.ExpiryDay != key.K1() {
		return types.ErrBootstrapBook.Wrapf("the expiry row of day %d has no slot", key.K1())
	}
	inUse, err := k.bootstrapInUse(ctx, holder, slot.Address, slot.Role)
	if err != nil {
		return err
	}
	if inUse {
		// The slot stops backing new work today, once.
		waiting := collections.Join(slot.Address, key.K3())
		told, err := k.BootstrapWaiting.Has(ctx, waiting)
		if err != nil || told || slot.Role != types.StakeRole_STAKE_ROLE_GPU {
			return err
		}
		if err := k.BootstrapWaiting.Set(ctx, waiting); err != nil {
			return err
		}
		return k.tellHub(ctx, holder, slot.Role)
	}
	if err := k.returnBootstrap(ctx, slot, held, types.BootstrapActionKind_BOOTSTRAP_ACTION_KIND_EXPIRED); err != nil {
		return err
	}
	return k.tellHub(ctx, holder, slot.Role)
}
