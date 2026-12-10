//go:build !linux

package readiness

import "net"

// Off Linux the page cache is not controlled and only 127.0.0.1 is bound:
// enough to run the tests, not to measure a disk.

func evict(string) error { return nil }

func syncfs(string) error { return nil }

func freeInodes(string) (int64, error) { return 0, nil }

func sourceIP(int) net.IP { return nil }
