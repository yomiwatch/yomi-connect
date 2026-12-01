package api

// SetMinServerAPILevel raises the minimum for a test and returns a restore func.
func SetMinServerAPILevel(n int) (restore func()) {
	old := minServerAPILevel
	minServerAPILevel = n
	return func() { minServerAPILevel = old }
}
