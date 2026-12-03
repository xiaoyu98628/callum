# Callum

Callum 是面向通用任务 Agent 的 Go 后端，通过模型推理与工具调用完成任务，提供 stdio JSON-RPC 接口。
Electron 桌面客户端位于独立的 `callum-desktop` 仓库。

## 功能概览

- Chat Completions 文本及本地图片输入，支持流式输出、取消、超时和错误处理。
- API Key 加密存储，系统凭据库持有主密钥，旧凭据在启动时迁移。
- 厂商、模型、工作区、会话与执行持久化，多会话有界并发、编辑重发和并行标题。
- 模型自主工具调用，包含文件读取、补丁、非交互命令、审批及用户补充输入。
- 可接入随客户端提供的固定 Python/Node/Git 运行时，校验完整资源并复用命令审批、沙箱和进程回收。
- 从 `skills/.system/` 和用户平铺目录动态发现 `SKILL.md` 技能；普通文件由 Agent 按需读取，可保留工具生成的交付文件及页面视觉上下文。技能、脚本和依赖资源由客户端提供。
- 上下文统计、手动与自动压缩、摘要来源追溯和中断状态恢复；恢复不自动重试操作。

MCP 支持本地 stdio 和远程 Streamable HTTP，远端 OAuth 由 Go 服务在本机完成。图片输出、音视频输入输出及插件属于后续规划。
- 运行中的会话支持后续消息排队与引导，队列、附件和执行归属持久化。

Windows x64 已完成 AppContainer 基础命令、Python 与 Office 附件解析和追问的定向原生验证，保留审批和文件／网络隔离。图片身份检查、新目录补丁及 Git 仓库发现边界已针对 Windows 修复；Node 默认子进程管道仍有运行时兼容缺口，Windows ARM64 尚待实机验收。当前回归结果与限制见 [Windows 原生验证](docs/development.md#windows-原生验证)。

## 快速启动

Go 版本以 [go.mod](go.mod) 为准，当前为 **Go 1.27.3**。从仓库根目录执行：

```sh
go run ./cmd/callum
```

启动后 stdout 输出 `system.ready`，随后逐行接收 JSON 请求；诊断日志写入 stderr。
开发默认数据目录为项目根目录下的 `.callum/dev1`，可通过 `--data-dir` 指定独立目录。
请求示例和测试数据隔离方法见 [JSON-RPC 联调](docs/jsonrpc.md#1-启动及输入约定)。

```json
{"jsonrpc":"2.0","id":"info","method":"system.info","params":{}}
```

运行模型前需配置厂商、启用模型，并在启用自动压缩时填写已核实的模型窗口或显式输入预算。图片输入需在模型的 `model_type` 中选择 `image`，`capabilities` 保留为模型拥有能力的记录。
模型调用异步受理，联调时保持 stdin 打开直到执行终态。

桌面端通过 `--runtime-dir` 传入已准备的平台资源目录，用户运行时无需另外安装 Python、Node 或 Git。资源准备命令、平台及验证边界见 [内置运行时资源](docs/development.md#内置运行时资源)。独立 Go 服务省略该参数时，继续使用原有命令查找规则。

## 文档导航

| 文档 | 内容 |
| --- | --- |
| [运行与开发](docs/development.md) | 当前状态、开发规划、启动参数、检查、构建与验证边界 |
| [存储与模型配置](docs/storage.md) | 数据路径、权限、模型元数据、表结构、迁移与并发 |
| [后端架构](docs/architecture.md) | 模块职责、依赖方向、装配与运行时资源所有权 |
| [JSON-RPC 协议与联调](docs/jsonrpc.md) | 接口、响应、事件、错误码、补充输入及请求示例 |
| [上下文统计与压缩](docs/context-compaction.md) | Token 估算、预算、压缩设置、摘要版本与恢复 |
| [Agent 工具与审批](docs/tools-and-approvals.md) | 工具循环、目录授权、审批设置、文件补丁与命令执行 |
| [对话、执行与上下文设计](docs/design/conversations.md) | 数据一致性、事务、轨迹恢复及平台沙箱设计 |
| [中文代码对照](docs/code-zh/README.md) | 全部 Go 代码、检查脚本与回调页面的中文对照、翻译规则和逐文件导航 |

## 中文代码对照

中文对照统一存放在 `docs/code-zh/`，按源文件相对路径一一对应，并在原文件名后追加 `.md`。例如 `internal/agent/service/loop.go` 对应 `docs/code-zh/internal/agent/service/loop.go.md`。当前覆盖全部 441 个 Go 文件（含测试和平台实现），以及检查脚本和 OAuth 回调页面，共 443 份代码对照、56,173 行原代码。每份对应文件只放翻译代码；翻译规则和完整文件导航集中维护在[中文代码对照说明](docs/code-zh/README.md)中。

## 协作

开发与修改前阅读 [AGENTS.md](AGENTS.md)。文档命令从仓库根目录执行，验证使用独立临时资源。
