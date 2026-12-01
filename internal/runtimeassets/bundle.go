package runtimeassets

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// Bundle 是启动时校验的只读资源描述；不持有文件或后台任务。
// 同账户的外部修改不构成隔离边界；命令执行器另固定句柄并复核入口。
type Bundle struct {
	directory string
	manifest  Manifest
	identity  os.FileInfo
	python    string
	node      string
	git       string
}

// Load 校验平台、所有文件内容和链接，返回可供装配层借用的固定描述。
func Load(ctx context.Context, directory string) (*Bundle, error) {
	return load(ctx, directory, nil)
}

// LoadWithManifestSHA256 将完整校验绑定到安装器提供的原始清单摘要。
func LoadWithManifestSHA256(ctx context.Context, directory string, expected [sha256.Size]byte) (*Bundle, error) {
	return load(ctx, directory, &expected)
}

func load(ctx context.Context, directory string, expected *[sha256.Size]byte) (_ *Bundle, retErr error) {
	if !filepath.IsAbs(directory) {
		return nil, errors.New("运行时目录必须是绝对路径")
	}
	actual, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return nil, fmt.Errorf("定位内置运行时: %w", err)
	}
	root, err := os.OpenRoot(actual)
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	if expected != nil {
		info, err := root.Lstat("manifest.json")
		if err != nil {
			return nil, fmt.Errorf("读取内置运行时清单: %w", err)
		}
		if !info.Mode().IsRegular() {
			return nil, errors.New("待校验的运行时清单必须是普通文件")
		}
	}
	file, err := root.Open("manifest.json")
	if err != nil {
		return nil, fmt.Errorf("读取内置运行时清单: %w", err)
	}
	var reader io.Reader = file
	hash := sha256.New()
	if expected != nil {
		reader = io.TeeReader(file, hash)
	}
	manifest, decodeErr := Decode(reader)
	if err := errors.Join(decodeErr, file.Close()); err != nil {
		return nil, err
	}
	if expected != nil && !bytes.Equal(hash.Sum(nil), expected[:]) {
		return nil, errors.New("运行时清单与预期摘要不符")
	}
	if manifest.Platform != runtime.GOOS || manifest.Arch != runtime.GOARCH {
		return nil, errors.New("内置运行时与当前平台或架构不匹配")
	}
	if err := ValidateLayout(actual, manifest); err != nil {
		return nil, err
	}
	files, err := Inventory(ctx, actual)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(files, manifest.Files) {
		return nil, errors.New("内置运行时资源缺失、损坏或存在清单外文件，请重新准备资源")
	}
	info, err := os.Stat(actual)
	if err != nil {
		return nil, err
	}
	return &Bundle{directory: actual, manifest: manifest, identity: info, python: filepath.Join(actual, filepath.FromSlash(manifest.Python.Path)), node: filepath.Join(actual, filepath.FromSlash(manifest.Node.Path)), git: filepath.Join(actual, filepath.FromSlash(manifest.Git.Path))}, nil
}

// Directory 返回已解析符号链接的实际资源根目录。
func (b *Bundle) Directory() string { return b.directory }

// HasWorkspaceDependencies 报告通用依赖资源是否已通过启动校验，不参与技能安装或发现。
func (b *Bundle) HasWorkspaceDependencies() bool {
	return b != nil && b.manifest.Workspace != nil
}

// WorkspacePaths 返回与技能约定兼容的绝对路径快照，不借出可变清单。
func (b *Bundle) WorkspacePaths() map[string]string {
	if !b.HasWorkspaceDependencies() {
		return nil
	}
	r := b.manifest.Workspace
	absolute := func(path string) string { return filepath.Join(b.directory, filepath.FromSlash(path)) }
	return map[string]string{"bundle_version": r.Version, "python": b.python, "node": b.node, "node_modules": absolute(r.NodeModules), "bin_directory": absolute(r.BinDirectory)}
}

// WorkspaceEnvironment 固定原技能脚本需要的环境变量；只用于命令子进程。
func (b *Bundle) WorkspaceEnvironment() []string {
	paths := b.WorkspacePaths()
	if paths == nil {
		return nil
	}
	return []string{"RUNTIME_PYTHON=" + paths["python"], "RUNTIME_NODE=" + paths["node"], "RUNTIME_NODE_MODULES=" + paths["node_modules"], "RUNTIME_BIN_DIR=" + paths["bin_directory"]}
}

// BinDirectories 返回仅供命令子进程使用的搜索目录，不修改系统或服务进程 PATH。
func (b *Bundle) BinDirectories() []string {
	directories := []string{filepath.Dir(b.python), filepath.Dir(b.node), filepath.Dir(b.git), filepath.Join(b.directory, filepath.FromSlash(b.manifest.Git.ExecPath))}
	if b.HasWorkspaceDependencies() {
		directories = append([]string{b.WorkspacePaths()["bin_directory"]}, directories...)
	}
	if b.manifest.Platform == "windows" {
		// Windows 的 DLL、HTTPS/GCM 和 MSYS shell/ssh 分布在两个附属 bin 目录。
		prefix := filepath.Dir(filepath.Dir(filepath.Join(b.directory, filepath.FromSlash(b.manifest.Git.ExecPath))))
		directories = append(directories, filepath.Join(prefix, "bin"), filepath.Join(b.directory, "git", "usr", "bin"))
	}
	return directories
}

// Resolve 仅映射裸命令名；显式路径继续使用现有路径校验与审批规则。
func (b *Bundle) Resolve(name string) (string, bool) {
	if b == nil {
		return "", false
	}
	if runtime.GOOS == "windows" {
		name = strings.TrimSuffix(strings.ToLower(name), ".exe")
	}
	switch name {
	case "python", "python3":
		return b.python, true
	case "node":
		return b.node, true
	case "git":
		return b.git, true
	default:
		return "", false
	}
}

// Check 在每次准备操作时复核目录、已声明的解释器入口及 Git 配置；完整资源校验在启动时完成。
func (b *Bundle) Check(ctx context.Context) (retErr error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	actual, err := filepath.EvalSymlinks(b.directory)
	if err != nil || actual != b.directory {
		return errors.New("内置运行时目录已变化")
	}
	info, err := os.Stat(actual)
	if err != nil || !os.SameFile(info, b.identity) {
		return errors.New("内置运行时目录身份已变化")
	}
	root, err := os.OpenRoot(actual)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	executables := []Executable{b.manifest.Python, b.manifest.Node, b.manifest.Git.Executable, {Path: b.manifest.Git.ConfigPath}}
	buffer := make([]byte, 128<<10)
	for _, executable := range executables {
		name := executable.Path
		for {
			index := slices.IndexFunc(b.manifest.Files, func(file File) bool { return file.Path == name })
			if index < 0 {
				return errors.New("内置命令不在清单中")
			}
			file := b.manifest.Files[index]
			if file.Link != "" {
				// Inventory 已验证链接链；此处解析实际目标并按清单校验内容。
				resolved, err := filepath.EvalSymlinks(filepath.Join(actual, filepath.FromSlash(name)))
				if err != nil {
					return err
				}
				rel, err := filepath.Rel(actual, resolved)
				if err != nil || !filepath.IsLocal(rel) || filepath.ToSlash(rel) == name {
					return errors.New("内置命令链接无效")
				}
				name = filepath.ToSlash(rel)
				continue
			}
			hash, size, err := hashFile(ctx, root, name, buffer)
			if err != nil {
				return fmt.Errorf("内置命令完整性检查失败: %w", err)
			}
			if hash != file.SHA256 || size != file.Size {
				return errors.New("内置命令完整性检查失败")
			}
			break
		}
	}
	return nil
}

// WriteManifest 只供离线资源准备和测试使用；运行期不写入资源目录。
func WriteManifest(directory string, manifest Manifest) error {
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil || len(data) > MaxManifestBytes {
		return errors.New("无法生成运行时清单")
	}
	return os.WriteFile(filepath.Join(directory, "manifest.json"), append(data, '\n'), 0444)
}

// ValidateLayout 检查清单入口及 Git 配套目录，供准备阶段和运行期启动共用。
func ValidateLayout(directory string, manifest Manifest) error {
	if r := manifest.Workspace; r != nil {
		if r.Version == "" || !strings.HasPrefix(r.NodeModules, "node/") || r.BinDirectory != "native" {
			return errors.New("工作区依赖资源版本无效")
		}
		for _, item := range []struct {
			path      string
			directory bool
		}{{r.NodeModules, true}, {r.BinDirectory, true}} {
			if !localPath(item.path) {
				return errors.New("工作区依赖资源路径无效")
			}
			info, err := os.Stat(filepath.Join(directory, filepath.FromSlash(item.path)))
			if err != nil || info.IsDir() != item.directory || (!item.directory && (!info.Mode().IsRegular() || (manifest.Platform != "windows" && info.Mode().Perm()&0111 == 0))) {
				return errors.New("工作区依赖资源入口缺失")
			}
		}
	}
	seenPackages := map[string]bool{}
	if len(manifest.PythonPackages) > 32 {
		return errors.New("Python 依赖数量超过限制")
	}
	for _, dependency := range manifest.PythonPackages {
		if dependency.Name == "" || dependency.Version == "" || seenPackages[dependency.Name] || !localPath(dependency.Path) || !strings.HasPrefix(dependency.Path, "python/") {
			return errors.New("Python 依赖清单无效")
		}
		seenPackages[dependency.Name] = true
		info, err := os.Stat(filepath.Join(directory, filepath.FromSlash(dependency.Path)))
		if err != nil || !info.Mode().IsRegular() {
			return errors.New("Python 依赖入口缺失")
		}
	}
	for component, executable := range map[string]Executable{"python": manifest.Python, "node": manifest.Node, "git": manifest.Git.Executable} {
		if executable.Version == "" || !localPath(executable.Path) || !strings.HasPrefix(executable.Path, component+"/") {
			return errors.New("内置命令入口无效")
		}
		info, err := os.Stat(filepath.Join(directory, filepath.FromSlash(executable.Path)))
		if err != nil || !info.Mode().IsRegular() || (manifest.Platform != "windows" && info.Mode().Perm()&0111 == 0) {
			return errors.New("内置命令不存在或不可执行")
		}
	}
	for _, resource := range []struct {
		name        string
		isDirectory bool
	}{{manifest.Git.ExecPath, true}, {manifest.Git.TemplatePath, true}, {manifest.Git.ConfigPath, false}} {
		name, isDirectory := resource.name, resource.isDirectory
		if !localPath(name) || !strings.HasPrefix(name, "git/") {
			return errors.New("内置 Git 辅助资源路径无效")
		}
		info, err := os.Stat(filepath.Join(directory, filepath.FromSlash(name)))
		if err != nil || info.IsDir() != isDirectory || (!isDirectory && !info.Mode().IsRegular()) {
			return errors.New("内置 Git 辅助资源缺失或类型无效")
		}
	}
	return nil
}

// GitEnvironment 仅供命令子进程使用；不写入用户配置，不启用 GUI 或终端交互。
func (b *Bundle) GitEnvironment() []string {
	absolute := func(name string) string { return filepath.Join(b.directory, filepath.FromSlash(name)) }
	return []string{"GIT_EXEC_PATH=" + absolute(b.manifest.Git.ExecPath), "GIT_TEMPLATE_DIR=" + absolute(b.manifest.Git.TemplatePath), "GIT_CONFIG_SYSTEM=" + absolute(b.manifest.Git.ConfigPath), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=0", "GIT_ASKPASS=", "SSH_ASKPASS=", "GIT_PAGER=cat"}
}
