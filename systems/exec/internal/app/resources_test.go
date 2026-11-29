package app

import (
	"testing"
	"testing/fstest"
)

func TestReadCPUAndMemoryUsesTightestVisibleCgroupLimits(t *testing.T) {
	t.Parallel()
	system := fstest.MapFS{
		"proc/cpuinfo": {
			Data: []byte("processor\t: 0\nmodel name\t: Test CPU\n"),
		},
		"proc/meminfo": {
			Data: []byte("MemTotal: 32768000 kB\nMemAvailable: 8000000 kB\n"),
		},
		"proc/self/cgroup":                          {Data: []byte("0::/tenant/container\n")},
		"sys/fs/cgroup/tenant/cpu.max":              {Data: []byte("150000 100000\n")},
		"sys/fs/cgroup/tenant/memory.max":           {Data: []byte("4294967296\n")},
		"sys/fs/cgroup/tenant/container/cpu.max":    {Data: []byte("200000 100000\n")},
		"sys/fs/cgroup/tenant/container/memory.max": {Data: []byte("2147483648\n")},
	}
	got := readCPUAndMemory(system)
	if got.GetCpuModel() != "Test CPU" || got.GetMemoryBytes() != 32768000*1024 {
		t.Errorf("system capacity = %v, want CPU model and system RAM", got)
	}
	if got.GetCpuQuotaCores() != 1.5 || got.GetMemoryLimitBytes() != 2<<30 {
		t.Errorf("limits = %v, want 1.5 cores and 2 GiB", got)
	}
}

func TestReadCPUAndMemoryUsesNamespacedCgroupRoot(t *testing.T) {
	t.Parallel()
	system := fstest.MapFS{
		"proc/self/cgroup":         {Data: []byte("0::/\n")},
		"sys/fs/cgroup/cpu.max":    {Data: []byte("max 100000\n")},
		"sys/fs/cgroup/memory.max": {Data: []byte("3221225472\n")},
	}
	got := readCPUAndMemory(system)
	if got.GetCpuQuotaCores() != 0 || got.GetMemoryLimitBytes() != 3<<30 ||
		got.GetMemoryBytes() != 0 {
		t.Errorf("capacity = %v, want 3 GiB memory limit only", got)
	}
}
