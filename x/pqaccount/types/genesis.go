package types

// DefaultGenesis returns the default genesis state: ML-DSA-65 keys disabled.
func DefaultGenesis() *GenesisState {
	return &GenesisState{Params: DefaultParams()}
}

// DefaultParams returns the default parameters: ML-DSA-65 keys disabled.
func DefaultParams() Params {
	return Params{MlDsa65Enabled: false}
}
