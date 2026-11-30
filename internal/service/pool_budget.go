package service

import (
	"fmt"
	"os"
	"runtime"
	"sync"

	"golang.org/x/sys/unix"
)

// A host budget serializes VM startup reservations across pools. The kernel's
// available memory and disk readings account for already running VMs.
type hostBudget struct {
	mu     sync.Mutex
	memory uint64
	disks  map[unix.Fsid]uint64
}

type poolBudget struct {
	host                  *hostBudget
	path                  string
	disk, diskReserve     uint64
	memory, memoryReserve uint64
}

func (b *poolBudget) slots(limit int) (int, string) {
	if b == nil || limit <= 0 {
		return limit, ""
	}
	b.host.mu.Lock()
	defer b.host.mu.Unlock()
	n, _, reason := b.room(limit)
	return n, reason
}

func (b *poolBudget) reserve() (func(), string) {
	if b == nil {
		return nil, ""
	}
	h := b.host
	h.mu.Lock()
	defer h.mu.Unlock()
	n, filesystem, reason := b.room(1)
	if n == 0 {
		return nil, reason
	}
	if h.disks == nil {
		h.disks = make(map[unix.Fsid]uint64)
	}
	h.disks[filesystem] += b.disk
	h.memory += b.memory
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.memory -= b.memory
		h.disks[filesystem] -= b.disk
		if h.disks[filesystem] == 0 {
			delete(h.disks, filesystem)
		}
	}, ""
}

func (b *poolBudget) room(limit int) (int, unix.Fsid, string) {
	var disk unix.Statfs_t
	if err := unix.Statfs(b.path, &disk); err != nil {
		return 0, disk.Fsid, fmt.Sprintf("host disk space could not be measured: %v", err)
	}
	free := uint64(disk.Bavail) * uint64(disk.Bsize)
	committed := b.diskReserve + b.host.disks[disk.Fsid]
	diskSlots := (max(free, committed) - committed) / b.disk
	slots := min(uint64(limit), diskSlots)
	reason := ""
	if slots < uint64(limit) {
		reason = "host disk space is reserved for existing VM starts or host operation"
	}
	if runtime.GOOS == "linux" && b.memory > 0 && slots > 0 {
		data, err := os.ReadFile("/proc/meminfo")
		if err != nil {
			return 0, disk.Fsid, fmt.Sprintf("host memory could not be measured: %v", err)
		}
		kib, err := linuxMemoryKiB(data, "MemAvailable:")
		if err != nil {
			return 0, disk.Fsid, fmt.Sprintf("host memory could not be measured: %v", err)
		}
		memory := kib << 10
		committed := b.memoryReserve + b.host.memory
		memorySlots := (max(memory, committed) - committed) / b.memory
		if memorySlots < slots {
			slots = memorySlots
			reason = "available host memory is reserved for other VM starts or host operation"
		}
	}
	return int(slots), disk.Fsid, reason
}
