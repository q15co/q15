package app

import (
	"context"
	"io/fs"
	"os"
	"path"
	"runtime"
	"strconv"
	"strings"

	"github.com/q15co/q15/libs/exec-contract/execpb"
)

const (
	bytesPerKiB = 1 << 10
	bytesPerMiB = 1 << 20
	cgroupRoot  = "sys/fs/cgroup"
)

func probeRuntimeResources(ctx context.Context) *execpb.RuntimeResources {
	resources := readCPUAndMemory(os.DirFS("/"))
	resources.Architecture = runtime.GOARCH
	resources.LogicalCpus = int64(runtime.NumCPU())
	resources.Gpus = probeNVIDIAGPUs(ctx)
	return resources
}

func readCPUAndMemory(system fs.FS) *execpb.RuntimeResources {
	resources := &execpb.RuntimeResources{}
	cpuinfo, _ := fs.ReadFile(system, "proc/cpuinfo")
	for line := range strings.Lines(string(cpuinfo)) {
		key, value, _ := strings.Cut(line, ":")
		if strings.TrimSpace(key) == "model name" {
			resources.CpuModel = strings.TrimSpace(value)
			break
		}
	}
	meminfo, _ := fs.ReadFile(system, "proc/meminfo")
	for line := range strings.Lines(string(meminfo)) {
		value, found := strings.CutPrefix(line, "MemTotal:")
		if !found {
			continue
		}
		fields := strings.Fields(value)
		if len(fields) == 2 && fields[1] == "kB" {
			resources.MemoryBytes = parseUint(fields[0]) * bytesPerKiB
		}
		break
	}
	if group := currentCgroup(system); group != "" {
		resources.CpuQuotaCores, resources.MemoryLimitBytes = readCgroupLimits(system, group)
	}
	return resources
}

func currentCgroup(system fs.FS) string {
	data, _ := fs.ReadFile(system, "proc/self/cgroup")
	for line := range strings.Lines(string(data)) {
		group, found := strings.CutPrefix(strings.TrimSpace(line), "0::/")
		if found {
			return path.Join(cgroupRoot, strings.TrimPrefix(path.Clean("/"+group), "/"))
		}
	}
	return ""
}

func readCgroupLimits(system fs.FS, group string) (float64, uint64) {
	var cpuQuota float64
	var memoryLimit uint64
	for {
		cpuMax, _ := fs.ReadFile(system, path.Join(group, "cpu.max"))
		if quota := parseCPUQuota(string(cpuMax)); quota > 0 &&
			(cpuQuota == 0 || quota < cpuQuota) {
			cpuQuota = quota
		}
		memMax, _ := fs.ReadFile(system, path.Join(group, "memory.max"))
		if limit := parseUint(string(memMax)); limit > 0 &&
			(memoryLimit == 0 || limit < memoryLimit) {
			memoryLimit = limit
		}
		if group == cgroupRoot {
			return cpuQuota, memoryLimit
		}
		group = path.Dir(group)
	}
}

func parseCPUQuota(value string) float64 {
	fields := strings.Fields(value)
	if len(fields) != 2 {
		return 0
	}
	period := parseUint(fields[1])
	if period == 0 {
		return 0
	}
	return float64(parseUint(fields[0])) / float64(period)
}

func parseUint(value string) uint64 {
	parsed, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64)
	if err != nil {
		return 0
	}
	return parsed
}
