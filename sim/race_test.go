//go:build race

package sim

// The race detector makes a scenario ten times slower, and it has little to
// find there: everything runs in one goroutine.
func init() { *seeds = 10 }
