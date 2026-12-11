package readiness

import (
	"net"
	"os"

	"golang.org/x/sys/unix"
)

// evict drops a clean file from the page cache so the next read of it hits
// the disk.
func evict(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_DONTNEED)
}

// freeInodes is 0 where the filesystem has no fixed number of inodes.
func freeInodes(dir string) (int64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil || st.Files == 0 {
		return 0, err
	}
	return int64(st.Ffree), nil
}

func syncfs(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return unix.Syncfs(int(f.Fd()))
}

// sourceIP gives each connection its own loopback address, because the server
// caps the requests it receives at once per source IP.
func sourceIP(i int) net.IP { return net.IPv4(127, 0, 0, byte(i+1)) }
