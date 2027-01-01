package app

import (
	"fmt"

	sdk "github.com/cosmos/cosmos-sdk/types"
)

// PayFreezeUpgradeName is the governance plan name of the upgrade that turns on freeze_rule 1
// on a chain that started without it.
const PayFreezeUpgradeName = "pay-freeze"

// payFreezeUpgrade puts the freeze parameters in force and converts what is unpaid. The other
// parameters stay as they are. It does nothing on a chain that has the rule, and does not let
// GPU nodes in without a bond: governance does that later.
//
// An error here stops the chain. Before the plan is proposed, governance has to have set the
// rules that freeze_rule 1 requires (validateFreeze in x/task/types) and the account that
// reviews penalties.
func (app *App) payFreezeUpgrade() upgrade {
	return upgrade{name: PayFreezeUpgradeName, afterMigrations: func(ctx sdk.Context) error {
		params, err := app.TaskKeeper.Params.Get(ctx)
		if err != nil {
			return err
		}
		if params.Verification.FreezeOn() {
			return nil
		}
		if params.Verification.CheatReviewAuthority == "" {
			return fmt.Errorf("%s: verification.cheat_review_authority is not set, so nobody could review the frozen orders", PayFreezeUpgradeName)
		}
		return app.TaskKeeper.EnableFreezeRule(ctx, MainnetFreezeParams(params))
	}}
}
