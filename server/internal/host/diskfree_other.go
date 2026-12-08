//go:build !unix

package host

func diskFreeMiB(string) (int64, bool) { return 0, false }
