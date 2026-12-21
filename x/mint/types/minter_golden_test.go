package types

import (
	"fmt"
	"testing"
	"time"

	"cosmossdk.io/math"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The tests in this file pin the exact 18-decimal results of the mint
// calculations, which use cosmossdk.io/math LegacyDec. The minter stores
// InflationRate and AnnualProvisions in state, so a change in the last
// decimal place changes the app hash. TestCalculateInflationRate compares
// float64 values and cannot see such a change.
//
// The expected values were computed once with cosmossdk.io/math v1.5.3. Do
// not update them to make a dependency bump pass: a changed value is a
// consensus-breaking change.

func TestCalculateInflationRateGolden(t *testing.T) {
	genesisTime := time.Date(2023, 10, 31, 14, 0, 0, 0, time.UTC)
	want := []string{
		"0.026700000000000000",
		"0.024911100000000000",
		"0.023242056300000000",
		"0.021684838527900000",
		"0.020231954346530700",
		"0.018876413405313143",
		"0.017611693707157163",
		"0.016431710228777633",
		"0.015330785643449531",
		"0.015000000000000000",
		"0.015000000000000000",
		"0.015000000000000000",
		"0.015000000000000000",
	}
	minter := DefaultMinter()
	for year, w := range want {
		t.Run(fmt.Sprintf("year %d", year), func(t *testing.T) {
			// One nanosecond before the end of the year, so the year has not
			// rolled over yet.
			blockTime := genesisTime.Add(time.Duration(int64(year+1)*NanosecondsPerYear - 1))
			ctx := sdk.NewContext(nil, tmproto.Header{}, false, nil).WithBlockTime(blockTime)
			assert.Equal(t, w, minter.CalculateInflationRate(ctx, genesisTime).String())
		})
	}
}

// TestAnnualAndBlockProvisionGolden pins the annual provisions that
// x/mint/keeper.BeginBlocker computes (inflation rate times total supply) and
// the block provisions for block intervals that do not divide a year evenly.
func TestAnnualAndBlockProvisionGolden(t *testing.T) {
	genesisTime := time.Date(2023, 10, 31, 14, 0, 0, 0, time.UTC)
	totalSupply := math.NewInt(1_163_455_783_123_456) // utia, not a round number
	elapsed := []time.Duration{
		time.Nanosecond,
		6 * time.Second,
		6*time.Second + 123_456_789*time.Nanosecond,
		11*time.Second + 999_999_999*time.Nanosecond,
		time.Hour,
	}
	testCases := []struct {
		year             int64
		annualProvisions string
		blockProvisions  []int64
	}{
		{1, "28982963358966.724761600000000000", []int64{0, 5510601, 5623988, 11021202, 3306360769}},
		{4, "23538984288360.885057843394099200", []int64{0, 4475524, 4567613, 8951048, 2685314584}},
		{9, "17451836746851.840000000000000000", []int64{0, 3318160, 3386435, 6636320, 1990896088}},
	}
	minter := DefaultMinter()
	for _, tc := range testCases {
		t.Run(fmt.Sprintf("year %d", tc.year), func(t *testing.T) {
			blockTime := genesisTime.Add(time.Duration(tc.year * NanosecondsPerYear))
			ctx := sdk.NewContext(nil, tmproto.Header{}, false, nil).WithBlockTime(blockTime)
			minter.InflationRate = minter.CalculateInflationRate(ctx, genesisTime)
			minter.AnnualProvisions = minter.InflationRate.MulInt(totalSupply)
			assert.Equal(t, tc.annualProvisions, minter.AnnualProvisions.String())

			got := make([]int64, 0, len(elapsed))
			for _, d := range elapsed {
				provision, err := minter.CalculateBlockProvision(blockTime.Add(d), blockTime)
				require.NoError(t, err)
				got = append(got, provision.Amount.Int64())
			}
			assert.Equal(t, tc.blockProvisions, got)
		})
	}
}

// TestLegacyDecRoundingGolden pins the LegacyDec rounding that the mint and
// fee code depend on: Quo and Mul round half to even at 18 decimals, Power
// rounds after each step, Ceil rounds toward +infinity and TruncateInt
// rounds toward zero.
func TestLegacyDecRoundingGolden(t *testing.T) {
	dec := math.LegacyMustNewDecFromStr
	testCases := []struct {
		name string
		got  math.LegacyDec
		want string
	}{
		{"1/3", math.LegacyOneDec().Quo(math.LegacyNewDec(3)), "0.333333333333333333"},
		{"2/3", math.LegacyNewDec(2).Quo(math.LegacyNewDec(3)), "0.666666666666666667"},
		{"2.5e-18 rounds", dec("0.000000000000000005").Quo(math.LegacyNewDec(2)), "0.000000000000000002"},
		{"7.5e-18 rounds", dec("0.000000000000000015").Quo(math.LegacyNewDec(2)), "0.000000000000000008"},
		{"Mul rounds", dec("0.000000000000000005").Mul(dec("0.5")), "0.000000000000000002"},
		{"Mul rounds odd", dec("0.000000000000000015").Mul(dec("0.5")), "0.000000000000000008"},
		{"0.933^8", dec("0.933").Power(8), "0.574186728219083567"},
		{"0.933^20", dec("0.933").Power(20), "0.249823262108030443"},
		{"Ceil", dec("0.000000000000000001").Ceil(), "1.000000000000000000"},
		{"Ceil negative", dec("-1.5").Ceil(), "-1.000000000000000000"},
		{"block portion", math.LegacyNewDec(6_123_456_789).Quo(math.LegacyNewDec(NanosecondsPerYear)), "0.000000194044620944"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.got.String())
		})
	}
	assert.Equal(t, "1", dec("1.999999999999999999").TruncateInt().String())
	assert.Equal(t, "-1", dec("-1.999999999999999999").TruncateInt().String())
}
