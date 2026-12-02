package run

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/xiaoyu98628/callum/internal/tool"
)

func TestWindowsBundledRuntimeSmoke(t *testing.T) {
	directory := os.Getenv("CALLUM_TEST_RUNTIME_DIR")
	if directory == "" {
		t.Skip("需要本次准备的独立运行时资源")
	}
	for _, command := range [][]string{
		{filepath.Join(directory, "python", "python.exe"), "-c", "print(1+1)"},
		{filepath.Join(directory, "node", "node.exe"), "--version"},
		{filepath.Join(directory, "node", "node.exe"), "-p", "1+1"},
		{filepath.Join(directory, "git", "cmd", "git.exe"), "--version"},
	} {
		t.Run(filepath.Base(command[0])+command[1], func(t *testing.T) {
			instance := New(os.Environ(), tool.ProtectedData{Directory: t.TempDir(), ReadOnlyDirectories: []string{directory}}).(*commandTool)
			raw, _ := json.Marshal(arguments{Command: command, Cwd: t.TempDir()})
			call, err := instance.PrepareWithPermissions(t.Context(), tool.Scope{}, raw, tool.ExecutionPermissions{SandboxMode: tool.SandboxReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			result, executeErr := call.Execute(ctx)
			if err := errors.Join(executeErr, call.Close()); err != nil {
				t.Fatalf("内置命令失败: %s %v", result.Output, err)
			}
			report := decodeReport(t, result)
			if report.ExitCode == nil || *report.ExitCode != 0 || !report.CleanupComplete {
				t.Fatalf("内置命令未正常结束: %s", result.Output)
			}
			t.Log(report.Stdout.Data)
		})
	}
}

func TestWindowsSystemShellsInAppContainer(t *testing.T) {
	root, err := windows.GetWindowsDirectory()
	if err != nil {
		t.Fatal(err)
	}
	for _, command := range [][]string{
		{filepath.Join(root, "System32", "cmd.exe"), "/d", "/c", "echo callum-shell-ok"},
		{filepath.Join(root, "System32", "WindowsPowerShell", "v1.0", "powershell.exe"), "-NoProfile", "-NonInteractive", "-Command", "Write-Output 'callum-shell-ok'"},
	} {
		t.Run(filepath.Base(command[0]), func(t *testing.T) {
			instance := New(os.Environ(), tool.ProtectedData{Directory: t.TempDir()}).(*commandTool)
			raw, _ := json.Marshal(arguments{Command: command, Cwd: t.TempDir()})
			call, err := instance.PrepareWithPermissions(t.Context(), tool.Scope{}, raw, tool.ExecutionPermissions{SandboxMode: tool.SandboxReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			result, executeErr := call.Execute(t.Context())
			if err := errors.Join(executeErr, call.Close()); err != nil {
				t.Fatalf("系统 Shell 执行失败: %s %v", result.Output, err)
			}
			report := decodeReport(t, result)
			if report.ExitCode == nil || *report.ExitCode != 0 || !strings.Contains(report.Stdout.Data, "callum-shell-ok") || !report.CleanupComplete {
				t.Fatalf("系统 Shell 未正常执行或回收: %s", result.Output)
			}
		})
	}
}

func TestWindowsJobCleanup(t *testing.T) { testProcessTree(t) }

func TestWindowsNullDeviceInAppContainer(t *testing.T) {
	helper := buildHelper(t)
	p := prepareWindowsSandbox(t, t.TempDir(), t.TempDir(), []string{helper, "write", os.DevNull}, false)
	result, err := p.Execute(t.Context())
	if err != nil {
		t.Fatalf("NUL 设备测试失败: %s %v", result.Output, err)
	}
	report := decodeReport(t, result)
	if report.ExitCode == nil || *report.ExitCode != 0 || report.Stdout.Data != "written" {
		t.Fatalf("受限进程不能打开 NUL: %s", result.Output)
	}
}

func TestWindowsRejectsDeviceDriveRelativeAndAlternateStreams(t *testing.T) {
	for _, path := range []string{`C:tool.exe`, `\\?\C:\tool.exe`, `\\.\pipe\tool`, `C:\tool.exe:other`} {
		if err := validateExecutablePath(path); err == nil {
			t.Fatalf("接受设备、驱动器相对或备用流路径: %s", path)
		}
	}
	if err := validateExecutablePath(`C:\Program Files\tool.exe`); err != nil {
		t.Fatal(err)
	}
}
