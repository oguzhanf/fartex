package ledger

// Limits are the caps of one analysis run and one case. The defaults are the
// named constants; tests lower them with SetLimitsForTest.
type Limits struct {
	NewEntitiesPerRun int
	NewEdgesPerRun    int
	EntitiesPerCase   int
	FindingsPerRun    int
}

var limits = Limits{
	NewEntitiesPerRun: MaxNewEntitiesPerRun,
	NewEdgesPerRun:    MaxNewEdgesPerRun,
	EntitiesPerCase:   MaxEntitiesPerCase,
	FindingsPerRun:    MaxFindingsPerRun,
}

// SetLimitsForTest replaces the limits until the test ends. It takes the test as
// an interface so that this package does not import "testing".
func SetLimitsForTest(t interface {
	Helper()
	Cleanup(func())
}, l Limits) {
	t.Helper()
	old := limits
	limits = l
	t.Cleanup(func() { limits = old })
}
