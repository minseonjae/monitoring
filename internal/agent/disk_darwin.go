//go:build darwin

package agent

import "golang.org/x/sys/unix"

// listMounts uses getfsstat with MNT_NOWAIT. gopsutil's disk.Partitions
// passes MNT_WAIT, which makes every filesystem refresh its statistics
// first: a dead SMB/NFS mount would then block the sampler with no deadline.
// Only the names are used here; fresh usage comes from statfsTimeout.
func listMounts() ([]mount, error) {
	n, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
	if err != nil {
		return nil, err
	}
	fs := make([]unix.Statfs_t, n+4) // room for mounts added in between
	if n, err = unix.Getfsstat(fs, unix.MNT_NOWAIT); err != nil {
		return nil, err
	}
	out := make([]mount, 0, n)
	for i := range fs[:n] {
		out = append(out, mount{
			Device:     unix.ByteSliceToString(fs[i].Mntfromname[:]),
			Mountpoint: unix.ByteSliceToString(fs[i].Mntonname[:]),
			Fstype:     unix.ByteSliceToString(fs[i].Fstypename[:]),
		})
	}
	return out, nil
}
