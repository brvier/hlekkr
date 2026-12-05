//go:build !unix

package node

func lockState(string) (func(), error) { return func() {}, nil }
