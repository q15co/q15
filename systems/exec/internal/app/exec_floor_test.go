package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExecContainerfileUsesRepositoryFloorDefinition(t *testing.T) {
	t.Parallel()

	root := filepath.Join("..", "..", "..", "..")
	sourcePath := filepath.Join(root, "containers", "exec-floor.txt")
	source, err := os.ReadFile(sourcePath)
	if err != nil {
		t.Fatalf("ReadFile(%q) error = %v", sourcePath, err)
	}
	if strings.TrimSpace(string(source)) == "" {
		t.Fatalf("%q is empty", sourcePath)
	}

	containerfilePath := filepath.Join(root, "containers", "exec.Containerfile")
	raw, err := os.ReadFile(containerfilePath)
	if err != nil {
		t.Fatalf("ReadFile(%q) error = %v", containerfilePath, err)
	}
	containerfile := string(raw)
	for _, want := range []string{
		"RUN --mount=type=bind,source=containers/exec-floor.txt,target=/tmp/q15-exec-floor.txt",
		"done < /tmp/q15-exec-floor.txt",
		"FLOOR_HASH=\"$(sha256sum /tmp/q15-exec-floor.txt)\"",
		"/nix/var/nix/profiles/q15-floor/bin/readlink -f /nix/var/nix/profiles/q15-floor",
		`[ "$#" -eq 2 ] && [ -n "$1" ] && [ -n "$2" ]`,
	} {
		if !strings.Contains(containerfile, want) {
			t.Errorf("%q does not contain %q", containerfilePath, want)
		}
	}
}
