package app

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/q15co/q15/libs/exec-contract/execpb"
	"google.golang.org/protobuf/proto"
)

func TestProbeNVIDIAGPUs(t *testing.T) {
	for _, tc := range []struct {
		name   string
		script string
		want   []*execpb.RuntimeGPU
	}{
		{
			name: "multiple devices",
			script: `test "$1" = "--query-gpu=name,memory.total" &&
test "$2" = "--format=csv,noheader,nounits" &&
printf '%s\n' 'NVIDIA GeForce RTX 2060, 6144' 'NVIDIA GPU without memory data, [N/A]'
`,
			want: []*execpb.RuntimeGPU{
				{Model: "NVIDIA GeForce RTX 2060", MemoryBytes: 6 << 30},
				{Model: "NVIDIA GPU without memory data"},
			},
		},
		{name: "no devices", script: "echo 'No devices were found'\n"},
		{name: "driver error", script: "echo 'Failed to initialize NVML' >&2\nexit 1\n"},
		{name: "utility missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("PATH", dir)
			if tc.script != "" {
				path := filepath.Join(dir, "nvidia-smi")
				if err := os.WriteFile(path, []byte("#!/bin/sh\n"+tc.script), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			got := &execpb.RuntimeResources{Gpus: probeNVIDIAGPUs(t.Context())}
			want := &execpb.RuntimeResources{Gpus: tc.want}
			if !proto.Equal(got, want) {
				t.Errorf("probeNVIDIAGPUs() = %v, want %v", got.GetGpus(), want.GetGpus())
			}
		})
	}
}

func TestValidateArgsAcceptsNoArgs(t *testing.T) {
	if err := validateArgs(nil); err != nil {
		t.Fatalf("validateArgs(nil) error = %v", err)
	}
}

func TestValidateArgsRejectsUnexpectedArgs(t *testing.T) {
	err := validateArgs([]string{"serve"})
	if err == nil {
		t.Fatal("validateArgs() error = nil, want error")
	}
	if !strings.Contains(err.Error(), "accepts no arguments") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestReportedExecFloorCommandsReadsNixManifest(t *testing.T) {
	t.Parallel()

	manifestPath := filepath.Join(t.TempDir(), "exec-floor.manifest")
	if err := os.WriteFile(manifestPath, []byte("sed\nawk\nrg\n"), 0o644); err != nil {
		t.Fatalf("WriteFile(manifest) error = %v", err)
	}
	got, err := reportedExecFloorCommands("local-nix-shell", manifestPath)
	if err != nil {
		t.Fatalf("reportedExecFloorCommands() error = %v", err)
	}
	want := []string{"sed", "awk", "rg"}
	if !slices.Equal(got, want) {
		t.Fatalf("reportedExecFloorCommands() = %v, want %v", got, want)
	}
}

func TestReportedExecFloorCommandsSkipsNonNixExecutor(t *testing.T) {
	t.Parallel()

	got, err := reportedExecFloorCommands("local-shell", filepath.Join(t.TempDir(), "missing"))
	if err != nil {
		t.Fatalf("reportedExecFloorCommands() error = %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("reportedExecFloorCommands() = %v, want no commands", got)
	}
}
