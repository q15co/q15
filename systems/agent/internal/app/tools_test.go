package app

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/q15co/q15/libs/exec-contract/execpb"
	"github.com/q15co/q15/systems/agent/internal/agent"
	"github.com/q15co/q15/systems/agent/internal/config"
	"github.com/q15co/q15/systems/agent/internal/embed"
	"github.com/q15co/q15/systems/agent/internal/execution"
	"github.com/q15co/q15/systems/agent/internal/fileops"
	q15media "github.com/q15co/q15/systems/agent/internal/media"
)

func TestExecToolDescriptionReportsGPUAvailability(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		capabilities []*execpb.RuntimeCapability
		resources    *execpb.RuntimeResources
		want         string
		capacity     string
	}{
		{
			name:         "GPU enabled",
			capabilities: []*execpb.RuntimeCapability{{Name: "gpu", Enabled: true}},
			resources: &execpb.RuntimeResources{
				Architecture:     "amd64",
				CpuModel:         "Test CPU",
				LogicalCpus:      12,
				CpuQuotaCores:    1.5,
				MemoryBytes:      32 << 30,
				MemoryLimitBytes: 3 << 30,
				Gpus:             []*execpb.RuntimeGPU{{Model: "NVIDIA GeForce RTX 2060", MemoryBytes: 6 << 30}},
			},
			capacity: "amd64 architecture, 12 logical CPUs (Test CPU), a CPU quota of 1.5 cores, " +
				"3.0 GiB RAM (cgroup limit), NVIDIA GeForce RTX 2060 (6.0 GiB VRAM)",
			want: "available. " +
				"Run `nvidia-smi -L` with `packages` omitted to list GPUs.",
		},
		{
			name:         "GPU disabled",
			capabilities: []*execpb.RuntimeCapability{{Name: "gpu"}},
			resources:    &execpb.RuntimeResources{MemoryBytes: 8 << 30},
			capacity:     "8.0 GiB system RAM",
			want:         "unavailable.",
		},
		{name: "older exec service"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info, err := resolveRuntimeEnvironment(&execpb.GetRuntimeInfoResponse{
				WorkspaceDir: "/workspace",
				MemoryDir:    "/memory",
				MediaDir:     "/media",
				SkillsDir:    "/skills",
				ExecutorType: "local-nix-shell",
				Capabilities: tc.capabilities,
				Resources:    tc.resources,
			})
			if err != nil {
				t.Fatal(err)
			}
			toolList, err := buildToolList(toolDeps{execRuntime: info.Exec})
			if err != nil {
				t.Fatal(err)
			}
			registry, err := agent.NewToolRegistry(toolList...)
			if err != nil {
				t.Fatal(err)
			}
			defs := agent.FilterToolRegistry(registry, []string{"exec"}).Definitions()
			if len(defs) != 1 {
				t.Fatalf("got %d exec definitions, want 1", len(defs))
			}
			_, reported, found := strings.Cut(defs[0].Description, "NVIDIA GPU access is ")
			if found != (tc.want != "") || reported != tc.want {
				t.Errorf("GPU description = %q (present %t), want %q", reported, found, tc.want)
			}
			_, capacity, found := strings.Cut(
				defs[0].Description,
				"Executor capacity at startup includes ",
			)
			if found != (tc.capacity != "") ||
				(found && !strings.HasPrefix(capacity, tc.capacity+".")) {
				t.Errorf("description %q is missing capacity %q", defs[0].Description, tc.capacity)
			}
		})
	}
}

func TestBuildToolListIncludesOnlyCurrentRuntimeTools(t *testing.T) {
	t.Parallel()

	fileExec := &stubFileExecutor{}
	mediaStore, err := q15media.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileStore() error = %v", err)
	}
	toolList, err := buildToolList(toolDeps{
		execClient: &stubExecutionService{},
		fileExec:   fileExec,
		fileSettings: fileops.Settings{
			WorkspaceLocalDir:   t.TempDir(),
			WorkspaceRuntimeDir: "/workspace",
			MemoryLocalDir:      t.TempDir(),
			MemoryRuntimeDir:    "/memory",
			SkillsLocalDir:      t.TempDir(),
			SkillsRuntimeDir:    "/skills",
		},
		mediaStore: mediaStore,
	})
	if err != nil {
		t.Fatalf("buildToolList() error = %v", err)
	}

	if got, want := toolNames(toolList), []string{
		"read_file",
		"write_file",
		"edit_file",
		"apply_patch",
		"validate_skill",
		"exec",
		"exec_list",
		"exec_read",
		"exec_write",
		"exec_kill",
		"load_image",
		"attach_media",
		"web_fetch",
	}; !equalStrings(got, want) {
		t.Fatalf("tool names = %v, want %v", got, want)
	}
}

func TestBuildRuntimeToolsIncludesDecisionCheck(t *testing.T) {
	toolList := buildRuntimeTools(
		nil, nil, nil, nil, nil, nil, nil,
	)
	for _, tool := range toolList {
		if tool.Definition().Name == "decision_check" {
			return
		}
	}
	t.Fatal("runtime tools missing decision_check")
}

func TestBuildToolListAppendsWebSearchWhenConfigured(t *testing.T) {
	t.Parallel()

	for _, provider := range []struct {
		name string
		cfg  config.WebSearchToolRuntime
	}{
		{name: "brave", cfg: config.WebSearchToolRuntime{BraveAPIKey: "brave-key"}},
		{name: "ollama", cfg: config.WebSearchToolRuntime{OllamaAPIKey: "ollama-key"}},
		{name: "both", cfg: config.WebSearchToolRuntime{BraveAPIKey: "brave-key", OllamaAPIKey: "ollama-key"}},
	} {
		t.Run(provider.name, func(t *testing.T) {
			t.Parallel()

			fileExec := &stubFileExecutor{}
			mediaStore, err := q15media.NewFileStore(t.TempDir())
			if err != nil {
				t.Fatalf("NewFileStore() error = %v", err)
			}
			toolList, err := buildToolList(toolDeps{
				execClient: &stubExecutionService{},
				fileExec:   fileExec,
				fileSettings: fileops.Settings{
					WorkspaceLocalDir:   t.TempDir(),
					WorkspaceRuntimeDir: "/workspace",
					MemoryLocalDir:      t.TempDir(),
					MemoryRuntimeDir:    "/memory",
					SkillsLocalDir:      t.TempDir(),
					SkillsRuntimeDir:    "/skills",
				},
				mediaStore: mediaStore,
				webSearch:  provider.cfg,
			})
			if err != nil {
				t.Fatalf("buildToolList() error = %v", err)
			}

			if got, want := toolNames(toolList), []string{
				"read_file",
				"write_file",
				"edit_file",
				"apply_patch",
				"validate_skill",
				"exec",
				"exec_list",
				"exec_read",
				"exec_write",
				"exec_kill",
				"load_image",
				"attach_media",
				"web_fetch",
				"web_search",
			}; !equalStrings(got, want) {
				t.Fatalf("tool names = %v, want %v", got, want)
			}
		})
	}
}

func TestBuildToolListAppendsEmbeddingToolsWhenConfigured(t *testing.T) {
	t.Parallel()

	fileExec := &stubFileExecutor{}
	mediaStore, err := q15media.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileStore() error = %v", err)
	}
	toolList, err := buildToolList(toolDeps{
		execClient: &stubExecutionService{},
		fileExec:   fileExec,
		fileSettings: fileops.Settings{
			WorkspaceLocalDir:   t.TempDir(),
			WorkspaceRuntimeDir: "/workspace",
			MemoryLocalDir:      t.TempDir(),
			MemoryRuntimeDir:    "/memory",
			SkillsLocalDir:      t.TempDir(),
			SkillsRuntimeDir:    "/skills",
		},
		mediaStore:       mediaStore,
		embeddingService: embed.NewService(embed.Settings{}, nil, nil, nil),
	})
	if err != nil {
		t.Fatalf("buildToolList() error = %v", err)
	}

	if got, want := toolNames(toolList), []string{
		"read_file",
		"write_file",
		"edit_file",
		"apply_patch",
		"validate_skill",
		"exec",
		"exec_list",
		"exec_read",
		"exec_write",
		"exec_kill",
		"load_image",
		"attach_media",
		"web_fetch",
		"embed_sources",
		"embed_sync",
		"embed_search",
		"embed_status",
		"embed_job",
	}; !equalStrings(got, want) {
		t.Fatalf("tool names = %v, want %v", got, want)
	}
}

// --- tool test doubles ---

type stubExecutionService struct{}

func (stubExecutionService) GetRuntimeInfo(
	context.Context,
) (*execpb.GetRuntimeInfoResponse, error) {
	return &execpb.GetRuntimeInfoResponse{
		ExecutorType: "local-shell",
		WorkspaceDir: "/workspace",
		MemoryDir:    "/memory",
		MediaDir:     "/media",
		SkillsDir:    "/skills",
	}, nil
}

func (stubExecutionService) StartSession(
	context.Context,
	*execpb.StartSessionRequest,
) (*execpb.StartSessionResponse, error) {
	return &execpb.StartSessionResponse{}, nil
}

func (stubExecutionService) GetSession(
	context.Context,
	*execpb.GetSessionRequest,
) (*execpb.GetSessionResponse, error) {
	return &execpb.GetSessionResponse{}, nil
}

func (stubExecutionService) ListSessions(
	context.Context,
	*execpb.ListSessionsRequest,
) (*execpb.ListSessionsResponse, error) {
	return &execpb.ListSessionsResponse{}, nil
}

func (stubExecutionService) WatchSession(
	context.Context,
	*execpb.WatchSessionRequest,
) (execution.WatchStream, error) {
	return stubWatchStream{}, nil
}

func (stubExecutionService) WriteSessionStdin(
	context.Context,
	*execpb.WriteSessionStdinRequest,
) (*execpb.WriteSessionStdinResponse, error) {
	return &execpb.WriteSessionStdinResponse{}, nil
}

func (stubExecutionService) TerminateSession(
	context.Context,
	*execpb.TerminateSessionRequest,
) (*execpb.TerminateSessionResponse, error) {
	return &execpb.TerminateSessionResponse{}, nil
}

func (stubExecutionService) Close() error {
	return nil
}

type stubWatchStream struct{}

func (stubWatchStream) Recv() (*execpb.WatchSessionResponse, error) {
	return nil, io.EOF
}

type stubFileExecutor struct{}

func (stubFileExecutor) ReadFile(context.Context, string, int, int) (fileops.ReadResult, error) {
	return fileops.ReadResult{}, nil
}

func (stubFileExecutor) WriteFile(context.Context, string, string) (fileops.WriteResult, error) {
	return fileops.WriteResult{}, nil
}

func (stubFileExecutor) EditFile(
	context.Context,
	string,
	string,
	string,
) (fileops.EditResult, error) {
	return fileops.EditResult{}, nil
}

func (stubFileExecutor) ApplyPatch(context.Context, string) (fileops.ApplyPatchResult, error) {
	return fileops.ApplyPatchResult{}, nil
}

func toolNames(toolList []agent.Tool) []string {
	names := make([]string, 0, len(toolList))
	for _, tool := range toolList {
		names = append(names, tool.Definition().Name)
	}
	return names
}

func equalStrings(got []string, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
