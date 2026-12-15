package seeder

// DiskUsage describes physical filesystem capacity and occupancy for a volume.
type DiskUsage struct {
	TotalBytes int64
	UsedBytes  int64
	FreeBytes  int64
}
