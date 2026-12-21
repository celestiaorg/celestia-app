package ante

import (
	"fmt"
	"testing"

	"cosmossdk.io/math"
	"github.com/stretchr/testify/assert"
)

// TestVerifyMinFeeGolden pins the smallest fee that verifyMinFee accepts. The
// required fee is ceil(minGasPrice * gas), computed with cosmossdk.io/math
// LegacyDec. The ante handler runs on every transaction in FinalizeBlock, so a
// change in the rounding of LegacyDec.MulInt or Ceil changes which
// transactions are valid. The expected values were computed once with
// cosmossdk.io/math v1.5.3.
func TestVerifyMinFeeGolden(t *testing.T) {
	dec := math.LegacyMustNewDecFromStr
	testCases := []struct {
		minGasPrice math.LegacyDec
		gas         uint64
		wantMinFee  int64
	}{
		{dec("0.004"), 0, 0},
		{dec("0.004"), 1, 1},
		{dec("0.004"), 250, 1},
		{dec("0.004"), 251, 2},
		{dec("0.004"), 65_000, 260},
		{dec("0.004"), 65_001, 261},
		{dec("0.004"), 1_234_567, 4939},
		{dec("0.002"), 1_234_567, 2470},
		{dec("0.000001"), 999_999, 1},
		{dec("0.000000000000000001"), 1, 1},
		{dec("0.123456789012345678"), 3, 1},
		{dec("0.333333333333333333"), 3, 1},
		{dec("0.333333333333333334"), 3, 2},
		{dec("0.004"), 18_446_744_073_709_551_615, 73_786_976_294_838_207},
	}
	for _, tc := range testCases {
		t.Run(fmt.Sprintf("%s x %d", tc.minGasPrice, tc.gas), func(t *testing.T) {
			wantMinFee := math.NewInt(tc.wantMinFee)
			assert.NoError(t, verifyMinFee(wantMinFee, tc.gas, tc.minGasPrice, "golden"))
			if tc.wantMinFee > 0 {
				assert.Error(t, verifyMinFee(wantMinFee.SubRaw(1), tc.gas, tc.minGasPrice, "golden"))
			}
		})
	}
}
