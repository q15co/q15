package exec

import (
	"fmt"
	"strings"
)

func describeRuntime(runtime RuntimeInfo) string {
	resources := runtime.Resources
	var capacity []string
	if architecture := resources.GetArchitecture(); architecture != "" {
		capacity = append(capacity, architecture+" architecture")
	}
	if count := resources.GetLogicalCpus(); count > 0 {
		cpu := fmt.Sprintf("%d logical CPUs", count)
		if model := resources.GetCpuModel(); model != "" {
			cpu += " (" + model + ")"
		}
		capacity = append(capacity, cpu)
	}
	if quota := resources.GetCpuQuotaCores(); quota > 0 {
		capacity = append(capacity, fmt.Sprintf("a CPU quota of %g cores", quota))
	}
	memory := resources.GetMemoryBytes()
	if limit := resources.GetMemoryLimitBytes(); limit > 0 && (memory == 0 || limit < memory) {
		capacity = append(capacity, formatMemory(limit)+" RAM (cgroup limit)")
	} else if memory > 0 {
		capacity = append(capacity, formatMemory(memory)+" system RAM")
	}
	for _, gpu := range resources.GetGpus() {
		if model := gpu.GetModel(); model != "" {
			if memory := gpu.GetMemoryBytes(); memory > 0 {
				model += " (" + formatMemory(memory) + " VRAM)"
			}
			capacity = append(capacity, model)
		}
	}

	var sentences []string
	if len(capacity) > 0 {
		sentences = append(
			sentences,
			"Executor capacity at startup includes "+strings.Join(capacity, ", "),
		)
	}
	if runtime.GPUAvailable != nil {
		if *runtime.GPUAvailable {
			sentences = append(sentences, "NVIDIA GPU access is available",
				"Run `nvidia-smi -L` with `packages` omitted to list GPUs")
		} else {
			sentences = append(sentences, "NVIDIA GPU access is unavailable")
		}
	}
	if len(sentences) == 0 {
		return ""
	}
	return ". " + strings.Join(sentences, ". ") + "."
}

func formatMemory(bytes uint64) string {
	const (
		mib = 1 << 20
		gib = 1 << 30
	)
	switch {
	case bytes >= gib:
		return fmt.Sprintf("%.1f GiB", float64(bytes)/gib)
	case bytes >= mib:
		return fmt.Sprintf("%.1f MiB", float64(bytes)/mib)
	default:
		return fmt.Sprintf("%d bytes", bytes)
	}
}
