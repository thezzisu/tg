//go:build !darwin && !linux

package store

func cloneFile(src, dst string) error {
	return copySnapshotFile(src, dst)
}
