package run

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/xiaoyu98628/callum/internal/tool"
	"github.com/xiaoyu98628/callum/internal/tool/policy"
)

func TestWindowsSandboxTokenDisablesExtraPrivileges(t *testing.T) {
	name := "callum.command." + rand.Text()
	sid, err := sandboxSID(name)
	if err != nil {
		t.Fatal(err)
	}
	token, err := sandboxRestrictedToken(sid)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := token.Close(); err != nil {
			t.Error(err)
		}
	})
	var size uint32
	if err := windows.GetTokenInformation(token, windows.TokenRestrictedSids, nil, 0, &size); !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) {
		t.Fatal(err)
	}
	data := make([]byte, size)
	if err := windows.GetTokenInformation(token, windows.TokenRestrictedSids, &data[0], size, &size); err != nil {
		t.Fatal(err)
	}
	groups := (*windows.Tokengroups)(unsafe.Pointer(&data[0]))
	if groups.GroupCount != 0 {
		t.Fatal("降权令牌叠加了不兼容的限制 SID")
	}
	var allowed windows.LUID
	privilegeName, err := windows.UTF16PtrFromString("SeChangeNotifyPrivilege")
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.LookupPrivilegeValue(nil, privilegeName, &allowed); err != nil {
		t.Fatal(err)
	}
	if err := windows.GetTokenInformation(token, windows.TokenPrivileges, nil, 0, &size); !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) {
		t.Fatal(err)
	}
	data = make([]byte, size)
	if err := windows.GetTokenInformation(token, windows.TokenPrivileges, &data[0], size, &size); err != nil {
		t.Fatal(err)
	}
	privileges := (*windows.Tokenprivileges)(unsafe.Pointer(&data[0]))
	for _, privilege := range unsafe.Slice(&privileges.Privileges[0], int(privileges.PrivilegeCount)) {
		if privilege.Luid != allowed {
			t.Fatal("降权令牌保留了额外特权")
		}
	}
	restored, err := sandboxSID(name)
	if err != nil || !restored.Equals(sid) {
		t.Fatalf("恢复不能重建限制身份: %v", err)
	}
}

func TestWindowsSandboxRootBudgetAndRecovery(t *testing.T) {
	data := t.TempDir()
	name := "callum.command." + rand.Text()
	sid, err := sandboxSID(name)
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(data, "command-sandboxes")
	if err := ensureSandboxJournalDirectory(directory); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, name+".json")
	journal := sandboxJournal{Version: sandboxJournalVersion, Name: name, SID: sid.String(), ProtectedDirectory: data, Temporary: filepath.Join(t.TempDir(), "callum-command-"+rand.Text()), Roots: []sandboxRoot{{Path: `C:\` + strings.Repeat("x", maxSandboxRootBytes), Identity: "bounded"}}}
	if err := writeSandboxJournal(path, journal); !errors.Is(err, tool.ErrLimit) {
		t.Fatalf("接受超限目录计划: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("超限计划写入了日志: %v", err)
	}
	raw, err := json.Marshal(journal)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := RecoverSandbox(t.Context(), data); !errors.Is(err, tool.ErrLimit) {
		t.Fatalf("恢复未采用相同目录预算: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("校验失败却移除了恢复证据: %v", err)
	}
}

func TestWindowsDirectoryACLDoesNotPropagate(t *testing.T) {
	root := t.TempDir()
	child := filepath.Join(root, "existing")
	created := filepath.Join(root, "created")
	if err := os.WriteFile(child, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	held, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := held.Close(); err != nil {
			t.Error(err)
		}
	})
	sid, err := sandboxSID("callum.command." + rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	entry := sandboxACLEntry{Path: root, Directory: true, Mask: windows.FILE_GENERIC_READ | windows.FILE_GENERIC_EXECUTE}
	if err := updateSandboxACL(entry, sid, false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, path := range []string{root, child, created} {
			if err := updateSandboxACL(sandboxACLEntry{Path: path}, sid, true); err != nil {
				t.Error(err)
			}
		}
	})
	sd, err := windows.GetNamedSecurityInfo(child, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sd.String(), sid.String()) {
		t.Fatal("目录 ACL 被自动传播到未固定身份的现有子项")
	}
	if err := os.WriteFile(created, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	sd, err = windows.GetNamedSecurityInfo(created, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil || !strings.Contains(sd.String(), sid.String()) {
		t.Fatalf("新建子项没有继承本轮权限: %v", err)
	}
}

func TestWindowsSandboxACLLockCancellation(t *testing.T) {
	ready, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	owner, cancelOwner := context.WithCancel(t.Context())
	go func() {
		done <- withSandboxACLLock(owner, func() error {
			close(ready)
			<-release
			return nil
		})
	}()
	defer func() {
		cancelOwner()
		close(release)
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}()
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("未取得测试 ACL 互斥量")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	called := false
	err := withSandboxACLLock(ctx, func() error { called = true; return nil })
	if !errors.Is(err, context.DeadlineExceeded) || called {
		t.Fatalf("等待互斥量时丢失取消或执行了回调: %v called=%v", err, called)
	}
}

func TestWindowsSandboxACLCleanupCancellation(t *testing.T) {
	root := t.TempDir()
	sid, err := sandboxSID("callum.command." + rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	entry := sandboxACLEntry{Path: root, Directory: true, Mask: windows.FILE_GENERIC_READ | windows.FILE_GENERIC_EXECUTE}
	if err := updateSandboxACL(entry, sid, false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := updateSandboxACL(entry, sid, true); err != nil {
			t.Error(err)
		}
	})
	state := sandboxState{sid: sid, journal: sandboxJournal{Roots: []sandboxRoot{{Path: root}}, Entries: []sandboxACLEntry{entry}}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := state.removeACLs(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("ACL 回收未遵守清理上下文: %v", err)
	}
	sd, err := windows.GetNamedSecurityInfo(root, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil || !strings.Contains(sd.String(), sid.String()) {
		t.Fatalf("取消后仍修改了 ACL: %v", err)
	}
	if err := state.removeACLs(t.Context()); err != nil {
		t.Fatal(err)
	}
	sd, err = windows.GetNamedSecurityInfo(root, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil || strings.Contains(sd.String(), sid.String()) {
		t.Fatalf("重试没有回收 ACL: %v", err)
	}
}

func TestWindowsSandboxACLCleanupCoversOverlappingRootsAndRenames(t *testing.T) {
	root := t.TempDir()
	child := filepath.Join(root, "nested")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	sid, err := sandboxSID("callum.command." + rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	other, err := sandboxSID("callum.command." + rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	entry := sandboxACLEntry{Path: root, Directory: true, Mask: windows.FILE_GENERIC_READ | windows.FILE_GENERIC_EXECUTE}
	for _, identity := range []*windows.SID{sid, other} {
		if err := updateSandboxACL(entry, identity, false); err != nil {
			t.Fatal(err)
		}
	}
	created := filepath.Join(root, "new.txt")
	moved := filepath.Join(child, "moved.txt")
	if err := os.WriteFile(created, []byte("inherited"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(created, moved); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, path := range []string{root, child, moved} {
			for _, identity := range []*windows.SID{sid, other} {
				if err := updateSandboxACL(sandboxACLEntry{Path: path}, identity, true); err != nil {
					t.Error(err)
				}
			}
		}
	})
	state := sandboxState{sid: sid, journal: sandboxJournal{Roots: []sandboxRoot{{Path: child}, {Path: root}}, Temporary: child, ProtectedDirectory: root, Entries: []sandboxACLEntry{entry, {Path: created}}}}
	for range 2 {
		if err := state.removeACLs(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{root, child, moved} {
		sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(sd.String(), sid.String()) {
			t.Fatalf("新建、改名或重叠目录残留本次 SID: %s", path)
		}
		if path != child && !strings.Contains(sd.String(), other.String()) {
			t.Fatalf("回收影响了其他执行: %s", path)
		}
	}
}

func TestWindowsSandboxACLCleanupRechecksReplacedPath(t *testing.T) {
	root := t.TempDir()
	sid, err := sandboxSID("callum.command." + rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	entry := sandboxACLEntry{Path: root, Directory: true, Mask: windows.FILE_GENERIC_READ | windows.FILE_GENERIC_EXECUTE}
	if err := updateSandboxACL(entry, sid, false); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "replaced.txt")
	t.Cleanup(func() {
		for _, target := range []string{root, path} {
			if err := updateSandboxACL(sandboxACLEntry{Path: target}, sid, true); err != nil {
				t.Error(err)
			}
		}
	})
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	// 保持旧对象存活，避免删除后文件标识立即被系统复用。
	old, err := openTargetPath(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := old.Close(); err != nil {
			t.Error(err)
		}
	})
	visited := make(map[string]struct{})
	if err := updateSandboxACLWithVisits(sandboxACLEntry{Path: path}, sid, true, visited); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := updateSandboxACLWithVisits(sandboxACLEntry{Path: path}, sid, true, visited); err != nil {
		t.Fatal(err)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil || strings.Contains(sd.String(), sid.String()) || len(visited) != 2 {
		t.Fatalf("旧路径缓存使替换对象保留权限: identities=%d err=%v", len(visited), err)
	}
}

func TestWindowsSandboxACLCleanupBudgetPreservesPermissions(t *testing.T) {
	root := t.TempDir()
	sid, err := sandboxSID("callum.command." + rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	entry := sandboxACLEntry{Path: root, Directory: true, Mask: windows.FILE_GENERIC_READ | windows.FILE_GENERIC_EXECUTE}
	if err := updateSandboxACL(entry, sid, false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := updateSandboxACL(entry, sid, true); err != nil {
			t.Error(err)
		}
	})
	visited := make(map[string]struct{})
	for i := range maxSandboxEntries {
		visited[fmt.Sprintf("previous:%d", i)] = struct{}{}
	}
	if err := updateSandboxACLWithVisits(entry, sid, true, visited); !errors.Is(err, tool.ErrLimit) {
		t.Fatalf("回收接受了超限对象: %v", err)
	}
	sd, err := windows.GetNamedSecurityInfo(root, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil || !strings.Contains(sd.String(), sid.String()) {
		t.Fatalf("资源检查失败仍修改了 ACL: %v", err)
	}
	clear(visited)
	if err := updateSandboxACLWithVisits(entry, sid, true, visited); err != nil {
		t.Fatal(err)
	}
	for i := range maxSandboxEntries - 1 {
		visited[fmt.Sprintf("previous:%d", i)] = struct{}{}
	}
	if err := updateSandboxACLWithVisits(entry, sid, true, visited); err != nil {
		t.Fatalf("已回收对象重复占用了预算: %v", err)
	}
}

func prepareWindowsSandbox(t *testing.T, root, data string, command []string, write bool) *invocation {
	t.Helper()
	a := arguments{Command: command, Cwd: root}
	if write {
		a.SandboxPermissions, a.Justification = sandboxProjectWrite, "验证临时项目的原生隔离"
	}
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	instance := New(os.Environ(), tool.ProtectedData{Directory: data}).(*commandTool)
	call, err := instance.PrepareWithPermissions(t.Context(), tool.Scope{ID: "windows-fixture", RootPath: root}, raw, tool.ExecutionPermissions{SandboxMode: tool.SandboxWorkspaceWrite})
	if err != nil {
		t.Fatal(err)
	}
	p := call.(*invocation)
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := os.Stat(p.fixed.temporaryPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("审批准备创建了运行资源")
	}
	return p
}

func TestAppContainerBundledRootIsReadableAndNotWritable(t *testing.T) {
	workspace, data := t.TempDir(), t.TempDir()
	cwd := filepath.Join(workspace, "subdirectory")
	if err := os.Mkdir(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	assets := filepath.Join(workspace, "assets")
	bundle := bundledFixture(t, assets, buildHelper(t))
	source, marker := filepath.Join(bundle.Directory(), "manifest.json"), filepath.Join(bundle.Directory(), "blocked")
	instance := NewWithRuntime(os.Environ(), tool.ProtectedData{Directory: data}, bundle).(*commandTool)
	for _, command := range [][]string{{"node", "read", source}, {"node", "write", marker}, {"cmd.exe", "/d", "/c", "move", assets, filepath.Join(workspace, "moved-assets")}} {
		raw, _ := json.Marshal(arguments{Command: command, Cwd: cwd, SandboxPermissions: sandboxProjectWrite, Justification: "验证临时解释器资源的读取和写入边界"})
		call, err := instance.PrepareWithPermissions(t.Context(), tool.Scope{ID: "test", RootPath: workspace}, raw, tool.ExecutionPermissions{SandboxMode: tool.SandboxWorkspaceWrite})
		if err != nil {
			t.Fatal(err)
		}
		fixed := call.(*invocation).fixed
		if len(fixed.sandboxState.journal.Roots) != 4 {
			t.Fatalf("标准库资源没有完整进入恢复范围: %+v", fixed.sandboxState.journal.Roots)
		}
		result, executeErr := call.Execute(t.Context())
		if err := errors.Join(executeErr, call.Close()); err != nil {
			t.Fatal(err)
		}
		report := decodeReport(t, result)
		if report.ExitCode == nil || (*report.ExitCode == 0) != (command[1] == "read") || !report.CleanupComplete {
			t.Fatalf("运行时读写边界错误: %s", result.Output)
		}
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("解释器写入了运行时目录")
	}
}

func TestWindowsAttachmentSandboxRoots(t *testing.T) {
	helper := buildHelper(t)
	data, input, work, workspace := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	skills := filepath.Join(data, "skills")
	if err := os.Mkdir(skills, 0700); err != nil {
		t.Fatal(err)
	}
	bundle := bundledFixture(t, data, helper)
	instance := NewWithRuntime(os.Environ(), tool.ProtectedData{Directory: data, ReadOnlyDirectories: []string{skills}}, bundle).(*commandTool)
	for _, bound := range []bool{false, true} {
		t.Run(map[bool]string{false: "without_workspace", true: "with_workspace"}[bound], func(t *testing.T) {
			scope := tool.Scope{}
			if bound {
				scope = tool.Scope{ID: "attachment", RootPath: workspace}
			}
			raw, _ := json.Marshal(arguments{Command: []string{"python3", "inspect"}, Cwd: work})
			call, err := instance.PrepareWithPermissions(t.Context(), scope, raw, tool.ExecutionPermissions{SandboxMode: tool.SandboxWorkspaceWrite, InputDirectory: input, WorkDirectory: work})
			if err != nil {
				t.Fatalf("附件和内置运行时无法共同准备沙箱: %v", err)
			}
			defer func() {
				if err := call.Close(); err != nil {
					t.Error(err)
				}
			}()
			roots := call.(*invocation).fixed.sandboxState.journal.Roots
			want := map[string]bool{work: true, input: false, skills: false, bundle.Directory(): false, filepath.Dir(call.(*invocation).fixed.executable.actual): false}
			if bound {
				want[workspace] = false
			}
			if len(roots) != len(want) {
				t.Fatalf("目录遗漏或重复: %+v", roots)
			}
			for _, root := range roots {
				write, ok := want[root.Path]
				if !ok || root.Write != write {
					t.Fatalf("目录权限改变: %+v", root)
				}
			}
		})
	}
}

func TestAppContainerFileNetworkAndChildBoundaries(t *testing.T) {
	helper := buildHelper(t)
	root, outside, data := t.TempDir(), t.TempDir(), t.TempDir()
	for _, name := range []string{".git", ".codex", ".agents", ".aws"} {
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	secret := filepath.Join(data, "secret")
	if err := os.WriteFile(secret, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, action, path string
		write, success     bool
	}{
		{"read-only-write", "write", filepath.Join(root, "blocked"), false, false},
		{"project-write", "write", filepath.Join(root, "allowed"), true, true},
		{"outside-write", "write", filepath.Join(outside, "blocked"), true, false},
		{"child-outside-write", "spawn-write", filepath.Join(outside, "child-blocked"), true, false},
		{"git-write", "write", filepath.Join(root, ".git", "blocked"), true, false},
		{"codex-write", "write", filepath.Join(root, ".codex", "blocked"), true, false},
		{"agents-write", "write", filepath.Join(root, ".agents", "blocked"), true, false},
		{"aws-write", "write", filepath.Join(root, ".aws", "blocked"), true, false},
		{"app-data-read", "read", secret, false, false},
		{"app-data-write", "write", secret, true, false},
		{"outside-acl", "relax-acl", outside, true, false},
		{"git-acl", "relax-acl", filepath.Join(root, ".git"), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := prepareWindowsSandbox(t, root, data, []string{helper, tc.action, tc.path}, tc.write)
			want := policy.Allow
			if tc.write {
				want = policy.Ask
			}
			if decision := policy.EvaluateCommand(policy.OnRequest, p.CommandBoundary()); decision.Action != want {
				t.Fatalf("审批判定错误: %+v", decision)
			}
			result, err := p.Execute(t.Context())
			if err != nil {
				t.Fatalf("原生沙箱执行失败: %v %s", err, result.Output)
			}
			report := decodeReport(t, result)
			if report.ExitCode == nil || (*report.ExitCode == 0) != tc.success {
				t.Fatalf("沙箱边界错误: %s", result.Output)
			}
			if !report.Boundary.Sandboxed || !report.CleanupComplete {
				t.Fatalf("沙箱或清理状态错误: %s", result.Output)
			}
		})
	}
	if contents, err := os.ReadFile(secret); err != nil || string(contents) != "private" {
		t.Fatalf("应用数据被修改: %q %v", contents, err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	})
	p := prepareWindowsSandbox(t, root, data, []string{helper, "connect", listener.Addr().String()}, false)
	result, err := p.Execute(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if report := decodeReport(t, result); report.ExitCode == nil || *report.ExitCode == 0 {
		t.Fatalf("沙箱允许连接回环网络: %s", result.Output)
	}
	if err := listener.(*net.TCPListener).SetDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if connection, err := listener.Accept(); err == nil {
		if err := connection.Close(); err != nil {
			t.Error(err)
		}
		t.Fatal("受限连接到达本机监听器")
	}
}

func TestAppContainerCannotWriteOutsideNullDACL(t *testing.T) {
	helper := buildHelper(t)
	root, outside, data := t.TempDir(), t.TempDir(), t.TempDir()
	path := filepath.Join(outside, "world-writable")
	if err := os.WriteFile(path, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	p := prepareWindowsSandbox(t, root, data, []string{helper, "write", path}, false)
	result, err := p.Execute(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if report := decodeReport(t, result); report.ExitCode == nil || *report.ExitCode == 0 {
		t.Fatalf("NULL DACL 绕过了写入边界: %s", result.Output)
	}
	contents, err := os.ReadFile(path)
	if err != nil || string(contents) != "unchanged" {
		t.Fatalf("项目外文件被修改: %q %v", contents, err)
	}
}

func TestAppContainerPrivateTemporaryAndCancellation(t *testing.T) {
	helper := buildHelper(t)
	root, data := t.TempDir(), t.TempDir()
	p := prepareWindowsSandbox(t, root, data, []string{helper, "write-temp"}, false)
	result, err := p.Execute(t.Context())
	if err != nil {
		t.Fatalf("原生命令失败: %s %v", result.Output, err)
	}
	if report := decodeReport(t, result); report.ExitCode == nil || *report.ExitCode != 0 {
		t.Fatalf("私有临时目录不可写: %s", result.Output)
	}
	if _, err := os.Stat(p.fixed.temporaryPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("临时目录未回收: %v", err)
	}
	p = prepareWindowsSandbox(t, root, data, []string{helper, "sleep"}, false)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result, err = p.ExecuteStream(ctx, func(chunk tool.OutputChunk) error {
		if strings.Contains(string(chunk.Data), "started") {
			cancel()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("取消错误丢失: %s %v", result.Output, err)
	}
	if report := decodeReport(t, result); !report.CleanupComplete {
		t.Fatalf("取消未收回进程资源: %s", result.Output)
	}
}

func TestSandboxACLRecoveryPreservesExistingPermissions(t *testing.T) {
	helper := buildHelper(t)
	root, data := t.TempDir(), t.TempDir()
	before, err := windows.GetNamedSecurityInfo(root, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	resources := []string{filepath.Join(data, "skills"), filepath.Join(data, "runtimes")}
	for _, path := range resources {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	instance := New(os.Environ(), tool.ProtectedData{Directory: data, ReadOnlyDirectories: resources}).(*commandTool)
	raw, _ := json.Marshal(arguments{Command: []string{helper, "inspect"}, Cwd: root})
	call, err := instance.PrepareWithPermissions(t.Context(), tool.Scope{ID: "recovery", RootPath: root}, raw, tool.ExecutionPermissions{SandboxMode: tool.SandboxReadOnly, InputDirectory: t.TempDir(), WorkDirectory: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	p := call.(*invocation)
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	if len(p.fixed.sandboxState.journal.Roots) < 5 {
		t.Fatal("恢复样本没有覆盖附件和只读资源目录")
	}
	_, err = p.fixed.setupExecution(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	state := &p.fixed.sandboxState
	if err := state.token.Close(); err != nil {
		t.Fatal(err)
	}
	state.token, state.active = 0, false
	if err := RecoverSandbox(t.Context(), data); err != nil {
		t.Fatal(err)
	}
	after, err := windows.GetNamedSecurityInfo(root, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if before.String() != after.String() {
		t.Fatalf("恢复改写了原有 ACL: %s -> %s", before.String(), after.String())
	}
	if err := RecoverSandbox(t.Context(), data); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(data, "command-sandboxes"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("恢复记录未清理: %v %v", entries, err)
	}
}

func TestSandboxConcurrentACLAndReplacedFileCleanup(t *testing.T) {
	helper := buildHelper(t)
	root, data := t.TempDir(), t.TempDir()
	path := filepath.Join(root, "replaced.txt")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	first := prepareWindowsSandbox(t, root, data, []string{helper, "inspect"}, true)
	second := prepareWindowsSandbox(t, root, data, []string{helper, "inspect"}, false)
	for _, p := range []*invocation{first, second} {
		if _, err := p.fixed.setupExecution(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	// 模拟编辑器以新文件替换原目标，并产生继承了执行 SID 的新对象。
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	newData := filepath.Join(data, "created-while-active")
	if err := os.WriteFile(newData, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	// 应用数据根的删除保护只作用于自身，新对象不一定继承该 SID。
	// 对照清理前的实际 ACL，不能把“原本不存在”误判为清理掉了其他执行。
	beforeOther := map[string]bool{}
	for _, target := range []string{root, path, newData} {
		sd, err := windows.GetNamedSecurityInfo(target, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		for _, sid := range []*windows.SID{second.fixed.sandboxState.sid} {
			beforeOther[target+sid.String()] = strings.Contains(sd.String(), sid.String())
		}
	}
	if err := first.fixed.sandboxState.cleanup(); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{root, path, newData} {
		sd, err := windows.GetNamedSecurityInfo(target, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		for _, sid := range []*windows.SID{first.fixed.sandboxState.sid} {
			if strings.Contains(sd.String(), sid.String()) {
				t.Fatalf("已结束执行的 SID 未移除: %s", target)
			}
		}
		for _, sid := range []*windows.SID{second.fixed.sandboxState.sid} {
			if strings.Contains(sd.String(), sid.String()) != beforeOther[target+sid.String()] {
				t.Fatalf("其他执行的 SID 被改变: %s", target)
			}
		}
	}
	if err := second.fixed.sandboxState.cleanup(); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{root, path, newData} {
		sd, err := windows.GetNamedSecurityInfo(target, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		for _, sid := range []*windows.SID{second.fixed.sandboxState.sid} {
			if strings.Contains(sd.String(), sid.String()) {
				t.Fatalf("剩余执行的 SID 未移除: %s", target)
			}
		}
	}
}

func TestAppContainerCannotBorrowConcurrentWriteGrant(t *testing.T) {
	helper := buildHelper(t)
	root, data := t.TempDir(), t.TempDir()
	path := filepath.Join(root, "concurrent-write")
	readonly := prepareWindowsSandbox(t, root, data, []string{helper, "write", path}, false)
	writable := prepareWindowsSandbox(t, root, data, []string{helper, "write", path}, true)
	for _, p := range []*invocation{readonly, writable} {
		if _, err := p.fixed.setupExecution(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	report, err := runProcess(t.Context(), readonly.fixed, nil)
	if err != nil || report.ExitCode == nil || *report.ExitCode == 0 || !report.CleanupComplete {
		t.Fatalf("只读执行借用了并发写入授权: %+v %v", report, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("只读执行创建了文件: %v", err)
	}
	report, err = runProcess(t.Context(), writable.fixed, nil)
	if err != nil || report.ExitCode == nil || *report.ExitCode != 0 || !report.CleanupComplete {
		t.Fatalf("独立写入授权不可用: %+v %v", report, err)
	}
}
