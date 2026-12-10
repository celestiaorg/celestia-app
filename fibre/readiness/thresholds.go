// Package readiness checks whether a host can carry a validator's stake share
// of the Fibre target load.
package readiness

import (
	"time"

	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
)

// The thresholds are PROVISIONAL: the design formulas only. The time limit is
// to be replaced with a value measured on corto-100.
const (
	thresholdVersion = "mainnet-v12-0"
	writeRate        = 2.2 * (1 << 30) // network-wide, bytes per second
	readRatio        = 2               // bytes read per byte written
	minSuccess       = 0.98            // fraction of a target that passes
)

func blockInterval() time.Duration {
	return appconsts.GetConsensusTimeouts(appconsts.Version).BlockInterval()
}
