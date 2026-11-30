//go:build !unix

package driveset

func deviceOf(string) (uint64, bool) {
	return 0, false
}
