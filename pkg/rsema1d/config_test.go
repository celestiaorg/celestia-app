package rsema1d

import (
	"math/bits"
	"testing"
)

func TestConfigValidateOverflow(t *testing.T) {
	half := 1 << (bits.UintSize - 2)
	cfg := &Config{
		K:           half,
		N:           half,
		WorkerCount: 1,
	}
	if err := cfg.Validate(); err == nil {
		t.Fatalf("expected error for overflowing K=%d, N=%d, got nil", cfg.K, cfg.N)
	}
}
