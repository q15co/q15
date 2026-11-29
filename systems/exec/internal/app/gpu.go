package app

import (
	"context"
	"os/exec"
	"strings"
	"time"

	"github.com/q15co/q15/libs/exec-contract/execpb"
)

const gpuProbeTimeout = 3 * time.Second

func probeNVIDIAGPUs(ctx context.Context) []*execpb.RuntimeGPU {
	ctx, cancel := context.WithTimeout(ctx, gpuProbeTimeout)
	defer cancel()

	output, err := exec.CommandContext(
		ctx, "nvidia-smi", "--query-gpu=name,memory.total", "--format=csv,noheader,nounits",
	).Output()
	if err != nil {
		return nil
	}
	var gpus []*execpb.RuntimeGPU
	for line := range strings.Lines(string(output)) {
		model, memory, ok := strings.Cut(line, ",")
		if model = strings.TrimSpace(model); !ok || model == "" {
			continue
		}
		gpus = append(gpus, &execpb.RuntimeGPU{
			Model:       model,
			MemoryBytes: parseUint(memory) * bytesPerMiB,
		})
	}
	return gpus
}
