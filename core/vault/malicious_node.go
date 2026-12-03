//go:build malicious_node

package vault

// A malicious node for the acceptance tests (test/e2e): never part of a
// release build.
func init() { verifyStoredBlocks = false }
