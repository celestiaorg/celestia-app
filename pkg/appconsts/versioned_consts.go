package appconsts

import "time"

// KeyRotationAppVersion is the first app version in which an account can
// replace its public key with MsgChangePubKey.
const KeyRotationAppVersion uint64 = 13

// GetUpgradeHeightDelay returns the delay in blocks after a quorum has been
// reached that the chain should upgrade to the new version.
func GetUpgradeHeightDelay(chainID string, appVersion uint64) int64 {
	if chainID == TestChainID {
		return TestUpgradeHeightDelay
	}
	if CortoV12Active(chainID, appVersion) {
		return CortoV12UpgradeHeightDelay
	}
	if chainID == CortoChainID {
		return CortoUpgradeHeightDelay
	}
	if chainID == MochaChainID {
		return MochaUpgradeHeightDelay
	}
	return MainnetUpgradeHeightDelay
}

// ConsensusTimeouts are the consensus timeouts the app returns to CometBFT.
type ConsensusTimeouts struct {
	TimeoutPropose          time.Duration
	TimeoutProposeDelta     time.Duration
	TimeoutPrevote          time.Duration
	TimeoutPrevoteDelta     time.Duration
	TimeoutPrecommit        time.Duration
	TimeoutPrecommitDelta   time.Duration
	TimeoutCommit           time.Duration
	DelayedPrecommitTimeout time.Duration
	DynamicTimeoutCommit    time.Duration
}

// BlockInterval is the expected block interval: the delayed precommit plus
// the sleep after commit, or the dynamic timeout commit floor if larger.
func (t ConsensusTimeouts) BlockInterval() time.Duration {
	return max(t.DelayedPrecommitTimeout+t.TimeoutCommit, t.DynamicTimeoutCommit)
}

// v10ConsensusTimeouts give a ~2.6s block: DelayedPrecommitTimeout + TimeoutCommit.
// App version 11, released from the v11.x branch, keeps them.
var v10ConsensusTimeouts = ConsensusTimeouts{
	TimeoutPropose:          3000 * time.Millisecond,
	TimeoutProposeDelta:     500 * time.Millisecond,
	TimeoutPrevote:          2000 * time.Millisecond,
	TimeoutPrevoteDelta:     500 * time.Millisecond,
	TimeoutPrecommit:        3000 * time.Millisecond,
	TimeoutPrecommitDelta:   500 * time.Millisecond,
	TimeoutCommit:           500 * time.Millisecond,
	DelayedPrecommitTimeout: 2100 * time.Millisecond,
}

// v12ConsensusTimeouts pace blocks with the 800ms dynamic timeout commit floor;
// TimeoutCommit keeps 100ms after commit to collect late precommits.
// DelayedPrecommitTimeout 0 disables the precommit wait in celestia-core.
var v12ConsensusTimeouts = ConsensusTimeouts{
	TimeoutPropose:          3000 * time.Millisecond,
	TimeoutProposeDelta:     500 * time.Millisecond,
	TimeoutPrevote:          2000 * time.Millisecond,
	TimeoutPrevoteDelta:     500 * time.Millisecond,
	TimeoutPrecommit:        2000 * time.Millisecond,
	TimeoutPrecommitDelta:   500 * time.Millisecond,
	TimeoutCommit:           100 * time.Millisecond,
	DelayedPrecommitTimeout: 0,
	DynamicTimeoutCommit:    800 * time.Millisecond,
}

// GetConsensusTimeouts returns the consensus timeouts for appVersion.
func GetConsensusTimeouts(appVersion uint64) ConsensusTimeouts {
	if appVersion <= 11 {
		return v10ConsensusTimeouts
	}
	return v12ConsensusTimeouts
}
