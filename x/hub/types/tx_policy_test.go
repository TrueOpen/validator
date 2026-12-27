package types

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTxPolicyParamsValidate(t *testing.T) {
	require.NoError(t, TxPolicyParamsV1{}.Validate())
	require.NoError(t, RecommendedTxPolicyParams().Validate())
	require.NoError(t, RecommendedTestnetTxPolicyParams().Validate())
	require.ErrorIs(t, TxPolicyParamsV1{MinGasPriceNumerator: 1}.Validate(), ErrInvalidTxPolicy, "off has one form")

	const commit = "/task.v1.MsgSubmitVerifyCommit"
	for name, change := range map[string]func(*TxPolicyParamsV1){
		"unknown rule":            func(p *TxPolicyParamsV1) { p.RuleVersion = 2 },
		"no price":                func(p *TxPolicyParamsV1) { p.MinGasPriceNumerator = 0 },
		"no denominator":          func(p *TxPolicyParamsV1) { p.MinGasPriceDenominator = 0 },
		"price above the limit":   func(p *TxPolicyParamsV1) { p.MinGasPriceNumerator, p.MinGasPriceDenominator = 1001, 1 },
		"duty gas too low":        func(p *TxPolicyParamsV1) { p.MaxDutyTxGasNode = 300_000 },
		"commit gas too low":      func(p *TxPolicyParamsV1) { p.DutyGasCaps[2].Gas = 100_000 },
		"gateway gas too low":     func(p *TxPolicyParamsV1) { p.MaxExemptTxGasGateway = 1_000_000 },
		"quota below one message": func(p *TxPolicyParamsV1) { p.GatewayQuotaGas = 1_000_000 },
		"no refill":               func(p *TxPolicyParamsV1) { p.GatewayQuotaRefillBlocks = 0 },
		"no reserve":              func(p *TxPolicyParamsV1) { p.GatewayReserveIntervalBlocks = 0 },
		"custody without refill":  func(p *TxPolicyParamsV1) { p.CustodyQuotaRefillBlocks = 0 },
		"caps unsorted": func(p *TxPolicyParamsV1) {
			p.DutyGasCaps[0], p.DutyGasCaps[1] = p.DutyGasCaps[1], p.DutyGasCaps[0]
		},
		"cap of another message": func(p *TxPolicyParamsV1) { p.DutyGasCaps[0].TypeUrl = "/a" },
		"a duty disabled":        func(p *TxPolicyParamsV1) { p.DisabledExemptTypeUrls = []string{commit} },
		"an answer disabled": func(p *TxPolicyParamsV1) {
			p.DisabledExemptTypeUrls = []string{"/task.v1.MsgRespondDispatchChallenge"}
		},
		"unknown disabled": func(p *TxPolicyParamsV1) { p.DisabledExemptTypeUrls = []string{"/cosmos.bank.v1beta1.MsgSend"} },
		"disabled twice": func(p *TxPolicyParamsV1) {
			p.DisabledExemptTypeUrls = []string{"/task.v1.MsgRecordDispatch", "/task.v1.MsgRecordDispatch"}
		},
	} {
		params := RecommendedTxPolicyParams()
		change(&params)
		require.ErrorIs(t, params.Validate(), ErrInvalidTxPolicy, name)
	}
	params := RecommendedTxPolicyParams()
	params.ChallengeQuotaGas, params.ChallengeQuotaRefillBlocks, params.MaxChallengeTxGas = 0, 0, 0
	params.DisabledExemptTypeUrls = []string{"/task.v1.MsgBuilderHeartbeat"}
	require.NoError(t, params.Validate())
}

func TestTxPolicyRequiredFeeRoundsUp(t *testing.T) {
	params := RecommendedTxPolicyParams()
	for gas, want := range map[uint64]string{0: "0", 1: "6", 4: "21", 100_000: "525000", math.MaxUint64: "96845406386975145979"} {
		require.Equal(t, want, params.RequiredFee(gas).String())
	}
}

func TestTxPolicyPriceStep(t *testing.T) {
	price := func(numerator, denominator uint64) TxPolicyParamsV1 {
		return TxPolicyParamsV1{RuleVersion: 1, MinGasPriceNumerator: numerator, MinGasPriceDenominator: denominator}
	}
	off := TxPolicyParamsV1{}
	require.NoError(t, off.ValidateStep(price(1000, 1)))
	require.NoError(t, price(1000, 1).ValidateStep(off))
	require.NoError(t, price(21, 4).ValidateStep(price(210, 4)))
	require.NoError(t, price(21, 4).ValidateStep(price(21, 40)))
	require.ErrorIs(t, price(21, 4).ValidateStep(price(211, 4)), ErrTxPolicyStep)
	require.ErrorIs(t, price(21, 4).ValidateStep(price(21, 41)), ErrTxPolicyStep)
}

func TestProtocolQuotaRefills(t *testing.T) {
	row := ProtocolQuotaState{UsedGas: 900, UpdatedHeight: 100}
	require.Equal(t, uint64(900), row.UsedAt(100, 1_000, 100))
	require.Equal(t, uint64(890), row.UsedAt(101, 1_000, 100))
	require.Equal(t, uint64(0), row.UsedAt(190, 1_000, 100))
	require.Equal(t, uint64(0), row.UsedAt(200, 1_000, 100))
	require.Equal(t, uint64(0), row.UsedAt(1, 1_000, 100), "a chain restarted from an export")
	big := ProtocolQuotaState{UsedGas: maxTxPolicyGas, UpdatedHeight: 1}
	require.Equal(t, maxTxPolicyGas/2, big.UsedAt(1+maxTxPolicyBlocks/2, maxTxPolicyGas, maxTxPolicyBlocks))
}

func TestTxPolicyGenesis(t *testing.T) {
	gs := *DefaultGenesis()
	require.Nil(t, gs.TxPolicy)
	require.NoError(t, validateTxPolicyGenesis(gs))
	row := ProtocolQuotaState{BucketKind: ProtocolQuotaBucketKind_PROTOCOL_QUOTA_BUCKET_KIND_GATEWAY, HolderAddress: "a", UsedGas: 1, UpdatedHeight: 1}
	gs.ProtocolQuotas = []ProtocolQuotaState{row}
	require.Error(t, validateTxPolicyGenesis(gs))
	gs.TxPolicy = &TxPolicyState{Version: 1, Params: RecommendedTxPolicyParams()}
	require.NoError(t, validateTxPolicyGenesis(gs))
	gs.ProtocolQuotas = []ProtocolQuotaState{row, row}
	require.ErrorContains(t, validateTxPolicyGenesis(gs), "duplicate")
	row.BucketKind = 9
	gs.ProtocolQuotas = []ProtocolQuotaState{row}
	require.Error(t, validateTxPolicyGenesis(gs))
	gs.ProtocolQuotas, gs.TxPolicy.Version = nil, 0
	require.Error(t, validateTxPolicyGenesis(gs))
}
