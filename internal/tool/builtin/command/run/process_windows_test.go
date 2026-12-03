package run

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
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

func TestWindowsSandboxPathResolution(t *testing.T) {
	const probeArgument = "callum-path-probe"
	if len(os.Args) > 1 && os.Args[len(os.Args)-1] == probeArgument {
		// 用同一测试程序在 AppContainer 内检查 Git 依赖的路径 API。
		// 仅在测试临时目录内复核路径一致性，不扩大父目录读取权限。
		file, err := os.Open(".")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := file.Close(); err != nil {
				t.Error(err)
			}
		})
		buffer := make([]uint16, 32768)
		for _, tc := range []struct {
			name  string
			flags uint32
		}{{"final_path_dos", 0}, {"final_path_nt", 2}} {
			if _, err := windows.GetFinalPathNameByHandle(windows.Handle(file.Fd()), &buffer[0], uint32(len(buffer)), tc.flags); err != nil {
				t.Errorf("%s: %v", tc.name, err)
			}
		}
		if _, err := windows.GetCurrentDirectory(uint32(len(buffer)), &buffer[0]); err != nil {
			t.Fatal("current_directory:", err)
		}
		cwdPath := windows.UTF16ToString(buffer)
		if expected := os.Getenv("CALLUM_EXPECTED_CWD"); expected != "" && !strings.EqualFold(expected, cwdPath) {
			t.Fatalf("子进程当前目录不匹配: expected=%q actual=%q", expected, cwdPath)
		}
		wide, err := windows.UTF16PtrFromString(cwdPath)
		if err != nil {
			t.Fatal(err)
		}
		handle, err := windows.CreateFile(wide, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
		if err != nil {
			t.Fatal("git_directory_handle:", err)
		}
		gitBuffer := make([]uint16, 260)
		_, pathErr := windows.GetFinalPathNameByHandle(handle, &gitBuffer[0], uint32(len(gitBuffer)), 0)
		closeErr := windows.CloseHandle(handle)
		if pathErr != nil || closeErr != nil {
			t.Fatalf("git_final_path: %v %v", pathErr, closeErr)
		}
		gitPath := strings.TrimPrefix(windows.UTF16ToString(gitBuffer), `\\?\`)
		if !strings.EqualFold(filepath.Clean(gitPath), filepath.Clean(cwdPath)) {
			t.Errorf("git_final_path 不匹配: cwd=%q result=%q", cwdPath, gitPath)
		}
		cwd := append([]uint16(nil), buffer...)
		if _, err := windows.GetLongPathName(&cwd[0], &buffer[0], uint32(len(buffer))); err != nil {
			if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
				t.Error("long_path:", err)
			}
		} else if !strings.EqualFold(windows.UTF16ToString(buffer), cwdPath) {
			t.Error("long_path 返回了其他目录")
		}
		// 长名展开需要未授权祖先的目录访问；实际目标由固定句柄查询验证。
		// 子进程还必须保留父进程的当前目录，不依赖读取祖先目录。
		if os.Getenv("CALLUM_EXPECTED_CWD") == "" {
			child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestWindowsSandboxPathResolution$", probeArgument)
			child.Env = append(os.Environ(), "CALLUM_EXPECTED_CWD="+cwdPath)
			if output, err := child.CombinedOutput(); err != nil {
				t.Fatalf("子进程路径 API 不兼容: %s %v", output, err)
			}
		}
		return
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p := prepareWindowsSandbox(t, t.TempDir(), t.TempDir(), []string{executable, "-test.run=^TestWindowsSandboxPathResolution$", probeArgument}, false)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	result, executeErr := p.Execute(ctx)
	if executeErr != nil {
		t.Fatalf("路径 API 探针执行失败: %s %v", result.Output, executeErr)
	}
	report := decodeReport(t, result)
	if report.ExitCode == nil || *report.ExitCode != 0 || !report.CleanupComplete {
		t.Fatalf("AppContainer 路径解析不兼容: %s", result.Output)
	}
}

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

func TestWindowsGitDiscoveryCeiling(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, bound := range []bool{false, true} {
		t.Run(map[bool]string{false: "cwd", true: "workspace"}[bound], func(t *testing.T) {
			root := t.TempDir()
			cwd := filepath.Join(root, "nested")
			if err := os.Mkdir(cwd, 0700); err != nil {
				t.Fatal(err)
			}
			var scope tool.Scope
			discoveryRoot := cwd
			if bound {
				scope = tool.Scope{ID: "ceiling-workspace", RootPath: root}
				discoveryRoot = root
			}
			instance := New(os.Environ(), tool.ProtectedData{Directory: t.TempDir()}).(*commandTool)
			raw, err := json.Marshal(arguments{Command: []string{executable}, Cwd: cwd})
			if err != nil {
				t.Fatal(err)
			}
			call, err := instance.PrepareWithPermissions(t.Context(), scope, raw, tool.ExecutionPermissions{SandboxMode: tool.SandboxReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := call.Close(); err != nil {
					t.Error(err)
				}
			}()
			fixed := call.(*invocation).fixed
			want := ";" + filepath.ToSlash(filepath.Dir(discoveryRoot))
			if got := environmentValue(fixed.environment, "GIT_CEILING_DIRECTORIES"); got != want {
				t.Fatalf("Git 发现边界未绑定真实授权目录: got=%q want=%q", got, want)
			}
			for _, root := range fixed.sandboxState.journal.Roots {
				if strings.EqualFold(root.Path, filepath.Dir(discoveryRoot)) {
					t.Fatal("仓库发现边界扩大了父目录授权")
				}
			}
		})
	}
}
