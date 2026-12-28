package keeper

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/core/header"
	upgradetypes "cosmossdk.io/x/upgrade/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/timelock/types"
)

const (
	signing   = types.EmergencyStatus_EMERGENCY_STATUS_SIGNING
	planned   = types.EmergencyStatus_EMERGENCY_STATUS_PLANNED
	carried   = types.EmergencyStatus_EMERGENCY_STATUS_EXECUTED
	vetoed    = types.EmergencyStatus_EMERGENCY_STATUS_VETOED
	withdrawn = types.EmergencyStatus_EMERGENCY_STATUS_WITHDRAWN
	lapsed    = types.EmergencyStatus_EMERGENCY_STATUS_EXPIRED
	obsolete  = types.EmergencyStatus_EMERGENCY_STATUS_OBSOLETE

	day = 24 * hour
)

var foundationAddress = sdk.AccAddress("the-foundation-at-3-").String()

// laneHost stands in for x/custody and x/staking.
type laneHost struct {
	foundation, canceller types.EmergencySeat
	noFoundation          bool
	validators            []types.EmergencyValidator
}

func (h *laneHost) EmergencyFoundation(context.Context) (types.EmergencySeat, error) {
	if h.noFoundation {
		return types.EmergencySeat{}, errors.New("no such account")
	}
	return h.foundation, nil
}

func (h *laneHost) EmergencyCanceller(_ context.Context, address string) (types.EmergencySeat, error) {
	if address != h.canceller.Address {
		return types.EmergencySeat{}, errors.New("no such account")
	}
	return h.canceller, nil
}

func (h *laneHost) EmergencyValidators(context.Context) ([]types.EmergencyValidator, error) {
	return h.validators, nil
}

func people(names string) []string { return strings.Split(names, "") }

func validatorAddress(i int) string {
	return sdk.AccAddress(fmt.Sprintf("validator-number-%03d", i)).String()
}

func validators(count int) []types.EmergencyValidator {
	list := make([]types.EmergencyValidator, count)
	for i := range list {
		list[i] = types.EmergencyValidator{Address: validatorAddress(i), Active: true, Power: 1}
	}
	return list
}

func laneContent(name string) types.EmergencyUpgradeContentV1 {
	return types.EmergencyUpgradeContentV1{Name: name, Binaries: []string{"linux/amd64:" + strings.Repeat("ab", 32)}, Reference: "TO-1"}
}

// newLane has count validators, and a canceller who shares nobody with the foundation.
func newLane(t *testing.T, count int) *fixture {
	t.Helper()
	genesis := types.DefaultGenesis()
	genesis.Params.CancellerAddress = brake.String()
	genesis.Params.EmergencyLaneEnabled = true
	f := newFixtureFrom(t, *genesis)
	f.resetHost(count)
	return f
}

func (f *fixture) resetHost(count int) {
	*f.lane = laneHost{
		foundation: types.EmergencySeat{CustodyID: 3, Address: foundationAddress, Members: people("abcde"), Threshold: 3, MemberVersion: 1},
		canceller:  types.EmergencySeat{CustodyID: 2, Address: brake.String(), Members: people("vwxyz"), Threshold: 3, MemberVersion: 1},
		validators: validators(count),
	}
}

func (f *fixture) proposeEmergency(content types.EmergencyUpgradeContentV1) error {
	return f.k.ProposeEmergencyFor(f.ctx, foundationAddress, content)
}

func (f *fixture) latest() types.EmergencyUpgrade {
	f.t.Helper()
	lane, _, err := f.k.lane(f.ctx)
	require.NoError(f.t, err)
	require.NotNil(f.t, lane.Latest)
	return *lane.Latest
}

func (f *fixture) trySign(validator int, withdraw bool) error {
	upgrade := f.latest()
	_, err := f.server.SignEmergencyUpgrade(f.ctx, &types.MsgSignEmergencyUpgrade{
		ValidatorAddress: validatorAddress(validator), EmergencyId: upgrade.Id, ContentHash: upgrade.ContentHash, Withdraw: withdraw,
	})
	return err
}

// sign lets the validators from first up to last, without last, agree.
func (f *fixture) sign(first, last int) {
	f.t.Helper()
	for i := first; i < last; i++ {
		require.NoError(f.t, f.trySign(i, false))
	}
}

func (f *fixture) veto() error {
	return f.k.VetoEmergencyFor(f.ctx, brake.String(), f.latest().Id, "not this one")
}

func (f *fixture) withdraw() error {
	return f.k.WithdrawEmergencyFor(f.ctx, foundationAddress, f.latest().Id, "wrong digest")
}

// jump moves the chain on without running the blocks in between.
func (f *fixture) jump(seconds, blocks uint64) {
	height, now := f.ctx.BlockHeight()+int64(blocks), f.ctx.BlockTime().Add(time.Duration(seconds)*time.Second)
	f.ctx = f.ctx.WithBlockHeight(height).WithBlockTime(now).
		WithHeaderInfo(header.Info{Height: height, Time: now}).WithEventManager(sdk.NewEventManager())
}

func (f *fixture) end() {
	f.t.Helper()
	require.NoError(f.t, f.k.EndBlocker(f.ctx))
}

func (f *fixture) advance(seconds, blocks uint64) {
	f.t.Helper()
	f.jump(seconds, blocks)
	f.end()
}

func (f *fixture) plan() upgradetypes.Plan {
	f.t.Helper()
	plan, err := f.k.upgradePlan(f.ctx)
	require.NoError(f.t, err)
	return plan
}

// carryOut runs the plan in force as a new binary does at its height.
func (f *fixture) carryOut() {
	f.t.Helper()
	plan := f.plan()
	f.jump(1, uint64(plan.Height-f.ctx.BlockHeight()))
	f.upgrades.SetUpgradeHandler(plan.Name, func(_ context.Context, _ upgradetypes.Plan, versions module.VersionMap) (module.VersionMap, error) {
		return versions, nil
	})
	require.NoError(f.t, f.upgrades.ApplyUpgrade(f.ctx, plan))
}

// waiting proposes "fix" and lets enough validators agree.
func (f *fixture) waiting(content types.EmergencyUpgradeContentV1) {
	f.t.Helper()
	require.NoError(f.t, f.proposeEmergency(content))
	f.sign(0, int(needed(len(f.lane.validators))))
	f.advance(1, 1)
	require.NotZero(f.t, f.latest().AgreedHeight)
}

func (f *fixture) planned(content types.EmergencyUpgradeContentV1) {
	f.t.Helper()
	f.waiting(content)
	f.advance(types.EmergencyWaitSeconds, types.EmergencyWaitBlocks)
	require.Equal(f.t, planned, f.latest().Status)
}

// needed is the least number above two thirds, and three at least, written out again.
func needed(count int) uint32 {
	n := uint32(0)
	for n < 3 || int(n)*3 <= count*2 {
		n++
	}
	return n
}

func (f *fixture) requireUntouched(why string) {
	f.t.Helper()
	require.Empty(f.t, f.plan().Name, why)
	require.Zero(f.t, f.latest().AgreedHeight, why)
	require.Equal(f.t, signing, f.latest().Status, why)
}

func TestMoreThanTwoThirdsOfTheValidatorsHaveToAgree(t *testing.T) {
	for count, want := range map[int]uint32{3: 3, 4: 3, 5: 4, 6: 5, 7: 5, 8: 6, 9: 7, 10: 7} {
		require.Equal(t, want, needed(count))
		for _, short := range []int{1, 0} {
			t.Run(fmt.Sprintf("%d of %d", int(want)-short, count), func(t *testing.T) {
				f := newLane(t, count)
				require.NoError(t, f.proposeEmergency(laneContent("fix")))
				f.sign(0, int(want)-short)
				f.advance(1, 1)
				f.advance(types.EmergencyWaitSeconds, types.EmergencyWaitBlocks)
				if short != 0 {
					f.requireUntouched("one too few")
					return
				}
				require.Equal(t, planned, f.latest().Status)
				require.Equal(t, upgradetypes.Plan{
					Name: "fix", Height: f.ctx.BlockHeight() + 9_000, Info: "emergency upgrade 1 " + f.latest().ContentHash,
				}, f.plan())
			})
		}
	}
	two := newLane(t, 2)
	require.ErrorIs(t, two.proposeEmergency(laneContent("fix")), types.ErrInvalidEmergency, "three have to agree")
}

func TestThePowerHasToBeAboveTwoThirdsToo(t *testing.T) {
	for power, enough := range map[uint64]bool{6: false, 5: true} {
		f := newLane(t, 4)
		f.lane.validators[3].Power = power
		for i := range 3 {
			f.lane.validators[i].Power = 4
		}
		require.NoError(t, f.proposeEmergency(laneContent("fix")))
		f.sign(0, 3)
		f.advance(1, 1)
		require.Equal(t, enough, f.latest().AgreedHeight != 0, "12 of %d", 12+power)
	}
	// Nor is the power enough without the number.
	for _, count := range []int{6, 7, 9} {
		f := newLane(t, count)
		few := int(needed(count)) - 1
		for i := range few {
			f.lane.validators[i].Power = 100
		}
		require.NoError(t, f.proposeEmergency(laneContent("fix")))
		f.sign(0, few)
		f.advance(1, 1)
		require.Zero(t, f.latest().AgreedHeight, "%d of %d", few, count)
		f.sign(few, few+1)
		f.advance(1, 1)
		require.NotZero(t, f.latest().AgreedHeight)
	}
}

// Whatever takes a consent away or adds a validator, at any moment before the plan is
// written, keeps it from being written.
func TestTheValidatorsAreCountedInEveryBlock(t *testing.T) {
	changes := map[string]struct{ do, undo func(f *fixture) }{
		"jailed": {
			func(f *fixture) { f.lane.validators[0].Active = false },
			func(f *fixture) { f.lane.validators[0].Active = true },
		},
		"gone": {
			func(f *fixture) { f.lane.validators = f.lane.validators[1:] },
			func(f *fixture) { f.lane.validators = validators(7) },
		},
		"joined": {
			// A new one has no power before the next block, so only the number tells.
			func(f *fixture) { f.lane.validators = validators(8); f.lane.validators[7].Power = 0 },
			func(f *fixture) { f.lane.validators = validators(7) },
		},
		"withdrawn": {
			func(f *fixture) { require.NoError(f.t, f.trySign(0, true)) },
			func(f *fixture) { require.NoError(f.t, f.trySign(0, false)) },
		},
	}
	for name, change := range changes {
		for _, moment := range []string{"before enough agreed", "during the wait", "in the block that would write the plan"} {
			t.Run(name+" "+moment, func(t *testing.T) {
				f := newLane(t, 7)
				require.NoError(t, f.proposeEmergency(laneContent("fix")))
				f.sign(0, 5)
				switch moment {
				case "during the wait":
					f.advance(1, 1)
					require.NotZero(t, f.latest().AgreedHeight)
					f.jump(hour, 5_400)
				case "in the block that would write the plan":
					f.advance(1, 1)
					f.jump(types.EmergencyWaitSeconds, types.EmergencyWaitBlocks)
				}
				change.do(f)
				f.end()
				f.requireUntouched("counts no more")

				// It starts again from nothing: the time and the blocks before do not count.
				change.undo(f)
				f.advance(1, 1)
				require.Equal(t, uint64(f.ctx.BlockHeight()), f.latest().AgreedHeight)
				f.advance(types.EmergencyWaitSeconds-1, types.EmergencyWaitBlocks)
				require.Equal(t, signing, f.latest().Status, "the seconds start again")
				f.advance(1, 1)
				require.Equal(t, planned, f.latest().Status)
			})
		}
	}
	t.Run("the blocks start again too", func(t *testing.T) {
		f := newLane(t, 7)
		f.waiting(laneContent("fix"))
		f.lane.validators[0].Active = false
		f.advance(hour, types.EmergencyWaitBlocks)
		f.lane.validators[0].Active = true
		f.advance(1, 1)
		f.advance(types.EmergencyWaitSeconds, types.EmergencyWaitBlocks-1)
		require.Equal(t, signing, f.latest().Status)
		f.advance(1, 1)
		require.Equal(t, planned, f.latest().Status)
	})
	t.Run("a newcomer does not agree", func(t *testing.T) {
		f := newLane(t, 7)
		require.NoError(t, f.proposeEmergency(laneContent("fix")))
		f.lane.validators = validators(8)
		require.ErrorIs(t, f.trySign(7, false), types.ErrEmergencySigner)
	})
	t.Run("one that is jailed at the proposal does not agree later", func(t *testing.T) {
		f := newLane(t, 7)
		f.lane.validators[6].Active = false
		require.NoError(t, f.proposeEmergency(laneContent("fix")))
		f.lane.validators[6].Active = true
		require.ErrorIs(t, f.trySign(6, false), types.ErrEmergencySigner)
	})
	t.Run("jailing others does not lower the number", func(t *testing.T) {
		f := newLane(t, 7)
		require.NoError(t, f.proposeEmergency(laneContent("fix")))
		f.lane.validators = validators(7)[:4]
		f.sign(0, 4)
		f.advance(1, 1)
		require.Zero(t, f.latest().AgreedHeight, "five of the seven at the proposal have to agree")
		g := newLane(t, 7)
		for i := 4; i < 7; i++ {
			g.lane.validators[i].Active = false
		}
		require.ErrorIs(t, g.proposeEmergency(laneContent("fix")), types.ErrInvalidEmergency, "nor does it before the proposal")
	})
}

func TestTheWait(t *testing.T) {
	const seconds, blocks = 12 * 60 * 60, 64_800
	for name, tc := range map[string]struct {
		seconds, blocks uint64
		want            types.EmergencyStatus
	}{
		"one second short":           {seconds - 1, blocks, signing},
		"one block short":            {seconds, blocks - 1, signing},
		"both over":                  {seconds, blocks, planned},
		"halted for an hour":         {seconds + hour - 3*hour, blocks - 16_200, signing},
		"halted for the whole wait":  {seconds, 1, signing},
		"halted, and the blocks too": {seconds + hour, blocks, planned},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLane(t, 4)
			f.waiting(laneContent("fix"))
			f.advance(tc.seconds, tc.blocks)
			require.Equal(t, tc.want, f.latest().Status)
			require.Equal(t, tc.want == planned, f.plan().Name != "")
		})
	}
}

// Without a canceller who can refuse alone there are 48 hours, and for good.
func TestACancellerOfTheSameGroup(t *testing.T) {
	const seconds, blocks = 48 * 60 * 60, 259_200
	for name, change := range map[string]func(*laneHost){
		"the same account":     func(h *laneHost) { h.canceller = h.foundation; h.canceller.Address = brake.String() },
		"the same people":      func(h *laneHost) { h.canceller.Members = people("abcde") },
		"too few others":       func(h *laneHost) { h.canceller.Members = people("abcyz") },
		"one other too few":    func(h *laneHost) { h.canceller.Members, h.canceller.Threshold = people("vwxab"), 4 },
		"only during the wait": nil,
	} {
		t.Run(name, func(t *testing.T) {
			f := newLane(t, 4)
			if change != nil {
				change(f.lane)
			}
			f.waiting(laneContent("fix"))
			if change == nil {
				f.lane.canceller.Members, f.lane.canceller.MemberVersion = people("abcde"), 2
				f.advance(hour, 5_400)
				require.True(t, f.latest().SameGroup)
				require.Equal(t, uint64(f.ctx.BlockHeight()), f.latest().AgreedHeight, "new people have the whole wait")
				f.lane.canceller.Members, f.lane.canceller.MemberVersion = people("vwxyz"), 3
				f.advance(hour, 5_400)
			}
			require.True(t, f.latest().SameGroup, "for good")
			// Past the 24 hours to agree in, which only matters when too few agree.
			f.advance(seconds-1, blocks)
			require.Equal(t, signing, f.latest().Status)
			f.advance(1, 1)
			require.Equal(t, planned, f.latest().Status)
		})
	}
	f := newLane(t, 4)
	f.lane.canceller.Members = people("cdxyz")
	f.waiting(laneContent("fix"))
	require.False(t, f.latest().SameGroup, "three others can refuse")
}

func TestANewCancellerHasTheWholeWait(t *testing.T) {
	for name, change := range map[string]func(*fixture){
		"another canceller": func(f *fixture) {
			f.lane.canceller.Address = somebody.String()
			params := f.params()
			params.CancellerAddress = somebody.String()
			require.NoError(f.t, f.k.Params.Set(f.ctx, params))
		},
		"other members of the canceller":  func(f *fixture) { f.lane.canceller.MemberVersion++ },
		"other members of the foundation": func(f *fixture) { f.lane.foundation.MemberVersion++ },
	} {
		t.Run(name, func(t *testing.T) {
			f := newLane(t, 4)
			f.waiting(laneContent("fix"))
			f.jump(types.EmergencyWaitSeconds, types.EmergencyWaitBlocks)
			change(f)
			f.end()
			require.Equal(t, signing, f.latest().Status)
			require.Equal(t, uint64(f.ctx.BlockHeight()), f.latest().AgreedHeight)
			f.advance(types.EmergencyWaitSeconds-1, types.EmergencyWaitBlocks)
			require.Equal(t, signing, f.latest().Status)
			f.advance(1, 1)
			require.Equal(t, planned, f.latest().Status)
		})
	}
	for name, change := range map[string]func(*fixture){
		"no canceller": func(f *fixture) {
			params := f.params()
			params.CancellerAddress = ""
			require.NoError(f.t, f.k.Params.Set(f.ctx, params))
		},
		"a canceller who may not refuse": func(f *fixture) { f.lane.canceller.Address = "" },
		"no foundation":                  func(f *fixture) { f.lane.noFoundation = true },
	} {
		t.Run(name, func(t *testing.T) {
			f := newLane(t, 4)
			f.waiting(laneContent("fix"))
			f.jump(types.EmergencyWaitSeconds, types.EmergencyWaitBlocks)
			change(f)
			f.end()
			f.requireUntouched("nobody could refuse")
			g := newLane(t, 4)
			change(g)
			require.ErrorIs(t, g.proposeEmergency(laneContent("fix")), types.ErrEmergencySeat)
		})
	}
}

func TestTheCancellerRefuses(t *testing.T) {
	reach := map[string]func(*fixture){
		"before enough agreed": func(f *fixture) {
			require.NoError(f.t, f.proposeEmergency(laneContent("fix")))
			f.sign(0, 2)
			f.advance(1, 1)
		},
		"during the wait":          func(f *fixture) { f.waiting(laneContent("fix")); f.jump(hour, 5_400) },
		"after the plan":           func(f *fixture) { f.planned(laneContent("fix")); f.jump(1, 1) },
		"a block before it runs":   func(f *fixture) { f.planned(laneContent("fix")); f.jump(6_000, 8_999) },
		"in the block that ran it": func(f *fixture) { f.planned(laneContent("fix")); f.carryOut() },
	}
	for name, arrive := range reach {
		t.Run(name, func(t *testing.T) {
			f := newLane(t, 4)
			arrive(f)
			require.ErrorIs(t, f.k.VetoEmergencyFor(f.ctx, somebody.String(), 1, "no"), types.ErrInvalidCanceller)
			require.ErrorIs(t, f.k.VetoEmergencyFor(f.ctx, foundationAddress, 1, "no"), types.ErrInvalidCanceller)
			require.ErrorIs(t, f.k.VetoEmergencyFor(f.ctx, brake.String(), 1, ""), types.ErrInvalidReason)
			require.ErrorIs(t, f.k.VetoEmergencyFor(f.ctx, brake.String(), 2, "no"), types.ErrEmergencyNotOpen)
			if name == "in the block that ran it" {
				require.ErrorIs(t, f.veto(), types.ErrEmergencyNotOpen)
				f.end()
				require.Equal(t, carried, f.latest().Status)
				require.ErrorIs(t, f.k.CheckEmergencyOpen(f.ctx, 1), types.ErrEmergencyNotOpen)
				return
			}
			require.NoError(t, f.k.CheckEmergencyOpen(f.ctx, 1))
			require.NoError(t, f.veto())
			require.Equal(t, vetoed, f.latest().Status)
			require.Equal(t, "not this one", f.latest().FinishReason)
			require.Empty(t, f.plan().Name)
			require.ErrorIs(t, f.veto(), types.ErrEmergencyNotOpen)
			f.advance(types.EmergencyWaitSeconds, types.EmergencyWaitBlocks)
			require.Empty(t, f.plan().Name)
			require.Equal(t, vetoed, f.latest().Status)
		})
	}
}

func TestAConsentIsForOneContentOnly(t *testing.T) {
	f := newLane(t, 4)
	base := laneContent("fix")
	base.ReplacesName, base.ReplacesHeight, base.ReplacesInfo = "next", 5, "notes"
	hash := func(chain string, id uint64, change func(*types.EmergencyUpgradeContentV1)) string {
		content := base
		content.Binaries = slices.Clone(base.Binaries)
		change(&content)
		digest, err := content.Hash(chain, id)
		require.NoError(t, err)
		return digest
	}
	same := func(*types.EmergencyUpgradeContentV1) {}
	seen := map[string]string{hash("chain", 1, same): "itself"}
	for name, digest := range map[string]string{
		"id":              hash("chain", 2, same),
		"chain":           hash("other", 1, same),
		"name":            hash("chain", 1, func(c *types.EmergencyUpgradeContentV1) { c.Name = "fix2" }),
		"digest":          hash("chain", 1, func(c *types.EmergencyUpgradeContentV1) { c.Binaries[0] = "linux/amd64:" + strings.Repeat("cd", 32) }),
		"platform":        hash("chain", 1, func(c *types.EmergencyUpgradeContentV1) { c.Binaries[0] = "linux/arm64:" + strings.Repeat("ab", 32) }),
		"reference":       hash("chain", 1, func(c *types.EmergencyUpgradeContentV1) { c.Reference = "TO-2" }),
		"replaced name":   hash("chain", 1, func(c *types.EmergencyUpgradeContentV1) { c.ReplacesName = "other" }),
		"replaced height": hash("chain", 1, func(c *types.EmergencyUpgradeContentV1) { c.ReplacesHeight = 6 }),
		"replaced info":   hash("chain", 1, func(c *types.EmergencyUpgradeContentV1) { c.ReplacesInfo = "" }),
	} {
		require.NotContains(t, seen, digest, name)
		seen[digest] = name
	}

	require.NoError(t, f.proposeEmergency(laneContent("fix")))
	old := f.latest()
	message := &types.MsgSignEmergencyUpgrade{ValidatorAddress: validatorAddress(0), EmergencyId: old.Id, ContentHash: old.ContentHash}
	_, err := f.server.SignEmergencyUpgrade(f.ctx, message)
	require.NoError(t, err)
	require.NoError(t, f.withdraw())
	require.NoError(t, f.proposeEmergency(laneContent("fix")))
	require.Equal(t, uint64(2), f.latest().Id)
	require.False(t, slices.ContainsFunc(f.latest().Signers, func(s types.EmergencySignerV1) bool { return s.Signed }))
	_, err = f.server.SignEmergencyUpgrade(f.ctx, message)
	require.ErrorIs(t, err, types.ErrEmergencyNotOpen, "an old consent")
	message.EmergencyId = 2
	_, err = f.server.SignEmergencyUpgrade(f.ctx, message)
	require.ErrorIs(t, err, types.ErrEmergencyMismatch)
}

func ordinary(name string, height int64) sdk.Msg {
	return &upgradetypes.MsgSoftwareUpgrade{Authority: govAddress.String(), Plan: upgradetypes.Plan{Name: name, Height: height, Info: "notes"}}
}

func TestAnOrdinaryUpgradeBesideTheLane(t *testing.T) {
	replacing := func(height int64) types.EmergencyUpgradeContentV1 {
		content := laneContent("fix")
		content.ReplacesName, content.ReplacesHeight, content.ReplacesInfo = "next", uint64(height), "notes"
		return content
	}
	next := func(height int64) upgradetypes.Plan {
		return upgradetypes.Plan{Name: "next", Height: height, Info: "notes"}
	}
	start := func(t *testing.T, height int64) *fixture {
		f := newLane(t, 4)
		require.NoError(t, f.upgrades.ScheduleUpgrade(f.ctx, next(height)))
		return f
	}
	t.Run("it has to name the plan in force", func(t *testing.T) {
		f := start(t, 200_000)
		wrong := replacing(200_000)
		wrong.ReplacesInfo = ""
		for _, content := range []types.EmergencyUpgradeContentV1{laneContent("fix"), replacing(200_001), wrong} {
			require.ErrorIs(t, f.proposeEmergency(content), types.ErrInvalidEmergency)
		}
		g := newLane(t, 4)
		require.ErrorIs(t, g.proposeEmergency(replacing(200_000)), types.ErrInvalidEmergency)
		f.planned(replacing(200_000))
		require.Equal(t, "fix", f.plan().Name)
		f.carryOut()
		f.end()
		require.Equal(t, carried, f.latest().Status)
		require.Empty(t, f.plan().Name, "the replaced one does not come back")
	})
	t.Run("a refusal brings it back", func(t *testing.T) {
		for spare, want := range map[int64]string{0: "next", -1: ""} {
			f := newLane(t, 4)
			at := f.ctx.BlockHeight() + 1 + int64(types.EmergencyWaitBlocks) + 1 + 9_000 + spare
			require.NoError(t, f.upgrades.ScheduleUpgrade(f.ctx, next(at)))
			f.planned(replacing(at))
			f.jump(1, 1)
			require.NoError(t, f.veto())
			require.Equal(t, want, f.plan().Name)
			if want != "" {
				require.Equal(t, next(at), f.plan())
			}
		}
	})
	t.Run("one that falls due during the wait runs", func(t *testing.T) {
		f := newLane(t, 4)
		f.queue(ordinary("next", 1_000_000))
		f.jump(47*hour, 100)
		f.waiting(laneContent("fix"))
		f.advance(hour, 5_400)
		require.Equal(t, "next", f.plan().Name)
		f.advance(1, 1)
		require.Equal(t, obsolete, f.latest().Status)
		f.advance(types.EmergencyWaitSeconds, types.EmergencyWaitBlocks)
		require.Equal(t, next(1_000_000), f.plan())
		again := replacing(1_000_000)
		require.NoError(t, f.proposeEmergency(again), "without a pause")
	})
	t.Run("governance cancels the replaced plan during the wait", func(t *testing.T) {
		f := start(t, 200_000)
		f.waiting(replacing(200_000))
		require.NoError(t, f.upgrades.ClearUpgradePlan(f.ctx))
		f.advance(types.EmergencyWaitSeconds, types.EmergencyWaitBlocks)
		require.Equal(t, obsolete, f.latest().Status)
		require.Empty(t, f.plan().Name)
	})
	t.Run("another upgrade ran during the wait", func(t *testing.T) {
		f := newLane(t, 4)
		f.waiting(laneContent("fix"))
		require.NoError(t, f.upgrades.ScheduleUpgrade(f.ctx, next(f.ctx.BlockHeight()+5)))
		f.carryOut()
		f.end()
		require.Equal(t, obsolete, f.latest().Status)
		require.Equal(t, "another upgrade was done since", f.latest().FinishReason)
	})
	t.Run("the name was used during the wait", func(t *testing.T) {
		f := newLane(t, 4)
		f.waiting(laneContent("fix"))
		require.NoError(t, f.upgrades.ScheduleUpgrade(f.ctx, upgradetypes.Plan{Name: "fix", Height: f.ctx.BlockHeight() + 5}))
		f.carryOut()
		f.end()
		require.Equal(t, obsolete, f.latest().Status)
		require.Equal(t, "an upgrade of this name was done", f.latest().FinishReason)
	})
	t.Run("one that falls due after the plan waits", func(t *testing.T) {
		f := newLane(t, 4)
		update := f.paramsUpdate(func(p *types.TimelockParamsV1) { p.MaxExecutionsPerBlock = 1 })
		_, err := f.server.UpdateTimelockParams(f.ctx, update)
		require.NoError(t, err)
		upgrade := f.queue(ordinary("next", 1_000_000))
		behind := f.queue(spend("good", 1))
		f.jump(47*hour-types.EmergencyWaitSeconds, 100)
		f.planned(laneContent("fix"))
		f.advance(hour, 5_400)
		require.Equal(t, queued, f.status(upgrade))
		require.Equal(t, executed, f.status(behind), "what is behind it goes on")
		require.Equal(t, "fix", f.plan().Name)
		f.carryOut()
		f.end()
		require.Equal(t, carried, f.latest().Status)
		f.advance(1, 1)
		require.Equal(t, executed, f.status(upgrade))
		require.Equal(t, next(1_000_000), f.plan())
	})
	t.Run("governance cancels the emergency plan", func(t *testing.T) {
		f := newLane(t, 4)
		f.planned(laneContent("fix"))
		require.NoError(t, f.upgrades.ClearUpgradePlan(f.ctx))
		require.ErrorIs(t, f.veto(), types.ErrEmergencyNotOpen, "a refusal clears only its own plan")
		f.end()
		require.Equal(t, obsolete, f.latest().Status)
		require.NoError(t, f.proposeEmergency(laneContent("fix")), "without a pause")
	})
	t.Run("a plan someone else wrote is not cleared", func(t *testing.T) {
		f := newLane(t, 4)
		f.planned(laneContent("fix"))
		require.NoError(t, f.upgrades.ScheduleUpgrade(f.ctx, next(900_000)))
		require.ErrorIs(t, f.veto(), types.ErrEmergencyNotOpen)
		require.Equal(t, next(900_000), f.plan())
	})
}

// laterBinary has no upgrade handlers.
type laterBinary struct{ UpgradePlans }

func (laterBinary) HasHandler(string) bool { return false }

func TestTheNameOfAnEmergencyUpgrade(t *testing.T) {
	f := newLane(t, 4)
	f.upgrades.SetUpgradeHandler("known", nil)
	require.ErrorIs(t, f.proposeEmergency(laneContent("known")), types.ErrInvalidEmergency, "this binary has it")
	require.NoError(t, f.upgrades.ScheduleUpgrade(f.ctx, upgradetypes.Plan{Name: "old", Height: 20}))
	f.carryOut()
	require.ErrorContains(t, f.proposeEmergency(laneContent("old")), "this binary already has")
	require.ErrorIs(t, f.proposeEmergency(laneContent("")), types.ErrInvalidEmergency)
	// A later binary may have dropped the handler; the chain still knows the name.
	f.k.SetEmergencyDeps(EmergencyDeps{Upgrades: laterBinary{f.upgrades}, Seats: f.lane, Validators: f.lane})
	require.ErrorContains(t, f.proposeEmergency(laneContent("old")), "was done at 20")

	// The nodes that change the binary early must decide like the others.
	early := newLane(t, 4)
	early.waiting(laneContent("fix"))
	early.upgrades.SetUpgradeHandler("fix", nil)
	early.advance(types.EmergencyWaitSeconds, types.EmergencyWaitBlocks)
	require.Equal(t, planned, early.latest().Status)
}

func TestTheTimeToAgree(t *testing.T) {
	t.Run("too few until the end", func(t *testing.T) {
		f := newLane(t, 4)
		require.NoError(t, f.proposeEmergency(laneContent("fix")))
		f.sign(0, 2)
		f.advance(day-1, 1)
		require.Equal(t, signing, f.latest().Status)
		f.advance(1, 1)
		require.Equal(t, lapsed, f.latest().Status)
		require.ErrorIs(t, f.proposeEmergency(laneContent("fix")), types.ErrEmergencyBusy)
		f.advance(day-1, 1)
		require.ErrorIs(t, f.proposeEmergency(laneContent("fix")), types.ErrEmergencyBusy)
		f.advance(1, 1)
		require.NoError(t, f.proposeEmergency(laneContent("fix")))
	})
	t.Run("enough again before the end", func(t *testing.T) {
		f := newLane(t, 4)
		f.waiting(laneContent("fix"))
		require.NoError(t, f.trySign(0, true))
		f.advance(day-10, 1)
		f.requireUntouched("one took it back")
		require.NoError(t, f.trySign(0, false))
		f.advance(1, 1)
		f.advance(types.EmergencyWaitSeconds, types.EmergencyWaitBlocks)
		require.Equal(t, planned, f.latest().Status, "the wait may end after the time to agree")
	})
	t.Run("too few after the end", func(t *testing.T) {
		f := newLane(t, 4)
		require.NoError(t, f.proposeEmergency(laneContent("fix")))
		f.advance(day-10, 1)
		f.sign(0, 3)
		f.advance(1, 1)
		f.advance(hour, 5_400)
		require.Equal(t, signing, f.latest().Status)
		require.NoError(t, f.trySign(0, true))
		f.end()
		require.Equal(t, lapsed, f.latest().Status, "at once")
	})
	t.Run("a consent cannot be taken back after the plan", func(t *testing.T) {
		f := newLane(t, 4)
		f.planned(laneContent("fix"))
		require.ErrorIs(t, f.trySign(0, true), types.ErrEmergencyNotOpen)
		require.ErrorIs(t, f.withdraw(), types.ErrEmergencyNotOpen)
	})
	t.Run("three times", func(t *testing.T) {
		f := newLane(t, 4)
		require.NoError(t, f.proposeEmergency(laneContent("fix")))
		for range 3 {
			require.NoError(t, f.trySign(0, false))
			require.NoError(t, f.trySign(0, false), "a repeat changes nothing")
			require.NoError(t, f.trySign(0, true))
		}
		require.ErrorIs(t, f.trySign(0, false), types.ErrEmergencySigner)
	})
}

func TestOneProposalAtATime(t *testing.T) {
	f := newLane(t, 4)
	require.NoError(t, f.proposeEmergency(laneContent("one")))
	require.ErrorIs(t, f.proposeEmergency(laneContent("two")), types.ErrEmergencyBusy)
	require.ErrorIs(t, f.k.WithdrawEmergencyFor(f.ctx, brake.String(), 1, "no"), types.ErrEmergencySeat)
	require.ErrorIs(t, f.k.WithdrawEmergencyFor(f.ctx, foundationAddress, 1, ""), types.ErrInvalidReason)
	require.NoError(t, f.withdraw())
	require.Equal(t, withdrawn, f.latest().Status)
	require.NoError(t, f.proposeEmergency(laneContent("two")), "at once after taking one back")
	require.NoError(t, f.withdraw())
	f.jump(hour, 1)
	require.NoError(t, f.proposeEmergency(laneContent("three")))
	require.NoError(t, f.withdraw())
	require.ErrorIs(t, f.proposeEmergency(laneContent("four")), types.ErrEmergencyBusy, "three in 24 hours")
	f.jump(day-hour-1, 1)
	require.ErrorIs(t, f.proposeEmergency(laneContent("four")), types.ErrEmergencyBusy)
	f.jump(1, 1)
	require.NoError(t, f.proposeEmergency(laneContent("four")))

	require.NoError(t, f.veto())
	f.jump(day-1, 1)
	require.ErrorIs(t, f.proposeEmergency(laneContent("five")), types.ErrEmergencyBusy, "24 hours after a refusal")
	f.jump(1, 1)
	again := laneContent("four")
	again.Reference = "TO-9"
	require.ErrorIs(t, f.proposeEmergency(again), types.ErrEmergencyRefused, "the same binaries under another number")
	again.Binaries = []string{"linux/amd64:" + strings.Repeat("cd", 32)}
	require.NoError(t, f.proposeEmergency(again))
}

func TestWhoMayPropose(t *testing.T) {
	f := newLane(t, 4)
	for _, address := range []string{brake.String(), govAddress.String(), ""} {
		require.ErrorIs(t, f.k.ProposeEmergencyFor(f.ctx, address, laneContent("fix")), types.ErrEmergencySeat)
	}
	closed := newFixture(t)
	closed.resetHost(4)
	require.ErrorIs(t, closed.proposeEmergency(laneContent("fix")), types.ErrEmergencyClosed)
	closed.ctx = closed.ctx.WithChainID("trueopen-1")
	require.NoError(t, closed.proposeEmergency(laneContent("fix")), "a mainnet always has the lane")
	for name, seats := range map[string]EmergencyDeps{"nothing": {}, "no validators": {Upgrades: f.upgrades, Seats: f.lane}} {
		g := newLane(t, 4)
		g.k.SetEmergencyDeps(seats)
		require.Error(t, g.k.CheckWiring(), name)
	}
	require.NoError(t, f.k.CheckWiring())
}

func TestAConsentIsADutyOnlyWhileItChangesSomething(t *testing.T) {
	f := newLane(t, 4)
	require.NoError(t, f.proposeEmergency(laneContent("fix")))
	message := func(validator int, withdraw bool) *types.MsgSignEmergencyUpgrade {
		return &types.MsgSignEmergencyUpgrade{ValidatorAddress: validatorAddress(validator), EmergencyId: 1, ContentHash: f.latest().ContentHash, Withdraw: withdraw}
	}
	duty := func(m *types.MsgSignEmergencyUpgrade) bool { _, open := f.k.EmergencyDuty(f.ctx, m); return open }
	require.True(t, duty(message(0, false)))
	require.False(t, f.latest().Signers[0].Signed, "asking changes nothing")
	require.False(t, duty(message(0, true)), "nothing to take back")
	require.False(t, duty(message(9, false)), "no validator")
	wrong := message(0, false)
	wrong.ContentHash = strings.Repeat("00", 32)
	require.False(t, duty(wrong))
	f.sign(0, 1)
	require.False(t, duty(message(0, false)), "twice")
	require.True(t, duty(message(0, true)))
	require.NoError(t, f.withdraw())
	require.False(t, duty(message(1, false)))
}

func TestTheLaneSurvivesAnExport(t *testing.T) {
	for name, reach := range map[string]func(*fixture){
		"agreeing": func(f *fixture) { require.NoError(f.t, f.proposeEmergency(laneContent("fix"))); f.sign(0, 2) },
		"waiting":  func(f *fixture) { f.waiting(laneContent("fix")) },
		"planned":  func(f *fixture) { f.planned(laneContent("fix")) },
		"refused":  func(f *fixture) { f.planned(laneContent("fix")); require.NoError(f.t, f.veto()) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newLane(t, 4)
			reach(f)
			exported, err := f.k.ExportGenesis(f.ctx)
			require.NoError(t, err)
			require.NoError(t, exported.Validate())
			g := newFixtureFrom(t, *exported)
			g.resetHost(4)
			g.ctx = g.ctx.WithBlockHeight(f.ctx.BlockHeight()).WithBlockTime(f.ctx.BlockTime())
			again, err := g.k.ExportGenesis(g.ctx)
			require.NoError(t, err)
			require.NoError(t, again.Validate())
			switch name {
			case "agreeing", "waiting", "planned":
				// The validators choose the binary they start the export with.
				require.Equal(t, obsolete, g.latest().Status)
				require.NotZero(t, g.latest().FinishedHeight)
				g.advance(types.EmergencyWaitSeconds, types.EmergencyWaitBlocks)
				plan, err := g.k.upgradePlan(g.ctx)
				require.NoError(t, err)
				require.Empty(t, plan.Name)
				require.NoError(t, g.proposeEmergency(laneContent("fix")))
			case "refused":
				require.Equal(t, exported, again)
				g.jump(day, 1)
				require.ErrorIs(t, g.proposeEmergency(laneContent("fix")), types.ErrEmergencyRefused)
			}
		})
	}
}

// laneModel says what the lane has to do, from the three conditions alone.
type laneModel struct {
	signed           map[int]bool
	since, sinceTime uint64 // when all conditions began to hold without a break
	sameGroup        bool
	seats            string
	ordinary         upgradetypes.Plan // the ordinary plan that is in force or replaced
	emergency        bool              // an emergency plan is in force
}

// Random orders of everything that can happen. There is never an emergency plan without
// the three conditions, and no ordinary plan goes without a reason.
func TestRandomOrdersOfTheLane(t *testing.T) {
	const orders = 10_000
	base := newLane(t, 5)
	started := base.ctx
	plans, refusals, restored := 0, 0, 0
	for order := range orders {
		f := *base
		f.ctx, _ = started.CacheContext()
		f.resetHost(5)
		random := rand.New(rand.NewSource(int64(order)))
		model := laneModel{signed: map[int]bool{}}
		proposals, names := 0, 0
		for range 30 {
			f.jump([]uint64{1, hour, 6 * hour, 12 * hour, 49 * hour}[random.Intn(5)], []uint64{1, 5_400, 32_400, 64_800, 259_200}[random.Intn(5)])
			height, now := uint64(f.ctx.BlockHeight()), uint64(f.ctx.BlockTime().Unix())
			lane, _, err := f.k.lane(f.ctx)
			require.NoError(t, err)
			open := lane.Latest.Open()
			for range 1 + random.Intn(5) {
				switch random.Intn(12) {
				case 0, 1:
					proposals++
					content := laneContent(fmt.Sprintf("fix%d", proposals))
					if random.Intn(8) != 0 && !model.emergency {
						content.ReplacesName, content.ReplacesHeight, content.ReplacesInfo = model.ordinary.Name, uint64(model.ordinary.Height), model.ordinary.Info
					}
					if f.proposeEmergency(content) == nil {
						require.False(t, open)
						open, model.signed, model.since, model.sameGroup = true, map[int]bool{}, 0, false
					}
				case 2, 3, 4, 5, 6:
					if validator, withdraw := random.Intn(5), random.Intn(10) == 0; open && f.trySign(validator, withdraw) == nil {
						model.signed[validator] = !withdraw
					}
				case 7:
					if random.Intn(3) == 0 && open && f.veto() == nil {
						refusals++
						open = false
						if model.emergency {
							model.emergency = false
							if model.ordinary.Name != "" && uint64(model.ordinary.Height) >= height+9_000 {
								restored++
							} else {
								model.ordinary = upgradetypes.Plan{}
							}
						}
					}
				case 8:
					if random.Intn(3) == 0 && open && f.withdraw() == nil {
						open = false
					}
				case 9:
					validator := &f.lane.validators[random.Intn(5)]
					validator.Active = !validator.Active || random.Intn(4) != 0
				case 10:
					if random.Intn(4) == 0 {
						f.lane.canceller.MemberVersion++
						f.lane.canceller.Members = people([]string{"vwxyz", "abcde"}[random.Intn(2)])
					}
				case 11:
					// What governance decides goes past the lane.
					if random.Intn(2) == 0 {
						require.NoError(t, f.upgrades.ClearUpgradePlan(f.ctx))
						model.ordinary, model.emergency = upgradetypes.Plan{}, false
					} else if !model.emergency {
						names++
						model.ordinary = upgradetypes.Plan{Name: fmt.Sprintf("next%d", names), Height: int64(height) + random.Int63n(600_000) + 1}
						require.NoError(t, f.upgrades.ScheduleUpgrade(f.ctx, model.ordinary))
					}
				}
			}
			agreed := 0
			for validator, yes := range model.signed {
				if yes && f.lane.validators[validator].Active {
					agreed++
				}
			}
			seats := fmt.Sprint(f.lane.canceller, f.lane.foundation)
			model.sameGroup = model.sameGroup || f.lane.canceller.Members[0] == "a"
			before := model.since
			switch {
			case agreed < 4: // of five, and each has the same power
				model.since = 0
			case model.since == 0 || model.seats != seats:
				model.since, model.sinceTime = height, now
			}
			model.seats = seats
			f.end()

			plan := f.plan()
			if strings.HasPrefix(plan.Info, "emergency upgrade") {
				if !model.emergency {
					plans++
					seconds, blocks := 12*hour, uint64(64_800)
					if model.sameGroup {
						seconds, blocks = 48*hour, 259_200
					}
					require.NotZero(t, before, "order %d: too few agreed in the last block", order)
					require.Equal(t, before, model.since, "order %d", order)
					require.GreaterOrEqual(t, now, model.sinceTime+seconds, "order %d", order)
					require.GreaterOrEqual(t, height, model.since+blocks, "order %d", order)
					require.Equal(t, model.ordinary.Name, f.latest().Content.ReplacesName, "order %d", order)
				}
				model.emergency = true
			} else {
				require.False(t, model.emergency, "order %d: the emergency plan is gone", order)
				require.Equal(t, model.ordinary, plan, "order %d", order)
			}
		}
	}
	t.Logf("%d orders: %d plans, %d refusals, %d ordinary plans came back", orders, plans, refusals, restored)
	require.Greater(t, plans, orders/100)
	require.Greater(t, refusals, orders/100)
	require.Positive(t, restored)
}
