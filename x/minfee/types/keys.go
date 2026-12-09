package types

const (
	// ModuleName defines the module name
	ModuleName = "minfee"

	// StoreKey defines the primary module store key
	StoreKey = ModuleName

	// ParamsKey defines the key used for storing module parameters
	ParamsKey = "params"

	// ClassicalAccountCutoffKey stores the first account number that the
	// app's ClassicalAccountCreationDecorator applies to.
	ClassicalAccountCutoffKey = "classical_account_cutoff"
)
