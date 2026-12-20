package openclaw

// RefreshWaiting and Relist let a test run one refresh or list and know when
// it is over.
var (
	RefreshWaiting = (*Gateway).refreshWaiting
	Relist         = (*Gateway).relist
)
