package app

import (
	"fmt"
	"maps"
	"slices"

	sdk "github.com/cosmos/cosmos-sdk/types"

	custodytypes "github.com/TrueOpen/node/x/custody/types"
)

// publicTestnetChainID is the one running chain that gets custody accounts from an
// upgrade. Every other chain has them from its genesis or not at all.
const publicTestnetChainID = "trueopen-testnet-1"

// testnetCustodyMembers are test keys, five for each account.
var testnetCustodyMembers = map[uint64]CustodyMembers{
	custodytypes.IssuerCustodyID: {Threshold: 3, Members: []string{
		"trueopen1rt2hyc9jv08f8aqmgnulmzcqcje7t75vnxx8l6",
		"trueopen1qdavnvhq9p8g9jmu9hl5frw44z9xkw8f8faulc",
		"trueopen1mf32hssvggk8s5pnzuxs9x7rdsy9wd43wv8lq3",
		"trueopen1vguqumylpp0z9jkh4mfrwku2evdzrh0kdf45u3",
		"trueopen19j9gdk2j020qeedp2q2ezgh36ewaknl3g3umxl",
	}},
	custodytypes.OperationsCustodyID: {Threshold: 3, Members: []string{
		"trueopen195j6vfwghjy8ty52q8va9c0t68akvu8em36cfy",
		"trueopen1y7nx7ayy9mu5xradwz6n0wdsqacsxrthhr3mnn",
		"trueopen1c4vzlhpt5vum7z8hatpar0cedshpm6ps4pfhyv",
		"trueopen1n790cvsg6n7zanej48430wqt3nkz0ejmm0c0k5",
		"trueopen17zvsy7xs24t7pfxn3lsz4jqc0q0r64yxsjalyc",
	}},
	custodytypes.FoundationCustodyID: {Threshold: 3, Members: []string{
		"trueopen1m7d2zrhae0q743s75qp0f5a48pu5hlunkx40hr",
		"trueopen1002xp0d5wjq75tfs4wgug96jffyd34fepauaql",
		"trueopen1ay3t78uuvygcakg8zcm0u0fxfj8vh2e4mjne68",
		"trueopen1e9rrgpplek8vr22fa3p7yjlqgver48xhazntpg",
		"trueopen1n728s402ejm9r33jhhtu2fqmu73haql2guudgf",
	}},
}

// testnetCustodyAddresses are the addresses of the test keys, which the genesis of a
// mainnet must not contain.
func testnetCustodyAddresses() []string {
	var addresses []string
	for _, id := range slices.Sorted(maps.Keys(testnetCustodyMembers)) {
		addresses = append(addresses, testnetCustodyMembers[id].Members...)
	}
	return addresses
}

// openTestnetCustody creates the three accounts of a mainnet on the public testnet and
// does nothing on any other chain. It gives them no seat: governance names the canceller
// and the review authority.
func (app *App) openTestnetCustody(ctx sdk.Context) error {
	if ctx.ChainID() != publicTestnetChainID {
		return nil
	}
	genesis, _, err := NewCustodyGenesis(testnetCustodyMembers)
	if err != nil {
		return err
	}
	if err := app.CustodyKeeper.InitGenesis(ctx, *genesis); err != nil {
		return fmt.Errorf("open the custody accounts: %w", err)
	}
	// Without an account in x/auth a member's first transaction is refused.
	for _, custody := range genesis.Custodies {
		for _, member := range custody.MemberAddresses {
			address, err := sdk.AccAddressFromBech32(member)
			if err != nil {
				return err
			}
			if !app.AuthKeeper.HasAccount(ctx, address) {
				app.AuthKeeper.SetAccount(ctx, app.AuthKeeper.NewAccountWithAddress(ctx, address))
			}
		}
	}
	return nil
}
