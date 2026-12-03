package run

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/xiaoyu98628/callum/internal/runtimeassets"
	"github.com/xiaoyu98628/callum/internal/tool"
)

func bundledFixture(t *testing.T, parent, helper string) *runtimeassets.Bundle {
	t.Helper()
	directory := filepath.Join(parent, "resources with spaces")
	data, err := os.ReadFile(helper)
	if err != nil {
		t.Fatal(err)
	}
	python, node, git := "python/bin/python3", "node/bin/node", "git/bin/git"
	if runtime.GOOS == "windows" {
		python, node = "python/bin/python.exe", "node/bin/node.exe"
		git = "git/bin/git.exe"
	}
	for _, name := range []string{python, node, git, "git/etc/gitconfig", "git/libexec/git-core/helper", "git/share/templates/template"} {
		full := filepath.Join(directory, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0755); err != nil {
			t.Fatal(err)
		}
	}
	files, err := runtimeassets.Inventory(t.Context(), directory)
	if err != nil {
		t.Fatal(err)
	}
	manifest := runtimeassets.Manifest{FormatVersion: runtimeassets.FormatVersion, Platform: runtime.GOOS, Arch: runtime.GOARCH, Python: runtimeassets.Executable{Version: "controlled", Path: python}, Node: runtimeassets.Executable{Version: "controlled", Path: node}, Git: runtimeassets.GitRuntime{Executable: runtimeassets.Executable{Version: "controlled", Path: git}, ExecPath: "git/libexec/git-core", TemplatePath: "git/share/templates", ConfigPath: "git/etc/gitconfig"}, Files: files}
	if err := runtimeassets.WriteManifest(directory, manifest); err != nil {
		t.Fatal(err)
	}
	bundle, err := runtimeassets.Load(t.Context(), directory)
	if err != nil {
		t.Fatal(err)
	}
	return bundle
}

func TestBundledCommandsUseFixedExecutablesAndPreserveCancellation(t *testing.T) {
	bundle := bundledFixture(t, t.TempDir(), buildHelper(t))
	instance := NewWithRuntime([]string{"PATH=" + filepath.Join(t.TempDir(), "missing"), "OPENAI_API_KEY=must-not-leak"}, tool.ProtectedData{}, bundle).(*commandTool)
	for _, name := range []string{"python", "python3", "node", "git"} {
		raw, err := json.Marshal(arguments{Command: []string{name, "inspect", "a b", "$HOME"}, Cwd: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		call, err := instance.PrepareWithPermissions(t.Context(), tool.Scope{}, raw, tool.ExecutionPermissions{SandboxMode: tool.SandboxFullAccess})
		if err != nil {
			t.Fatal(err)
		}
		fixed := call.(*invocation).fixed
		if !strings.HasPrefix(fixed.executable.actual, bundle.Directory()+string(filepath.Separator)) || environmentValue(fixed.environment, "PYTHONDONTWRITEBYTECODE") != "1" {
			t.Fatal("未固定内置解释器或未隔离缓存")
		}
		result, executeErr := call.Execute(t.Context())
		if err := errors.Join(executeErr, call.Close()); err != nil {
			t.Fatal(err)
		}
		report := decodeReport(t, result)
		if report.ExitCode == nil || *report.ExitCode != 0 || !report.CleanupComplete || strings.Contains(string(result.Output), "must-not-leak") || !strings.Contains(report.Stdout.Data, "$HOME") {
			t.Fatalf("命令映射改变了参数、环境或生命周期: %s", result.Output)
		}
	}
	raw, _ := json.Marshal(arguments{Command: []string{"python", "sleep"}, Cwd: t.TempDir()})
	call, err := instance.PrepareWithPermissions(t.Context(), tool.Scope{}, raw, tool.ExecutionPermissions{SandboxMode: tool.SandboxFullAccess})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	result, err := call.Execute(ctx)
	if !errors.Is(err, context.DeadlineExceeded) || !decodeReport(t, result).CleanupComplete {
		t.Fatalf("内置命令没有按超时回收: %s %v", result.Output, err)
	}
	if err := call.Close(); err != nil {
		t.Fatal(err)
	}
}

// 显式传入本次准备的工作区资源，普通单元测试和 CI 不依赖用户安装的解释器。
func TestBundledInterpreters(t *testing.T) {
	directory := os.Getenv("CALLUM_TEST_RUNTIME_DIR")
	if directory == "" {
		t.Skip("需要本次准备的独立运行时资源")
	}
	manifestFile, err := os.Open(filepath.Join(directory, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	// 版本断言与命令实际使用的运行时绑定到同一份清单。
	digest := sha256.New()
	manifest, decodeErr := runtimeassets.Decode(io.TeeReader(manifestFile, digest))
	if err := errors.Join(decodeErr, manifestFile.Close()); err != nil {
		t.Fatal(err)
	}
	bundle, err := runtimeassets.LoadWithManifestSHA256(t.Context(), directory, [sha256.Size]byte(digest.Sum(nil)))
	if err != nil {
		t.Fatal(err)
	}
	environment := []string{"PATH=" + t.TempDir(), "OPENAI_API_KEY=must-not-leak"}
	if runtime.GOOS == "windows" {
		environment = append(os.Environ(), environment...)
	}
	instance := NewWithRuntime(environment, tool.ProtectedData{Directory: t.TempDir()}, bundle).(*commandTool)
	python := `
import json, os, sqlite3, ssl, subprocess, sys

actual_version = ".".join(map(str, sys.version_info[:3]))
assert actual_version == sys.argv[1], f"Python version: got {actual_version}, want {sys.argv[1]}"
assert os.getenv("OPENAI_API_KEY") is None
assert sqlite3.connect(":memory:").execute("select 1").fetchone() == (1,)
ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
assert subprocess.check_output(["python3", "-c", "print('child-ok')"], text=True, timeout=15).strip() == "child-ok"
print("bundled-python-ok")
`
	// Windows AppContainer 中默认捕获子进程输出的 Node 调用仍有兼容限制；
	// 此处验证继承既有标准流的子进程，不能据此宣称默认管道模式已通过。
	node := `
const assert = require('node:assert/strict');
require('node:fs');
require('node:crypto').randomBytes(4);
assert.equal(process.version, 'v26.13.0');
assert.equal(process.env.OPENAI_API_KEY, undefined);
const cp = require('node:child_process');
if (process.platform === 'win32') {
  cp.execFileSync(process.execPath, ['-p', "'child-ok'"], {stdio: 'inherit', timeout: 15000, windowsHide: true});
} else {
  assert.equal(cp.execFileSync('node', ['-p', "'child-ok'"], {encoding: 'utf8', timeout: 15000}).trim(), 'child-ok');
}
console.log('bundled-node-ok');
`
	commands := [][]string{{"python3", "-c", python, manifest.Python.Version}, {"node", "-e", node}, {"python3", "-c", "print('x'*100000)"}}
	if runtime.GOOS != "windows" {
		pythonPath, _ := bundle.Resolve("python3")
		nodePath, _ := bundle.Resolve("node")
		gitPath, _ := bundle.Resolve("git")
		// PATH 只有临时空目录；必要的管道和重定向仍可通过显式绝对入口执行。
		script := `"$1" -c 'print("pipe-ok")' | "$2" -e 'let s=""; process.stdin.on("data",c=>s+=c); process.stdin.on("end",()=>{require("node:assert/strict").equal(s.trim(),"pipe-ok");console.log("bundled-pipe-ok")})' && "$3" --version > "$TMPDIR/git-version" && "$1" -c 'import os; from pathlib import Path; assert Path(os.environ["TMPDIR"],"git-version").read_text().startswith("git version 2.56.1"); print("bundled-shell-ok")'`
		commands = append(commands, []string{"/bin/sh", "-c", script, "callum-shell", pythonPath, nodePath, gitPath})
	}
	for _, command := range commands {
		t.Log("执行内置命令", command[0])
		raw, _ := json.Marshal(arguments{Command: command, Cwd: t.TempDir()})
		call, err := instance.PrepareWithPermissions(t.Context(), tool.Scope{}, raw, tool.ExecutionPermissions{SandboxMode: tool.SandboxReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
		result, executeErr := call.Execute(ctx)
		cancel()
		if err := errors.Join(executeErr, call.Close()); err != nil {
			t.Fatalf("真实解释器执行失败: %s %v", result.Output, err)
		}
		report := decodeReport(t, result)
		if report.ExitCode == nil || *report.ExitCode != 0 || !report.CleanupComplete {
			t.Fatalf("真实解释器未正常完成: %s", result.Output)
		}
		if strings.Contains(command[2], "100000") && !report.Stdout.Truncated {
			t.Fatal("解释器的大量输出未保持有界")
		}
		if runtime.GOOS == "windows" && command[0] == "node" && (!strings.Contains(report.Stdout.Data, "child-ok") || !strings.Contains(report.Stdout.Data, "bundled-node-ok")) {
			t.Fatalf("Windows Node 子进程没有通过继承标准流完成输出: %s", result.Output)
		}
		if command[0] == "/bin/sh" && (!strings.Contains(report.Stdout.Data, "bundled-pipe-ok") || !strings.Contains(report.Stdout.Data, "bundled-shell-ok")) {
			t.Fatalf("必要 Shell 没有使用内置程序完成管道和重定向: %s", result.Output)
		}
	}
}

// 使用本次准备的 Git 验证真实仓库操作，所有写入限定在测试临时目录。
// 捕获输出与 IPC 必须独立验证，继承标准流的成功不能覆盖这些边界。
func TestBundledNodePipes(t *testing.T) {
	directory := os.Getenv("CALLUM_TEST_RUNTIME_DIR")
	if directory == "" {
		t.Skip("需要本次准备的独立运行时资源")
	}
	bundle, err := runtimeassets.Load(t.Context(), directory)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, script string }{
		{"exec_file_sync", `assert.equal(cp.execFileSync(process.execPath, ['-e', "process.stdout.write('child-ok')"], {encoding: 'utf8', timeout: 5000, windowsHide: true}), 'child-ok'); console.log('node-pipe-ok')`},
		{"spawn", `const child = cp.spawn(process.execPath, ['-e', "process.stdout.write('out'); process.stderr.write('err')"], {windowsHide: true}); let out = '', err = ''; child.stdout.on('data', b => out += b); child.stderr.on('data', b => err += b); child.on('error', e => {throw e}); child.on('close', (code, signal) => {assert.equal(code, 0); assert.equal(signal, null); assert.equal(out, 'out'); assert.equal(err, 'err'); console.log('node-pipe-ok')})`},
		{"fork", `let received = false; const child = cp.fork('child.cjs', [], {execArgv: [], stdio: ['ignore', 'pipe', 'pipe', 'ipc'], windowsHide: true}); child.on('error', e => {throw e}); child.on('message', m => {assert.equal(m, 'child-ok'); received = true}); child.on('close', (code, signal) => {assert.equal(code, 0); assert.equal(signal, null); assert.equal(received, true); console.log('node-pipe-ok')})`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd := t.TempDir()
			if err := os.WriteFile(filepath.Join(cwd, "child.cjs"), []byte("process.send('child-ok'); process.disconnect()"), 0600); err != nil {
				t.Fatal(err)
			}
			instance := NewWithRuntime(os.Environ(), tool.ProtectedData{Directory: t.TempDir()}, bundle).(*commandTool)
			script := `const assert = require('node:assert/strict'); const cp = require('node:child_process'); console.log('node-pipe-start', process.version, process.versions.uv); ` + tc.script
			raw, err := json.Marshal(arguments{Command: []string{"node", "-e", script}, Cwd: cwd})
			if err != nil {
				t.Fatal(err)
			}
			call, err := instance.PrepareWithPermissions(t.Context(), tool.Scope{}, raw, tool.ExecutionPermissions{SandboxMode: tool.SandboxReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			// 旧 libuv 会卡在创建管道，Node 内部 timeout 无法接管，必须由工具结束整个 Job。
			ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
			defer cancel()
			result, executeErr := call.Execute(ctx)
			if err := errors.Join(executeErr, call.Close()); err != nil {
				t.Fatalf("Node 管道或 IPC 执行失败: %s %v", result.Output, err)
			}
			report := decodeReport(t, result)
			if report.ExitCode == nil || *report.ExitCode != 0 || !report.CleanupComplete || !strings.Contains(report.Stdout.Data, "node-pipe-ok") {
				t.Fatalf("Node 管道或 IPC 未正常结束及回收: %s", result.Output)
			}
		})
	}
}

func TestBundledGit(t *testing.T) {
	directory := os.Getenv("CALLUM_TEST_RUNTIME_DIR")
	if directory == "" {
		t.Skip("需要本次准备的独立运行时资源")
	}
	bundle, err := runtimeassets.Load(t.Context(), directory)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	environment := []string{"PATH=" + t.TempDir(), "HOME=" + home, "USERPROFILE=" + home}
	if runtime.GOOS == "windows" {
		environment = append(os.Environ(), environment...)
	}
	instance := NewWithRuntime(environment, tool.ProtectedData{Directory: t.TempDir()}, bundle).(*commandTool)
	repo := t.TempDir()
	runGit := func(t *testing.T, mode tool.SandboxMode, args ...string) processReport {
		t.Helper()
		raw, _ := json.Marshal(arguments{Command: append([]string{"git"}, args...), Cwd: repo})
		call, err := instance.PrepareWithPermissions(t.Context(), tool.Scope{}, raw, tool.ExecutionPermissions{SandboxMode: mode})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
		defer cancel()
		result, executeErr := call.Execute(ctx)
		if err := errors.Join(executeErr, call.Close()); err != nil {
			t.Fatalf("Git 执行失败: %s %v", result.Output, err)
		}
		report := decodeReport(t, result)
		if !report.CleanupComplete || report.ExitCode == nil {
			t.Fatalf("Git 未正常回收: %s", result.Output)
		}
		return report
	}
	success := func(t *testing.T, mode tool.SandboxMode, args ...string) string {
		t.Helper()
		report := runGit(t, mode, args...)
		if *report.ExitCode != 0 {
			t.Fatalf("git %v: exit=%d stdout=%s stderr=%s", args, *report.ExitCode, report.Stdout.Data, report.Stderr.Data)
		}
		return report.Stdout.Data
	}
	t.Run("version", func(t *testing.T) { success(t, tool.SandboxReadOnly, "--version") })
	// HTTPS 辅助程序在空 stdin 下以 1 结束，不连接端点；查找或依赖加载失败会有诊断。
	t.Run("https_helper", func(t *testing.T) {
		remote := runGit(t, tool.SandboxReadOnly, "remote-https", "origin", "https://example.invalid/not-accessed")
		if *remote.ExitCode != 1 || remote.Stdout.Data != "" || remote.Stderr.Data != "" {
			t.Fatalf("HTTPS 辅助程序未正常处理 EOF: %+v", remote)
		}
	})
	t.Run("lfs", func(t *testing.T) { success(t, tool.SandboxReadOnly, "lfs", "version") })
	t.Run("exec_path", func(t *testing.T) {
		if got := strings.TrimSpace(success(t, tool.SandboxReadOnly, "--exec-path")); !strings.HasPrefix(got, bundle.Directory()+string(filepath.Separator)) {
			t.Fatalf("辅助程序没有固定: %s", got)
		}
	})
	// 独立子测试保证辅助程序失败不会掩盖仓库读写的验证结果。
	t.Run("repository", func(t *testing.T) {
		success(t, tool.SandboxFullAccess, "init", "--initial-branch=main")
		if _, err := os.Stat(filepath.Join(repo, ".git", "hooks", "pre-commit.sample")); err != nil {
			t.Fatal("没有使用随附 Git 模板:", err)
		}
		success(t, tool.SandboxFullAccess, "config", "user.name", "Callum Test")
		success(t, tool.SandboxFullAccess, "config", "user.email", "callum-test@example.invalid")
		success(t, tool.SandboxFullAccess, "config", "commit.gpgsign", "false")
		file := filepath.Join(repo, "tracked.txt")
		if err := os.WriteFile(file, []byte("before\n"), 0600); err != nil {
			t.Fatal(err)
		}
		success(t, tool.SandboxFullAccess, "add", "tracked.txt")
		success(t, tool.SandboxFullAccess, "commit", "-m", "controlled commit")
		if !strings.Contains(success(t, tool.SandboxReadOnly, "log", "-1", "--format=%s"), "controlled commit") {
			t.Fatal("无法读取提交")
		}
		nested := filepath.Join(repo, "nested")
		if err := os.Mkdir(nested, 0700); err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(success(t, tool.SandboxReadOnly, "-C", nested, "rev-parse", "--show-toplevel")); !strings.EqualFold(filepath.Clean(got), filepath.Clean(repo)) {
			t.Fatalf("授权目录内无法向上发现仓库: %s", got)
		}
		if err := os.WriteFile(file, []byte("after\n"), 0600); err != nil {
			t.Fatal(err)
		}
		index := filepath.Join(repo, ".git", "index")
		before, err := os.ReadFile(index)
		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(index)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(success(t, tool.SandboxReadOnly, "status", "--short"), "tracked.txt") {
			t.Fatal("状态没有报告修改")
		}
		after, err := os.ReadFile(index)
		if err != nil {
			t.Fatal(err)
		}
		afterInfo, err := os.Stat(index)
		if err != nil {
			t.Fatal(err)
		}
		if string(before) != string(after) || !info.ModTime().Equal(afterInfo.ModTime()) {
			t.Fatal("只读 status 修改了索引")
		}
		if !strings.Contains(success(t, tool.SandboxReadOnly, "diff", "--no-ext-diff"), "+after") {
			t.Fatal("无法读取差异")
		}
		if code := *runGit(t, tool.SandboxReadOnly, "diff", "--exit-code", "--no-ext-diff").ExitCode; code != 1 {
			t.Fatalf("差异退出码丢失: %d", code)
		}
		if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
			if *runGit(t, tool.SandboxReadOnly, "add", "tracked.txt").ExitCode == 0 {
				t.Fatal("只读沙箱允许修改 .git")
			}
		}
		clone := filepath.Join(t.TempDir(), "local clone")
		success(t, tool.SandboxFullAccess, "-c", "core.autocrlf=false", "clone", "--no-local", "--no-hardlinks", repo, clone)
		if data, err := os.ReadFile(filepath.Join(clone, "tracked.txt")); err != nil || string(data) != "before\n" {
			t.Fatalf("本地克隆内容错误: %q %v", data, err)
		}
	})
	// PATH 内没有系统程序，验证解释器子进程同样找到内置 Git。
	t.Run("python_child", func(t *testing.T) {
		python := `import subprocess; print(subprocess.check_output(["git","--version"],text=True))`
		raw, _ := json.Marshal(arguments{Command: []string{"python3", "-c", python}, Cwd: repo})
		call, err := instance.PrepareWithPermissions(t.Context(), tool.Scope{}, raw, tool.ExecutionPermissions{SandboxMode: tool.SandboxReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		result, executeErr := call.Execute(t.Context())
		if err := errors.Join(executeErr, call.Close()); err != nil {
			t.Fatal(err)
		}
		if report := decodeReport(t, result); report.ExitCode == nil || *report.ExitCode != 0 || !strings.Contains(report.Stdout.Data, "git version 2.56.1") {
			t.Fatalf("子进程没有使用内置 Git: %s", result.Output)
		}
	})
}
