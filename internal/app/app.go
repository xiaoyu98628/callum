package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/xiaoyu98628/callum/internal/agent"
	"github.com/xiaoyu98628/callum/internal/agent/approval"
	"github.com/xiaoyu98628/callum/internal/agent/events"
	agentexecutor "github.com/xiaoyu98628/callum/internal/agent/executor"
	agentservice "github.com/xiaoyu98628/callum/internal/agent/service"
	"github.com/xiaoyu98628/callum/internal/attachment"
	"github.com/xiaoyu98628/callum/internal/config"
	conversationservice "github.com/xiaoyu98628/callum/internal/conversation/service"
	"github.com/xiaoyu98628/callum/internal/credentials"
	"github.com/xiaoyu98628/callum/internal/credentials/system"
	"github.com/xiaoyu98628/callum/internal/inference"
	"github.com/xiaoyu98628/callum/internal/inference/executor"
	"github.com/xiaoyu98628/callum/internal/mcp"
	providerservice "github.com/xiaoyu98628/callum/internal/model/provider/service"
	"github.com/xiaoyu98628/callum/internal/runtimeassets"
	"github.com/xiaoyu98628/callum/internal/settings"
	settingsservice "github.com/xiaoyu98628/callum/internal/settings/service"
	"github.com/xiaoyu98628/callum/internal/skills"
	"github.com/xiaoyu98628/callum/internal/storage/sqlite"
	agentstore "github.com/xiaoyu98628/callum/internal/storage/sqlite/agent"
	"github.com/xiaoyu98628/callum/internal/storage/sqlite/catalog"
	conversationstore "github.com/xiaoyu98628/callum/internal/storage/sqlite/conversation"
	mcpstore "github.com/xiaoyu98628/callum/internal/storage/sqlite/mcp"
	settingsstore "github.com/xiaoyu98628/callum/internal/storage/sqlite/settings"
	workspacestore "github.com/xiaoyu98628/callum/internal/storage/sqlite/workspace"
	"github.com/xiaoyu98628/callum/internal/tool"
	openattachment "github.com/xiaoyu98628/callum/internal/tool/builtin/attachment/open"
	"github.com/xiaoyu98628/callum/internal/tool/builtin/command"
	"github.com/xiaoyu98628/callum/internal/tool/builtin/filesystem"
	"github.com/xiaoyu98628/callum/internal/tool/builtin/filesystem/artifact"
	runtimetool "github.com/xiaoyu98628/callum/internal/tool/builtin/runtime"
	toolexecutor "github.com/xiaoyu98628/callum/internal/tool/executor"
	"github.com/xiaoyu98628/callum/internal/tool/registry"
	workspaceservice "github.com/xiaoyu98628/callum/internal/workspace/service"
)

// Runtime 持有业务服务、共享调度器、事件发布器和存储，不依赖通信连接。
// 创建者必须 Close；借用的业务服务不得在 Close 返回后继续使用。
type Runtime struct {
	ctx               context.Context
	cancel            context.CancelFunc
	logger            *slog.Logger
	db                *sqlite.Database
	ownership         *sqlite.Ownership
	httpTransport     *http.Transport
	mcpTransport      *http.Transport
	mcpOAuthTransport *http.Transport
	mcp               *mcp.Service
	manager           *agentexecutor.Manager
	events            *events.Hub
	providers         *providerservice.Service
	workspaces        *workspaceservice.Service
	conversations     *conversationservice.Service
	engine            *agentservice.Engine
	approvals         *approval.Service
	settings          *settingsservice.Service
	credentials       *credentials.Vault
	attachments       *attachment.Store
	attachmentAccess  *attachment.Access
	skills            *skills.Store
	calls             *executor.Manager
	mu                sync.Mutex
	closed            bool
	sessions          sync.WaitGroup
	closeOnce         sync.Once
	closeErr          error
}

// New 装配与协议无关的运行时；ctx 是应用运行上下文，初始化使用独立短超时。
// 部分初始化失败时关闭此前取得的资源，且不覆盖原始错误。
func New(ctx context.Context, cfg config.Config, logger *slog.Logger) (_ *Runtime, retErr error) {
	return newRuntime(ctx, cfg, logger, system.New())
}

// newRuntime 允许包内测试注入隔离凭据库，生产入口始终使用系统凭据库。
func newRuntime(ctx context.Context, cfg config.Config, logger *slog.Logger, keyring credentials.Keyring) (_ *Runtime, retErr error) {
	if ctx == nil || logger == nil || !filepath.IsAbs(cfg.DatabasePath) || cfg.MaxConcurrentRuns < 1 || cfg.MaxConcurrentRuns > 64 || cfg.CallTimeout <= 0 || cfg.ToolTimeout <= 0 {
		return nil, errors.New("应用运行配置无效")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	runtimeCtx, cancel := context.WithCancel(ctx)
	r := &Runtime{ctx: runtimeCtx, cancel: cancel, logger: logger}
	defer func() {
		if retErr != nil {
			retErr = errors.Join(retErr, r.Close())
		}
	}()
	var err error
	var bundle *runtimeassets.Bundle
	if cfg.RuntimeDir != "" {
		// 完整资源树校验的文件 I/O 独立计时，不能消耗后续数据库初始化预算。
		resourceCtx, resourceCancel := context.WithTimeout(runtimeCtx, runtimeassets.ValidationTimeout())
		bundle, err = runtimeassets.Load(resourceCtx, cfg.RuntimeDir)
		resourceCancel()
		if err != nil {
			return nil, fmt.Errorf("加载内置运行时: %w", err)
		}
	}
	initCtx, initCancel := context.WithTimeout(runtimeCtx, 10*time.Second)
	defer initCancel()
	// 实例锁覆盖迁移与恢复，另一个运行时不能在启动失败前改写活动实例的结构。
	r.ownership, err = sqlite.AcquireOwnership(cfg.DatabasePath)
	if err != nil {
		return nil, err
	}
	if err := command.RecoverSandbox(initCtx, filepath.Dir(cfg.DatabasePath)); err != nil {
		return nil, err
	}
	r.db, err = sqlite.Open(initCtx, cfg.DatabasePath)
	if err != nil {
		return nil, err
	}
	canonicalDir, err := filepath.EvalSymlinks(filepath.Dir(cfg.DatabasePath))
	if err != nil {
		return nil, err
	}
	r.credentials, err = credentials.New(keyring, filepath.Join(canonicalDir, filepath.Base(cfg.DatabasePath)))
	if err != nil {
		return nil, err
	}
	if err := catalog.MigrateCredentials(initCtx, r.db.DB, r.credentials); err != nil {
		return nil, err
	}
	settingsRepository, err := settingsstore.NewRepository(r.db.DB)
	if err != nil {
		return nil, err
	}
	r.settings, err = settingsservice.New(settingsRepository)
	if err != nil {
		return nil, err
	}
	for _, key := range []string{settings.ExecutionKey, settings.CompactionKey, settings.GeneralKey} {
		if _, err := r.settings.Get(initCtx, key); err != nil {
			return nil, err
		}
	}
	conversationRepository, err := conversationstore.NewRepository(r.db.DB)
	if err != nil {
		return nil, err
	}
	runRepository, err := agentstore.NewRepository(r.db.DB)
	if err != nil {
		return nil, err
	}
	if err := runRepository.Recover(initCtx); err != nil {
		return nil, err
	}
	r.attachments, err = attachment.Open(initCtx, canonicalDir, func(ctx context.Context, conversationID, runID string) (bool, error) {
		run, err := runRepository.Get(ctx, runID)
		if errors.Is(err, agent.ErrNotFound) {
			return conversationservice.IsFollowUpAttachmentOwner(conversationRepository.FollowUp(ctx, conversationID, runID))
		}
		if err != nil {
			return false, err
		}
		if run.ConversationID != conversationID {
			return false, errors.New("附件恢复记录的会话归属不匹配")
		}
		return true, nil
	}, logger)
	if err != nil {
		return nil, err
	}
	workspaceRepository, err := workspacestore.NewRepository(r.db.DB)
	if err != nil {
		return nil, err
	}
	r.workspaces, err = workspaceservice.New(workspaceRepository)
	if err != nil {
		return nil, err
	}
	repository, err := catalog.NewRepository(r.db.DB, r.credentials)
	if err != nil {
		return nil, err
	}
	r.providers, err = providerservice.New(repository)
	if err != nil {
		return nil, err
	}
	client, httpTransport := newHTTPClient(cfg.MaxConcurrentRuns)
	r.httpTransport = httpTransport
	mcpClient, mcpTransport := mcp.HTTPClient(false)
	r.mcpTransport = mcpTransport
	mcpOAuthClient, mcpOAuthTransport := mcp.HTTPClient(true)
	r.mcpOAuthTransport = mcpOAuthTransport
	r.mcp, err = mcp.New(initCtx, runtimeCtx, mcpstore.New(r.db.DB, r.credentials), mcpClient, mcpOAuthClient, logger)
	if err != nil {
		return nil, err
	}
	r.manager, err = agentexecutor.New(runtimeCtx, cfg.MaxConcurrentRuns, cfg.CallTimeout)
	if err != nil {
		return nil, err
	}
	// 每个订阅最多排队 64 个事件，运行时最多持有 32 个订阅，无消费者时也可执行。
	r.events, err = events.New(64, 32)
	if err != nil {
		return nil, err
	}
	r.calls, err = executor.NewWithScheduler(r.manager, newModelResolver(r.providers, client), func(event inference.Event) error {
		return r.events.Publish(inference.PublicEvent(event))
	})
	if err != nil {
		return nil, err
	}
	r.approvals, err = approval.New(runRepository, runRepository.Get, r.events.Publish)
	if err != nil {
		return nil, err
	}
	protectedDir, err := filepath.EvalSymlinks(filepath.Dir(cfg.DatabasePath))
	if err != nil {
		return nil, fmt.Errorf("解析应用数据目录: %w", err)
	}
	r.skills, err = skills.Open(initCtx, canonicalDir, logger)
	if err != nil {
		return nil, err
	}

	protection := tool.ProtectedData{Directory: protectedDir, Database: filepath.Join(protectedDir, filepath.Base(cfg.DatabasePath)), ReadOnlyDirectories: []string{r.skills.Directory()}}
	if bundle != nil {
		expectedRuntime := filepath.Join(protectedDir, "runtimes")
		if (protection.Contains(bundle.Directory()) && bundle.Directory() != expectedRuntime) || (tool.ProtectedData{Directory: bundle.Directory()}).Contains(protectedDir) {
			return nil, errors.New("运行时资源与私有数据目录不得重叠")
		}
		protection.ReadOnlyDirectories = append(protection.ReadOnlyDirectories, bundle.Directory())
	}
	registry := registry.New()
	if bundle != nil && bundle.HasWorkspaceDependencies() {
		if err := registry.Register(runtimetool.New(bundle)); err != nil {
			return nil, err
		}
	}
	r.attachmentAccess, err = attachment.OpenAccess(initCtx, canonicalDir, r.attachments, conversationRepository.Attachment)
	if err != nil {
		return nil, err
	}
	if err := registry.Register(openattachment.New(r.attachmentAccess)); err != nil {
		return nil, err
	}
	for _, instance := range artifact.Tools(r.attachmentAccess, protection) {
		if err := registry.Register(instance); err != nil {
			return nil, err
		}
	}
	for _, instance := range append(filesystem.Tools(protection), command.ToolsWithRuntime(os.Environ(), protection, bundle)...) {
		if err := registry.Register(instance); err != nil {
			return nil, err
		}
	}
	tools, err := toolexecutor.New(registry, cfg.ToolTimeout)
	if err != nil {
		return nil, err
	}
	r.engine, err = agentservice.New(runRepository, conversationRepository, r.manager, r.events.Publish, logger, agentservice.Options{Tools: tools, ExtraTools: r.mcp.ToolsSnapshot, Approvals: r.approvals, Workspace: r.workspaces.Get, Skills: r.skills.Context, Attachments: r.attachmentAccess, CallTimeout: cfg.CallTimeout})
	if err != nil {
		return nil, err
	}
	r.conversations, err = conversationservice.New(conversationRepository, newConversationResolver(r.providers, client, r.attachments), r.manager, r.engine, r.attachments, r.skills, r.events.Publish, r.logger)
	if err != nil {
		return nil, err
	}
	return r, nil
}

// Providers 返回运行时持有的厂商与模型配置服务。
func (r *Runtime) Providers() *providerservice.Service { return r.providers }

// Workspaces 返回运行时持有的工作区服务。
func (r *Runtime) Workspaces() *workspaceservice.Service { return r.workspaces }

// Conversations 返回运行时持有的会话服务。
func (r *Runtime) Conversations() *conversationservice.Service { return r.conversations }

// Approvals 返回与通信协议无关的审批服务。
func (r *Runtime) Approvals() *approval.Service { return r.approvals }

// Settings 返回数据库应用设置服务；更新成功后由后续受理执行读取新配置。
func (r *Runtime) Settings() *settingsservice.Service { return r.settings }

// Runs 返回运行时持有的持久化执行查询服务。
func (r *Runtime) Runs() *agentservice.Engine { return r.engine }

// Invoke 提供无历史模型调用，与普通对话共享并发和事件发布器。
func (r *Runtime) Invoke(ctx context.Context, in inference.Request, accepted func(string) error) error {
	return r.calls.Start(ctx, in, accepted)
}

// Subscribe 返回只读业务事件订阅，调用者必须关闭，断开订阅不会取消执行。
func (r *Runtime) Subscribe(filter events.Filter) (*events.Subscription, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.ctx.Err() != nil {
		return nil, events.ErrClosed
	}
	return r.events.Subscribe(filter)
}

// Cancel 请求取消指定执行，不等待结束；不存在或已确定终态时返回 false。
func (r *Runtime) Cancel(id string) bool { return r.manager.Cancel(id) }

// Close 停止入口、取消并等待任务及连接，之后释放网络、数据库和实例锁，可重复调用。
func (r *Runtime) Close() error {
	r.closeOnce.Do(func() {
		r.mu.Lock()
		r.closed = true
		r.cancel()
		r.mu.Unlock()
		if r.manager != nil {
			r.manager.Close()
		}
		r.sessions.Wait()
		if r.events != nil {
			r.events.Close()
		}
		if r.mcp != nil {
			r.mcp.Close()
		}
		if r.mcpOAuthTransport != nil {
			r.mcpOAuthTransport.CloseIdleConnections()
		}
		if r.mcpTransport != nil {
			r.mcpTransport.CloseIdleConnections()
		}
		if r.httpTransport != nil {
			r.httpTransport.CloseIdleConnections()
		}
		if r.credentials != nil {
			r.closeErr = errors.Join(r.closeErr, r.credentials.Close())
		}
		if r.attachments != nil {
			if r.attachmentAccess != nil {
				r.closeErr = errors.Join(r.closeErr, r.attachmentAccess.Close())
			}
			r.closeErr = errors.Join(r.closeErr, r.attachments.Close())
		}
		if r.db != nil {
			r.closeErr = errors.Join(r.closeErr, r.db.Close())
		}
		if r.ownership != nil {
			r.closeErr = errors.Join(r.closeErr, r.ownership.Close())
		}
	})
	return r.closeErr
}

func (r *Runtime) beginSession() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.ctx.Err() != nil {
		return agent.ErrClosed
	}
	r.sessions.Add(1)
	return nil
}
