//go:build !darwin && !linux

package engine

// onNetworkFS cannot tell local from remote here, so every foreign-host lock
// keeps the conservative behaviour: never cleared, never joined.
func onNetworkFS(string) bool { return true }
