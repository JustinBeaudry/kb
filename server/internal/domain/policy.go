package domain

import "time"

type Policy struct {
	Revision                                                    string
	Paused                                                      bool
	ExcludedPaths, ExcludedFields, AllowedModelRoutes           []string
	RawHistoryRetention, InactiveTaskRetention, BackupRetention time.Duration
	SpoolLimitBytes                                             int64
	// ShareCandidates lets every client that may read the project find the
	// project's candidates in orientation and evidence retrieval, labeled
	// unverified, as soon as they are submitted, instead of only the task that
	// submitted them. Only the owner sets it, through policy-update.
	ShareCandidates bool `json:",omitempty"`
}

// Usage deliberately distinguishes unknown settlement from measured zero.
// Unknown costs retain their reservation until a later reconciliation.
type Usage struct {
	Tokens           int64
	TokensKnown      bool
	CostMicroUSD     int64
	CostKnown        bool
	ReservedMicroUSD int64
}
