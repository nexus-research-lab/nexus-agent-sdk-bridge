package nxs

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestRuntimeInspectorStatusEnvCommandPath(t *testing.T) {
	runtimePath := writeRuntimeExecutableForTest(t, t.TempDir(), "nxs")
	brokenPath := filepath.Join(t.TempDir(), "nxs")
	tests := []struct {
		name      string
		path      string
		available bool
		source    RuntimeSource
		err       StatusError
	}{
		{name: "available", path: runtimePath, available: true, source: RuntimeSourceEnv},
		{name: "broken", path: brokenPath, source: RuntimeSourceEnv, err: StatusErrorEnvNotExecutable},
		{name: "missing", err: StatusErrorNotFound},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv(commandPathEnvName, test.path)

			status := NewRuntimeInspector(WithPlatform("linux", "amd64")).Status()
			if status.Available != test.available || status.CanDownload || status.Source != test.source ||
				status.Error != test.err {
				t.Fatalf("Status() = %+v, want available=%v source=%v error=%v", status, test.available, test.source, test.err)
			}
			if test.available && status.Path != runtimePath {
				t.Fatalf("Status().Path = %q, want %q", status.Path, runtimePath)
			}
		})
	}
}

func TestRuntimeInspectorEnsureRequiresEnvCommandPath(t *testing.T) {
	t.Setenv(commandPathEnvName, "")

	status, err := NewRuntimeInspector(WithPlatform("linux", "amd64")).Ensure()
	if err == nil {
		t.Fatal("Ensure() succeeded without env command")
	}
	if status.Available || status.CanDownload || status.Error != StatusErrorNotFound {
		t.Fatalf("Ensure() = %+v, want missing env status", status)
	}
}

func writeRuntimeExecutableForTest(t *testing.T, directory string, name string) string {
	t.Helper()
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatalf("创建 runtime 目录失败: %v", err)
	}
	path := filepath.Join(directory, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("写入 runtime 失败: %v", err)
	}
	return path
}

func TestDecodeSandboxStatusRejectsUnprovenAvailability(t *testing.T) {
	for _, input := range []string{
		`{}`, `{"version":2,"platform":"macos","backend_supported":true,"dependencies_available":true}`,
		`{"version":1,"platform":"macos","backend_supported":true}`,
		`{"version":1,"platform":"windows","backend_supported":false,"dependencies_available":true}`,
		`{"version":1,"platform":"windows","backend_supported":false,"dependencies_available":false}`,
		`{"version":1,"platform":"macos","backend_supported":true,"dependencies_available":true,"unavailable_reason":"missing"}`,
		`{"version":1,"platform":"macos","backend_supported":true,"dependencies_available":true} {}`,
	} {
		if got, err := decodeSandboxStatus([]byte(input)); err == nil || got != nil {
			t.Fatalf("accepted invalid diagnosis: %s", input)
		}
	}
	for _, input := range []string{
		`{"version":1,"platform":"macos","backend_supported":true,"dependencies_available":true}`,
		`{"version":1,"platform":"windows","backend_supported":false,"dependencies_available":false,"unavailable_reason":"unsupported"}`,
	} {
		if _, err := decodeSandboxStatus([]byte(input)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSandboxStatusOutputBound(t *testing.T) {
	output := &sandboxStatusOutput{}
	if _, err := io.Copy(output, strings.NewReader(strings.Repeat("x", 16385))); err == nil || !output.exceeded || output.buffer.Len() > 16384 {
		t.Fatal("output limit bypassed")
	}
}

func TestSandboxStatusCommandAndCancellation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix script fixture; protocol checks run on all platforms")
	}
	for _, scenario := range []string{"valid", "legacy", "cancel", "oversized"} {
		t.Run(scenario, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "nxs with spaces")
			script := "#!/bin/sh\n[ \"$#\" = 1 ] && [ \"$1\" = --sandbox-status ] || exit 9\n"
			switch scenario {
			case "valid":
				script += "printf '%s' '{\"version\":1,\"platform\":\"macos\",\"backend_supported\":true,\"dependencies_available\":true}'\n"
			case "legacy":
				script += "exit 2\n"
			case "cancel":
				script += "while :; do :; done\n"
			case "oversized":
				script += "i=0; while [ $i -lt 17000 ]; do printf x; i=$((i+1)); done\n"
			}
			if err := os.WriteFile(path, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv(commandPathEnvName, path)
			timeout := 2 * time.Second
			if scenario == "cancel" {
				timeout = 200 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			got, err := NewRuntimeInspector().SandboxStatus(ctx)
			if scenario == "valid" {
				if err != nil || got == nil || !got.BackendSupported {
					t.Fatalf("status: %+v %v", got, err)
				}
			} else if got != nil || err == nil {
				t.Fatalf("failed diagnostic became known: %+v %v", got, err)
			}
			if scenario == "cancel" && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("cancellation lost: %v", err)
			}
			if scenario == "oversized" && !strings.Contains(err.Error(), "exceeds output limit") {
				t.Fatalf("oversized error = %v, want output limit error", err)
			}
			if !NewRuntimeInspector().Status().Available {
				t.Fatal("diagnostic changed runtime availability")
			}
		})
	}
}
