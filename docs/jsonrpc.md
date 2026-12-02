# JSON-RPC 通信与手工测试

本文按当前代码整理已实现的 stdio JSON-RPC 接口。协议版本为 `1`，数据库结构版本为 `8`，两者含义不同。

运行参数和开发检查见 [运行与开发](development.md)，配置空值和持久化规则见 [存储与模型配置](storage.md)，工具策略见 [Agent 工具与审批](tools-and-approvals.md)，Token 估算及压缩规则见 [上下文统计与压缩](context-compaction.md)。

## 1. 启动及输入约定

在项目根目录执行。以下命令创建独立临时数据目录和测试工作区，避免使用日常应用数据：

```sh
CALLUM_RPC_TEST_ROOT="$(mktemp -d /private/tmp/callum-jsonrpc.XXXXXX)"
mkdir "$CALLUM_RPC_TEST_ROOT/workspace"
printf '%s\n' 'Callum JSON-RPC test file' > "$CALLUM_RPC_TEST_ROOT/workspace/note.txt"
printf '测试工作区路径：%s\n' "$CALLUM_RPC_TEST_ROOT/workspace"
go run ./cmd/callum --data-dir "$CALLUM_RPC_TEST_ROOT/data"
```

保存终端显示的工作区路径，作为后文的 `<workspace_path>`。上面的准备命令由 Shell 输出提示，Go 服务本身的 stdout 只输出协议消息。

- stdin 每行输入一个完整 UTF-8 JSON 对象，按回车发送，空行忽略；下文请求示例均可逐行复制。
- stdout 每行输出一个 JSON 对象；诊断日志写入 stderr。
- 不支持批量请求数组，也不支持 `params` 数组；未知参数字段会被拒绝。
- 测试时建议每个请求携带不同的非空字符串 `id`，响应保留原请求 ID；合法通知不返回接口响应。
- `<provider_id>` 等字符串是占位值，必须替换为实际响应返回的 ID；它们不会自动插值。
- 业务记录 ID 为服务端生成的 UUIDv7；请求的 `id` 可以自行填写，不是业务 ID。
- 保持 stdin 打开直到任务终态。输入结束、关闭终端或执行 `system.shutdown`，会取消该连接发起且尚未结束的执行。
- 不要直接把所有示例一次性输入：部分请求需要前一步返回的 ID、当前版本或运行状态。

厂商地址、远端模型标识和密钥需要使用你自己的有效值；密钥只在本机输入，不要把真实值保存到此文档。本文中的所有响应均为结构示例，ID、时间、模型内容和用量以实际返回为准。

### 1.1 请求、响应和事件

请求：

```json
{"jsonrpc":"2.0","id":"info-1","method":"system.info","params":{}}
```

成功响应保留相同的请求 `id`：

```json
{"jsonrpc":"2.0","id":"info-1","result":{"service":"callum","protocol_version":1,"max_concurrent_runs":4,"call_timeout_ms":300000,"max_request_bytes":1048576,"max_response_bytes":8388608,"max_text_bytes":1048576}}
```

失败响应：

```json
{"jsonrpc":"2.0","id":"bad-1","error":{"code":-32602,"message":"参数无效，请检查字段、类型和必填值"}}
```

服务端事件没有顶层 `id`，事件名位于 `method`：

```json
{"jsonrpc":"2.0","method":"system.ready","params":{"service":"callum","protocol_version":1,"max_concurrent_runs":4,"call_timeout_ms":300000,"max_request_bytes":1048576,"max_response_bytes":8388608,"max_text_bytes":1048576}}
```

所有输入输出都是逐行 JSON，不带 SSE 的 `data:` 前缀。

请求每行最多 1 MiB（不含换行），响应最多 8 MiB，单次累计模型文本最多 1 MiB，
单次上游原始 HTTP 响应最多 16 MiB（包含流式协议开销），这些字节限制不等同于 Token 限制。
stdio 输出队列最多 64 条，单次写入或等待队列空间超过 5 秒会中断该连接并清理它发起的执行。
事件订阅还有独立的 64 条队列；订阅溢出会立即断开对应连接，避免慢消费者占用共享执行资源。
输入超长、输出写入失败均会退出，不会无限缓存消息。
普通对话的文本限制累计覆盖同一执行的所有回答轮次。流式超限后以 `run.failed` 结束，消息及 `message.updated` 只保留通过检查的部分正文；步骤仍保存原始响应和实际返回的 usage。

### 1.2 连接关闭与资源清理

独立 stdio 进程的关闭行为如下；共享 Runtime 只取消并等待当前连接发起的执行，其他调用方继续运行。

模型执行是异步的，stdin EOF、关闭请求、Ctrl+C 或 SIGTERM 会停止接收并取消、等待全部执行，
随后关闭 HTTP 空闲连接和数据库。EOF 与正常关闭会排空可发送的事件；外部取消或通信失败会直接关闭管道。
因此，单次 `echo ... | callum` 在输入结束后会取消尚未完成的调用；联调时保持输入打开直到取得终态。

启动失败时不发送 `system.ready`，向 stderr 记录错误并以非零状态退出。`--help` 将帮助文本写入 stderr 后退出，不打开数据库。

## 2. 接口总览

| 模块 | 已实现方法 |
| --- | --- |
| 服务 | `system.info`、`system.shutdown` |
| 应用设置 | `settings.get`、`settings.update` |
| 厂商 | `provider.create`、`provider.update`、`provider.get`、`provider.list`、`provider.delete` |
| 模型配置 | `model.create`、`model.update`、`model.get`、`model.list`、`model.set_enabled`、`model.delete` |
| 技能 | `skills.list` |
| 无历史调用 | `model.invoke` |
| 工作区 | `workspace.create`、`workspace.update`、`workspace.get`、`workspace.list`、`workspace.delete`、`workspace.restore` |
| 会话及消息 | `conversation.send`、`conversation.resend`、`conversation.continue`、`conversation.get`、`conversation.list`、`conversation.update`、`conversation.history`、`conversation.attachment_preview`、`conversation.delete`、`conversation.restore` |
| 上下文压缩 | `conversation.context_usage`、`conversation.compact`、`conversation.context_versions`、`conversation.context_version` |
| 执行 | `run.get`、`run.list`、`run.cancel` |
| 步骤 | `step.get`、`step.list`、`step.data` |
| 审批 | `approval.get`、`approval.list`、`approval.decide` |
| 会话目录授权 | `approval.directory.list`、`approval.directory.revoke` |
| 用户补充输入 | `user_input.get`、`user_input.list`、`user_input.submit` |

不存在 `conversation.create` 或客户端直接执行工具的 JSON-RPC 方法。首次提问创建会话，工具由模型自主选择。

### skills.list

```json
{"jsonrpc":"2.0","id":"skills-list","method":"skills.list","params":{}}
```

返回当前已发现的技能数组。每项包含 `name`、`description`、实际入口的绝对路径 `path`、`source`（`system` 或 `user`），以及为真时提供的 `explicit_only`。每次请求重新发现，沿用模型上下文的扫描边界和同名用户技能优先规则。空目录返回 `[]`，读取失败返回 `-32603`。列表只包含元数据。

## 3. 推荐测试顺序

| 顺序 | 操作 | 需要保存的数据／预期结果 |
| --- | --- | --- |
| 1 | 启动并发送 `system.info` | 收到 `system.ready` 和查询响应 |
| 2 | `settings.get` | 保存当前 `revision` |
| 3 | `provider.create` | 保存 `result.id` 为 `<provider_id>` |
| 4 | `model.create` | 保存 `result.id` 为 `<model_id>`，填写已核实的 context_window；未知时在 context_compaction 显式设置 token_budget |
| 5 | `conversation.send`，`stream:false` | 保存会话、执行、用户消息及回答消息 ID；等待终态 |
| 6 | 同会话 `conversation.send`，`stream:true` | 验证历史上下文和文本增量 |
| 7 | 查询消息、执行、步骤和 usage | 记录用户消息 ID、步骤 ID；验证持久化 |
| 8 | `conversation.resend` | 编辑最后一条用户消息；旧回答从消息列表移除 |
| 9 | 可选测试 `model.invoke` | 使用尚未选择扩展功能的模型，观察兼容事件 |
| 10 | 可选的 `workspace.create` | 工具默认提供；相对路径需要工作区，绝对路径不要求绑定工作区 |
| 11 | 读取最新设置，保存 `always` | 新执行逐次审批；运行中旧执行仍用原快照 |
| 12 | 在绑定工作区的新会话中提问 | 模型实际调用工具后收到审批；批准、拒绝或取消 |
| 13 | 可选测试图片、多会话、非法参数 | 按后文说明逐项执行 |
| 14 | 停止任务后测试归档、删除、恢复 | 最后执行 `system.shutdown` |

同一会话执行未结束时不能再次发送或重发；不同会话可以同时执行，默认全局活动执行上限为 4。

## 4. 服务信息

### system.info

```json
{"jsonrpc":"2.0","id":"system-info","method":"system.info","params":{}}
```

返回服务名称、协议版本、并发上限、模型调用超时和通信字节限制。结构见 1.1 节；这些数值会受相应启动参数影响。

### system.shutdown

放在测试最后执行：

```json
{"jsonrpc":"2.0","id":"system-shutdown","method":"system.shutdown","params":{}}
```

返回与 `system.info` 相同的信息，然后结束当前连接。独立 stdio 进程会继续完成资源关闭并退出；共享 Runtime 中其他调用方的执行不因该连接退出而取消。

## 5. 应用设置

当前注册 `general`、`execution` 和 `context_compaction` 三个配置组。以下字段属于 `execution`，分别控制审批策略、审批人和沙箱范围；压缩设置见 9.1 节。

| 字段 | 支持值 | 默认值 |
| --- | --- | --- |
| `approval_policy` | `on-request`、`always`、`never` | `on-request` |
| `approvals_reviewer` | `user`、`auto_review` | `user` |
| `sandbox_mode` | `workspace-write`、`read-only`、`danger-full-access` | `workspace-write` |

`on-request` 按操作类别判断；`always` 逐次询问；`never` 不询问，并拒绝需要审批的操作。`never` 在只读和项目写入模式下不会扩大工具权限。完全访问要求显式设置 `sandbox_mode: "danger-full-access"`，同时使用 `approval_policy: "never"` 和 `approvals_reviewer: "user"`。

常规组 `general` 的完整默认值为 `{"follow_up_mode":"queue"}`。唯一字段 `follow_up_mode` 支持 `queue`（排队）和 `steer`（引导）。常规组用于桌面客户端发送后续消息时选择默认方式，按设置记录的 `revision` 读取和更新。

### settings.get

```json
{"jsonrpc":"2.0","id":"settings-get","method":"settings.get","params":{"key":"execution"}}
```

响应示例：

```json
{"jsonrpc":"2.0","id":"settings-get","result":{"id":"<settings_id>","key":"execution","value":{"approval_policy":"on-request","approvals_reviewer":"user","sandbox_mode":"workspace-write"},"revision":1,"created_at":1700000000000,"updated_at":1700000000000}}
```

### settings.update

下例中的 `revision:1` 必须换成上一次 `settings.get` 返回的版本。`value` 是整个配置组，必须提供该组的全部字段。

```json
{"jsonrpc":"2.0","id":"settings-update","method":"settings.update","params":{"key":"execution","revision":1,"value":{"approval_policy":"always","approvals_reviewer":"user"}}}
```

成功返回更新后的完整设置记录，`revision` 加一。再次携带旧版本保存，返回 `1003`；重新读取后再保存。非法常规设置值、非法审批人与沙箱组合、未知字段、缺少必要字段、重复键或错误类型返回 `-32602`。

审批人为 `auto_review` 时策略须为 `on-request` 或 `always`，并保留沙箱。服务端按固定操作判断是否适合 AI 审核，符合范围时创建工具步骤的 `model_call` 子步骤，`input.purpose` 为 `approval_review`，`input.request_hash` 与工具操作一致。模型、结论、理由及实际 usage 可用步骤接口查询。AI 决定直接发布 `approval.updated`，`decided_by` 为 `auto_review`，审批对象的 `review` 包含 `step_id`、`decision`、`reason`。转人工时发出 `approval.requested`，`review.decision` 为 `handoff`。客户端通过 `approval.decide` 提交人工决定，服务端将身份记为 `local_user`。

修改成功后发起的新执行无需重启即可使用新设置。已受理、正在执行或等待审批的任务继续使用自己的快照，可通过 `run.get.result.settings_snapshot` 查看。设置更新当前不推送专门的 `settings.updated` 事件，其他窗口通过 `settings.get` 读取最新值。

审批设置不再接受启动参数 `--approval-mode`、`--approval-policy` 或 `--approvals-reviewer`。

## 6. 厂商配置

厂商、模型查询结果均使用 snake_case 字段，并包含 `created_at`、`updated_at`。修改和删除接口成功返回记录 ID，不会将不存在的记录自动创建出来。模型元数据和空值语义见 [存储与模型配置](storage.md#表结构与校验)。

### provider.create

把占位值替换为实际根地址和密钥。当前协议固定使用 `chatcompletions`；根地址通常带 `/v1`，不要把 `/chat/completions` 请求路径当作根地址填写。

```json
{"jsonrpc":"2.0","id":"provider-create","method":"provider.create","params":{"name":"我的模型厂商","protocol":"chatcompletions","base_url":"https://<api_host>/v1","api_key":"<your_api_key>"}}
```

成功响应：

```json
{"jsonrpc":"2.0","id":"provider-create","result":{"id":"<provider_id>"}}
```

创建时可省略 `api_key`，数据库保存为空；需要认证的端点仍应提供有效密钥。根地址只接受 HTTP/HTTPS，不接受 URL 用户信息、查询参数或片段。

### provider.get / provider.list

```json
{"jsonrpc":"2.0","id":"provider-get","method":"provider.get","params":{"id":"<provider_id>"}}
{"jsonrpc":"2.0","id":"provider-list","method":"provider.list","params":{}}
```

`get` 返回单个对象，`list` 返回分页对象。条目字段如下：

```json
{"id":"<provider_id>","name":"我的模型厂商","protocol":"chatcompletions","base_url":"https://<api_host>/v1","has_api_key":true,"created_at":1700000000000,"updated_at":1700000000000}
```

查询不会返回密钥明文，`has_api_key` 仅表示是否保存了非空密钥。

`provider.list` 和 `model.list` 共用 `limit`（省略或为 0 时取 100，有效页大小为 1–200）及可选的 `after_id`。按 ID 升序读取，`after_id` 是上一页最后返回的 ID，即使该条目随后被删除也可继续。参数无效返回配置校验错误；不使用 offset。返回结构：

```json
{"items":[{"id":"<provider_id>","name":"我的模型厂商","protocol":"chatcompletions","base_url":"https://<api_host>/v1","has_api_key":true,"created_at":1700000000000,"updated_at":1700000000000}],"has_more":true,"next_after_id":"<provider_id>"}
```

继续读取时把 `next_after_id` 作为下一次 `after_id`，并保留筛选参数；`has_more=false` 时 `next_after_id` 为空字符串，空页的 `items` 为 `[]`。每页在同一数据库事务快照内选取并读取条目，同时限制配置源数据估计值为 2 MiB；协议层再将公开条目编码限制为 6 MiB，为通信帧预留空间。字节边界可能使条目数小于 `limit`，不能据此推断结束，应读取 `has_more`。单条记录无法容纳时明确失败。页间没有跨请求事务，配置变更后重新读取目录。此契约替换旧数组返回，客户端与随附服务需同步更新。


### provider.update

厂商名称、协议、根地址按完整配置更新。省略 `api_key` 保留原密钥：

```json
{"jsonrpc":"2.0","id":"provider-update","method":"provider.update","params":{"id":"<provider_id>","name":"修改后的厂商名称","protocol":"chatcompletions","base_url":"https://<api_host>/v1"}}
```

需要替换密钥时额外提交字符串 `api_key`；空字符串表示清空，`null` 不被接受。成功返回 `{"id":"<provider_id>"}` 作为 `result`。

### provider.delete

```json
{"jsonrpc":"2.0","id":"provider-delete","method":"provider.delete","params":{"id":"<provider_id>"}}
```

仍有关联模型时返回 `1003`，需要删除关联模型后再删除厂商。厂商、模型删除属于实际删除配置记录，建议放在测试最后。

## 7. 模型配置

### model.create

普通文本测试可以使用以下请求：

```json
{"jsonrpc":"2.0","id":"model-create","method":"model.create","params":{"provider_id":"<provider_id>","display_name":"测试模型","remote_model_id":"<remote_model_id>","enabled":true,"model_type":[]}}
```

成功返回 `result.id`，将其保存为 `<model_id>`。`remote_model_id` 是厂商实际接受的模型标识，不是本地 UUID；同一厂商下不能重复。

完整配置字段：

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `provider_id` | string | 厂商 UUIDv7，必填 |
| `display_name` | string | 客户端展示名称，必填 |
| `remote_model_id` | string | 厂商模型标识，必填 |
| `enabled` | boolean | 必须显式提交 `true` 或 `false` |
| `context_window` | integer/null | 已确认的上下文窗口；填写时必须大于零，未知则省略或 `null` |
| `max_output_tokens` | integer/null | 已确认的最大输出 Token 数；填写时必须大于零 |
| `capabilities` | object/null | 模型拥有的能力，支持 `image_input`、`tools`、`reasoning` 布尔值；不代表用户已选择启用 |
| `model_type` | string[] | 用户选中启用的类型：`text`、`image`、`audio`、`video`，不能重复；包含 `image` 时启用图片输入 |
| `reasoning_levels` | object[]/null | 每项包含 `display_name`、`remote_value`；远端值以真实厂商定义为准 |

普通对话与 Agent 默认向所有模型提供工具，无需填写 `capabilities.tools`，也不在 `model_type` 中选择工具。`capabilities:null`、`model_type:[]` 的配置同样可以调用工具。
`reasoning` 和推理等级仅作元数据，不自动传入推理参数，也不阻止文本请求。图片输入以 `model_type` 包含 `image` 为启用依据；仅有 `capabilities.image_input:true` 而未选中 `image` 时不启用，缺少能力声明不会覆盖用户的选择。类型数组为空仍可发送文本和调用工具。图片输出及音视频输入输出尚未接入。
模型响应或流式分片含非 NULL 的 `audio` 字段时，执行明确失败，错误类型为 `unsupported`；`audio:null` 和未知厂商元数据可以保留。合法空文本响应仍可成功，音频内容不会被当作空文本成功处理。

上下文窗口和最大输出 Token 用于解析会话压缩预算；它们不会自动变成每次请求的 max_tokens 或其他输出参数。推理等级仍为元数据。自动压缩启用且窗口未知时，必须在 context_compaction 设置显式 token_budget；model.update 完整替换时需保留所需容量字段。model.invoke 不应用会话压缩预算。

### model.get / model.list

```json
{"jsonrpc":"2.0","id":"model-get","method":"model.get","params":{"id":"<model_id>"}}
{"jsonrpc":"2.0","id":"model-list-all","method":"model.list","params":{"selectable_only":false}}
{"jsonrpc":"2.0","id":"model-list-enabled","method":"model.list","params":{"selectable_only":true}}
```

`get` 返回单个模型对象；`list` 返回与 `provider.list` 相同的分页对象。对象包含上表配置字段，以及 `id`、`created_at`、`updated_at`。`selectable_only` 默认为 `false`；`true` 只过滤未启用模型，不保证当前适配器支持其选中的所有功能。

### model.update

完整替换配置，省略的可选元数据会被清空或恢复为空值。只切换启用状态时使用下一节的方法。

```json
{"jsonrpc":"2.0","id":"model-update","method":"model.update","params":{"id":"<model_id>","provider_id":"<provider_id>","display_name":"测试模型","remote_model_id":"<remote_model_id>","enabled":true,"context_window":null,"max_output_tokens":null,"capabilities":null,"model_type":[],"reasoning_levels":null}}
```

成功返回 `result.id`。

### model.set_enabled

```json
{"jsonrpc":"2.0","id":"model-disable","method":"model.set_enabled","params":{"id":"<model_id>","enabled":false}}
{"jsonrpc":"2.0","id":"model-enable","method":"model.set_enabled","params":{"id":"<model_id>","enabled":true}}
```

禁用后，新调用返回 `1004`，已经受理的执行继续使用其配置快照。进行正常对话测试前恢复启用。成功返回 `result.id`。

### model.delete

```json
{"jsonrpc":"2.0","id":"model-delete","method":"model.delete","params":{"id":"<model_id>"}}
```

成功返回 `result.id`。已有会话、执行保留模型身份快照；继续调用仍需要可用的实时模型配置。

## 8. 普通对话与消息

### conversation.send：首次提问，非流式模型响应

选择技能时在 `content` 中附上独立的 `skill` 内容块，`name` 和规范绝对 `path` 必须来自 `skills.list`。每条消息支持一个引用，任务正文使用独立的 `text` 块。`conversation.resend` 使用相同约定，重发时可移除或替换技能。

```json
{"jsonrpc":"2.0","id":"chat-skill","method":"conversation.send","params":{"model_id":"<model_id>","content":[{"type":"skill","name":"documents","path":"<skills.list 返回的入口路径>"},{"type":"text","text":"解析一下"}]}}
```

服务受理时按当前目录核对名称和入口，同名覆盖、已删除或目录外入口匹配失败返回 `-32602`。引用和正文保存在消息内容中。模型上下文使用 `$documents 解析一下`，同时提供所选名称和路径的 JSON 元数据以区分同名技能。标题使用任务正文。技能引用沿用工具权限和审批规则。

```json
{"jsonrpc":"2.0","id":"chat-first","method":"conversation.send","params":{"model_id":"<model_id>","stream":false,"content":[{"type":"text","text":"我叫小雨，请记住我的名字。"}]}}
```

受理响应：

```json
{"jsonrpc":"2.0","id":"chat-first","result":{"conversation_id":"<conversation_id>","run_id":"<run_id>","user_message_id":"<user_message_id>","message_id":"<message_id>","removed_message_ids":null}}
```

- `user_message_id` 是用户问题的 ID；`message_id` 是模型回答消息的 ID。
- 首次提问不提供 `conversation_id`，必须提供 `model_id`；服务在同一事务原子创建会话、消息、执行和初始步骤。客户端“新会话”按钮只建立输入界面。
- `stream:false` 表示向模型发非流式请求，Callum 仍然异步受理，回答不在这条 RPC 的 `result` 中。
- 等待 `message.updated` 获取完整回答，并以 `run.completed`、`run.failed`、`run.cancelled` 判断终态。

默认标题为首条问题文字去首尾空白后前 30 个 Unicode 码点，英文按字母、空格、标点计数，仅图片默认“新对话”。
标题调用与首次回答并行，只使用提问中的文字，纯图片提问保留默认标题。标题使用当前模型，最多 10 秒且受模型请求超时约束；容量不足时跳过，主回答结束即取消并等待尚未完成的标题任务。
标题成功通过 conversation.updated 更新；人工改名和问题内容变化会阻止旧标题覆盖。标题失败不导致回答失败。

### conversation.send：继续同一会话，流式回答

等待前一次执行终态后发送：

```json
{"jsonrpc":"2.0","id":"chat-next","method":"conversation.send","params":{"conversation_id":"<conversation_id>","stream":true,"content":[{"type":"text","text":"我叫什么名字？"}]}}
```

服务自动读取历史；客户端只传当前问题。`stream` 省略时默认为 `true`。已有会话可以省略 `model_id`，服务从会话选定模型重新解析当前有效配置；显式传入另一个可用模型时，会更新会话采用的模型。不存在的会话 ID 不会被当作新会话创建。

文本增量事件示例：

```json
{"jsonrpc":"2.0","method":"message.delta","params":{"conversation_id":"<conversation_id>","run_id":"<run_id>","step_id":"<step_id>","message_id":"<message_id>","block_index":0,"delta":{"type":"text","text":"你叫小雨"}}}
```

文本片段不保证按词、句或完整 JSON 切分，客户端按对应消息追加。收到 `message.updated` 时使用其中完整的 `message.content` 替换本地消息内容。

### conversation.history

```json
{"jsonrpc":"2.0","id":"history-latest","method":"conversation.history","params":{"conversation_id":"<conversation_id>","limit":25}}
{"jsonrpc":"2.0","id":"history-before","method":"conversation.history","params":{"conversation_id":"<conversation_id>","before_run_id":"<当前页最早执行 ID>","limit":25}}
```

返回 `{"messages":[],"runs":[],"before_run_id":"","has_more":false}`。`limit` 默认和上限均为 25，按执行 ID 严格向前翻页；页内执行按 UUIDv7 升序、消息按 sequence 升序排列。每个执行的消息完整返回，消息 content 编码累计最多 4 MiB，超过时缩短页面；单轮超过边界明确报错。`runs` 使用既有执行对象格式。

仅包含当前消息分支的执行和独立手动压缩执行，重发旧分支审计仍可单独查询，但不进入展示历史。压缩执行没有消息，因此空 messages 不表示历史结束；以 `has_more` 判断，用非空 `before_run_id` 继续查询。执行和消息在同一读事务内查询，客户端不必从最新 `run.list` 窗口推测旧消息的运行状态。

`messages` 中的消息对象示例：

```json
{"id":"<message_id>","conversation_id":"<conversation_id>","run_id":"<run_id>","sequence":2,"role":"assistant","content":[{"type":"text","text":"好的，我记住了，你叫小雨。"}],"status":"completed","created_at":1700000000000,"updated_at":1700000001000,"completed_at":1700000001000}
```

顺序从 1 开始：用户问题为 1、模型回答为 2、下一条问题为 3，不使用 `parent_message_id`。工具调用和审批保存在步骤表，不作为对话消息插入，跨表关系使用外键、唯一约束和事务校验。

### conversation.resend

等原执行结束，从消息列表取最后一条 `role:user` 消息的 ID。这里必须使用用户消息 ID：

```json
{"jsonrpc":"2.0","id":"chat-resend","method":"conversation.resend","params":{"conversation_id":"<conversation_id>","message_id":"<last_user_message_id>","stream":true,"content":[{"type":"text","text":"更正一下，我叫小宇，请按这个名字回答。"}]}}
```

受理结果仍返回会话、执行及消息 ID。用户消息 ID 和顺序保持，回答消息及执行使用新 ID；`removed_message_ids` 列出被清除的旧回答消息 ID。旧消息分支不保留，实际工具和审批审计保留；旧模型响应副本清理。

`run.started` 通知同样携带 `removed_message_ids`，供其他窗口清理旧回答。旧执行身份及 usage 等审计信息保留。

编辑较早的用户消息、在执行中重发、把回答消息 ID 当作用户消息 ID，均不会正常受理。`conversation.send` 不接受 `message_id`，重发必须使用 `conversation.resend`。

### conversation.continue：继续已停止或中断的任务

参数为 `conversation_id`、`run_id` 和可选的 `model_id`、`resume_in_place`。客户端可传 `resume_in_place: true` 来避免对旧版服务触发新增消息的继续操作，旧版会拒绝此参数。`run_id` 必须属于当前会话最新一条普通用户消息，且状态为 `cancelled` 或 `interrupted`。有活动执行时返回 `1006`，执行已被替换或来源已过期时返回 `1003`。手动压缩单独记录，仍可继续此前停止的对话任务。

原问题、已生效引导或有效摘要之后的用户历史有图片时，继续任务需要支持图片输入的模型。选中的模型不兼容时，受理阶段返回 `1005`（`unsupported`），保留原执行终态与记录，可改用支持图片的模型继续。

受理结果与 `conversation.send` 同形，返回原会话、原执行和原用户及回答消息的 ID。受理后发送 `run.resumed`、原回复的 `message.updated` 及新步骤的 `step.created`。新的模型请求使用原需求、已生效的引导、保存的工具轨迹及本次设置快照。已发布的交付物仍在原回复中。结果待核实的操作继续受审批约束，原执行绑定的待发队列在执行成功后才可自动发出。

### 后续消息

| 方法 | 参数与结果 |
| --- | --- |
| `conversation.follow_ups` | `conversation_id`。返回按队列顺序排列的 `queued` 记录和已取出的 `draft` 记录。 |
| `conversation.follow_up_add` | `conversation_id`、`expected_run_id`、`mode`（`queue` 或 `steer`）、`content`。排队可指定 `model_id`，引导使用目标执行的模型。内容块与 `conversation.send` 相同。返回写入记录。 |
| `conversation.follow_up_change` | `conversation_id`、`id`、`revision`、`action`。支持 `edit`（附 `text`）、`remove`、`up`、`down`、`steer`（附 `expected_run_id`）。另支持 `withdraw` 取出为草稿、`restore_draft` 放回原消息、`queue_draft` 和 `steer_draft` 手动提交编辑后的正文。后两者附 `text` 与 `expected_run_id`，排队可带 `model_id`。返回更新后记录。 |
| `conversation.follow_up_start` | `conversation_id`、队首 `id`、`revision`。自动续发另传刚成功的 `after_run_id`，由服务校验队列绑定及最新执行。显式发送已取出的草稿时传 `text`，可附 `model_id`，返回常规发送受理结果。 |

队列记录含 `id`、`conversation_id`、`expected_run_id`、`model_id`、`status`、`revision`、`position`、`content` 和 `created_at`。自动续发仅接受 `queued` 记录。取出与续发均在事务中校验状态和 revision，已取出的 `draft` 只能显式提交或放回。引导仅接受正在运行的普通对话执行，受理后将消息移入该执行，发出 `message.created` 和 `conversation.follow_ups_updated`，并主动取消当前模型请求。下一次请求使用原任务和引导，带上引导的请求成功后发出 `message.updated`。历史和实时事件沿用消息结构。引导附带 `steering_order` 和 `steering_after_step`，后者在引导受理事务中确定，指定在该执行的哪个已开始步骤序号之后展示，0 表示步骤列表开头。实时通知、应用引导后的更新和历史查询使用同一位置，旧记录沿用已有步骤推算位置。同一位置按 `steering_order` 排序。因引导切换的旧模型步骤保留 `cancelled` 状态和 `steered` 错误类别，当前执行继续。失败或中断时未被模型成功使用的引导退回队列，通过 `conversation.steering_requeued` 携带 `removed_message_ids` 撤回会话回执。待审批或待回复期间可提交排队。过期执行、队列版本冲突或达到后续消息限额返回业务错误 `1003`。客户端只依据当前连接的成功终态发起自动续发，重连后等待用户继续。

## 9. 会话管理

### conversation.get / conversation.list

```json
{"jsonrpc":"2.0","id":"chat-get","method":"conversation.get","params":{"id":"<conversation_id>"}}
{"jsonrpc":"2.0","id":"chat-list","method":"conversation.list","params":{"archived":false,"deleted":false,"limit":100,"offset":0}}
{"jsonrpc":"2.0","id":"chat-list-workspace","method":"conversation.list","params":{"workspace_id":"<workspace_id>","limit":100,"offset":0}}
{"jsonrpc":"2.0","id":"chat-list-unbound","method":"conversation.list","params":{"unbound":true,"limit":100,"offset":0}}
```

`get` 返回单个会话对象；`list` 返回数组。会话字段为 `id`、`workspace_id`、`title`、`title_source`、模型身份快照 `model`、`pinned_at`、`archived_at`、`deleted_at`、`created_at`、`updated_at`。

`workspace_id` 与 `unbound:true` 不可同时设置。默认列出未归档、未删除且工作区未删除的会话；`archived:true` 选择已归档记录，`deleted:true` 选择已删除记录。分页默认 `limit:100`、`offset:0`，`limit` 为 1 至 200。

### conversation.update

除 `id` 外仅发送需要修改的字段：

```json
{"jsonrpc":"2.0","id":"chat-title","method":"conversation.update","params":{"id":"<conversation_id>","title":"手动设置的标题"}}
{"jsonrpc":"2.0","id":"chat-pin","method":"conversation.update","params":{"id":"<conversation_id>","pinned":true}}
{"jsonrpc":"2.0","id":"chat-unpin","method":"conversation.update","params":{"id":"<conversation_id>","pinned":false}}
{"jsonrpc":"2.0","id":"chat-archive","method":"conversation.update","params":{"id":"<conversation_id>","archived":true}}
{"jsonrpc":"2.0","id":"chat-unarchive","method":"conversation.update","params":{"id":"<conversation_id>","archived":false}}
{"jsonrpc":"2.0","id":"chat-workspace","method":"conversation.update","params":{"id":"<conversation_id>","workspace_id":"<workspace_id>"}}
{"jsonrpc":"2.0","id":"chat-detach-workspace","method":"conversation.update","params":{"id":"<conversation_id>","detach_workspace":true}}
{"jsonrpc":"2.0","id":"chat-model","method":"conversation.update","params":{"id":"<conversation_id>","model_id":"<another_model_id>"}}
```

成功返回更新后的会话对象。人工修改标题后 `title_source` 为 `manual`，辅助标题不覆盖人工标题。改变模型、工作区、归档或删除状态需要该会话没有活动执行。绑定工作区与 `detach_workspace:true` 不可同时提交。

已有会话不能通过 `conversation.send.workspace_id` 改绑工作区，应使用本接口。

### conversation.delete / conversation.restore

```json
{"jsonrpc":"2.0","id":"chat-delete","method":"conversation.delete","params":{"id":"<conversation_id>"}}
{"jsonrpc":"2.0","id":"chat-list-deleted","method":"conversation.list","params":{"deleted":true,"limit":100,"offset":0}}
{"jsonrpc":"2.0","id":"chat-restore","method":"conversation.restore","params":{"id":"<conversation_id>"}}
```

会话删除是软删除，返回更新后的会话对象。恢复清除删除状态，原有归档状态不会自动清除；如仍已归档，应执行 `conversation.update`，设置 `archived:false` 后继续对话。

### 9.1 上下文压缩

压缩设置通过现有设置接口读写，`value` 必须完整提供六个字段。revision 必须使用实际读取值：

```json
{"jsonrpc":"2.0","id":"context-settings","method":"settings.get","params":{"key":"context_compaction"}}
{"jsonrpc":"2.0","id":"context-settings-save","method":"settings.update","params":{"key":"context_compaction","revision":1,"value":{"enabled":true,"token_budget":0,"output_reserve":4096,"safety_margin":1024,"image_token_estimate":8192,"retain_turns":4}}}
```

默认 enabled=true、token_budget=0、output_reserve=4096、safety_margin=1024、image_token_estimate=8192、retain_turns=4。六个字段全部必填；旧 message_threshold、byte_threshold 不再接受。token_budget 范围 0 至 1000000000，三个预留/估算字段范围 1 至 1000000000，retain_turns 范围 1 至 32。

窗口已知时，输入预算为 context_window 减 output_reserve（若声明 max_output_tokens 则取较小者）再减 safety_margin；正的 token_budget 进一步收紧预算。窗口未知时 token_budget 必须为正数，直接表示已扣除预留的输入预算；不推测厂商容量。这些设置不自动发送供应商输出参数。

每次回答模型请求前，将摘要、有效消息、图片估算、工具定义、调用与结果及服务端操作事实计入本地 Token 估算；超过 Token 预算或触及消息数量、上下文 JSON 与实际请求字节边界时尝试压缩。保留指定用户轮次和当前问题；较早已完成的模型及全部工具结果可生成步骤摘要，正在执行的批次保持完整，模型请求前保留最近完整批次。压缩后重新检查全部边界；摘要模型的源批次也必须满足预算和实际请求编码边界。历史按完整轮次分页读取，旧超长轨迹在恢复阶段按完整批次推进，不能安全压缩时明确失败，不静默丢弃内容。有效请求仍最多 256 条、上下文 JSON 最多 8 MiB。

估算方法 unicode-v1 按有效文本字符、代码标点和封装开销计算，图片使用可配置单图估算；不是厂商 tokenizer。仅在同一执行的请求前缀和工具定义未变时，可参考上一轮实际 prompt_tokens 并估算增量；不以累计 usage 判断当前上下文，估算不写入 usage。无效预算使异步执行以 token_budget_unconfigured 失败；必须保留的输入或单个源轮次超预算时为 token_budget_exceeded。远端仍负责最终容量校验，失败不自动重发。context_compaction 直接初始化当前 Token 配置，revision 为 1；旧条数或字节设置及相应执行快照不做自动转换。拒绝时保留已有数据和版本，不删除或重建数据库。

#### conversation.context_usage

```json
{"jsonrpc":"2.0","id":"usage-new","method":"conversation.context_usage","params":{"model_id":"<model_id>","draft":"尚未发送的草稿"}}
{"jsonrpc":"2.0","id":"usage-chat","method":"conversation.context_usage","params":{"conversation_id":"<conversation_id>","model_id":"<model_id>","draft":""}}
```

新对话可指定 workspace_id；已有对话从会话读取项目，不可另传 workspace_id。model_id 可在已有对话省略，使用会话模型。草稿只参与本次计算，不保存、不发送到模型；单条 RPC 仍受 1 MiB 输入边界限制。查询不会创建会话、运行或摘要，也不会触发自动压缩。

result 包含 conversation_id（新对话为空）、model_id、可选 run_id、进程内递增 revision、updated_at（毫秒）、state、可选 reason、estimated_tokens、draft_tokens、input_limit、context_window、output_reserve、safety_margin、estimation_method 与 actual_input_tokens。state 为 ready 时 estimated_tokens 是非负整数；preparing（准备中）、refresh_required（来源变化需重查）、unavailable（reason=history_limit，历史无法安全恢复）时为 null。input_limit 是可用输入预算，context_window 是已配置模型窗口，未知保持 null；不能用未知值计算百分比。估算计入系统提示、工具定义、有效摘要、未覆盖历史与工具调用结果；执行中还计入已接受的生成内容，草稿单独叠加。预览沿有界完整轮次分页，检查消息边界、最后用户执行、有效摘要和设置版本，变化时不返回混合快照。

实际输入 actual_input_tokens 只来自同一模型最近主调用的统一结果投影，缺失保持 null；与当前估算独立。新增主模型步骤将该标量保存在 output.context_usage.actual_input_tokens，原始 usage 不改写；旧记录不反向解析厂商私有响应。执行缓存使用受理时模型和设置，空闲查询使用当前配置；活动执行选择其他模型返回 busy。

通知 conversation.context_usage.updated 的 params 含 conversation_id、run_id 与 context_usage（同一 DTO，不带草稿）。流式通知最多每 100ms 一次，最新数字仍可查询；工具结果、请求边界强制发布，终态持久化后、执行终态通知前发布 refresh_required。revision 只在当前进程有序，服务重连后客户端清空旧快照再查询。缓存仅在执行期间持有数字，无新增数据库表、计时 goroutine 或模型调用。

#### conversation.compact

```json
{"jsonrpc":"2.0","id":"context-compact","method":"conversation.compact","params":{"conversation_id":"<conversation_id>"}}
{"jsonrpc":"2.0","id":"context-compact","result":{"conversation_id":"<conversation_id>","run_id":"<run_id>"}}
```

可选 `model_id` 指定摘要模型，省略时使用会话当前模型；不改变会话的模型选择。关闭自动压缩后仍可手动调用；需要生成摘要时仍必须具备有效 Token 预算，没有较早完整轮次的无操作请求不调用模型。受理后保持 stdin 打开，通过 `run.cancel` 取消；同一会话已有执行时拒绝并发受理。使用 `run.started`、`step.created`、`step.updated` 及执行终态通知，不创建新的用户或回答消息，也不把摘要发送为 `message.delta`。没有较早完整轮次时正常完成，编排步骤 output 为 `{"compressed":false,"reason":"no_earlier_complete_turns"}`。

执行内摘要通过现有步骤接口查询，无新增 JSON-RPC 方法。`context_compression.output.checkpoint` 的版本 `version:2` 包含 `id`、`conversation_id`、`source_run_id`、可选 `base_checkpoint_id`、`after_sequence`、`through_sequence`、`sources`（`step_id`、`through_sequence`、`fingerprint`）、`summary` 和 `size_stats`。摘要子模型步骤的 input 使用 `generated_checkpoint_id` 关联；普通会话摘要仍使用 `generated_context_version_id`。只有完成结构、容量、字节与 Token 缩减及来源事务校验的检查点才参与恢复；原始消息、步骤、操作事实及 usage 保留。`input_limit` 的 error_message 区分消息数量、上下文字节和实际请求字节，包含当前值及上限；错误种类保持兼容。

压缩不设固定批次上限：手动压缩直到没有可压缩的较早轮次，自动压缩直到请求回到预算内。每批必须推进来源范围并减少摘要 Token 估算；循环检查取消，无法满足预算或资源边界时明确失败。

每批创建 `context_compression` 步骤，其 `input.trigger` 保存 type（manual/automatic）和 reason；自动触发另含 token_budget 和 estimate（input_tokens、method、可选 reference_input_tokens），另保存压缩设置版本、来源数量和覆盖顺序；子 `model_call` 的 purpose 为 `context_summary`，只由该子步骤保存实际 usage。摘要模型不获得工具。成功父步骤 output 包含 `compressed:true`、`context_version_id`、`size_stats`；摘要正文通过版本详情查询。回答模型步骤 input.context_version_id 指向实际使用的有效摘要；摘要模型步骤的 generated_context_version_id 指向它正在生成的版本，可另带实际输入的 context_version_id。

摘要请求超时时，`run.failed` 及压缩和摘要步骤的 `error_kind` 为 `timeout`，`error_message` 为「生成历史摘要超时，原有历史已保留」。历史消息、审计记录及此前已生效的摘要继续可查。

摘要模型返回纯文本交接摘要，可包含标题和列表。摘要版本和执行内检查点保存正文，摘要子步骤保留模型原始响应。

摘要正文、大小、压缩收益及来源验证失败均保留上一份有效摘要，本次执行明确失败，不自动重试模型或工具。重启将未结束压缩执行标记为 interrupted、building 版本标记为 failed，不重放旧通知。已经事务提交的有效版本不会因随后取消或退出被回滚。

#### conversation.context_versions / conversation.context_version

```json
{"jsonrpc":"2.0","id":"context-versions","method":"conversation.context_versions","params":{"conversation_id":"<conversation_id>","limit":50,"offset":0}}
{"jsonrpc":"2.0","id":"context-version","method":"conversation.context_version","params":{"conversation_id":"<conversation_id>","id":"<context_version_id>"}}
```

列表返回版本元数据数组，按 version 降序；limit 默认 50，范围 1 至 200，offset 非负。列表省略 summary、source_manifest、size_stats，详情返回这些字段（尚未生成的字段省略）。字段如下：

| 字段 | 含义 |
| --- | --- |
| `id`、`conversation_id`、`version` | UUIDv7 标识、所属会话、会话内递增版本 |
| `base_version_id` | 被合并的旧摘要版本，可沿此追溯完整来源 |
| `generated_by_step_id` | 生成该版本的 context_compression 步骤 |
| `through_sequence` | 本版本累计覆盖到的消息顺序号 |
| `summary` | 摘要正文为 UTF-8 文本，最多 64 KiB，通过 JSON 字符串返回 |
| `source_manifest` | 本批新增覆盖消息的 message_id、run_id、sequence、fingerprint；指纹涵盖消息内容及对应统一工具轨迹 |
| `size_stats` | before_messages、after_messages、before_bytes、after_bytes，以及新版本的 estimated_before_tokens、estimated_after_tokens、estimation_method（被摘要替换的历史部分）；估算不是 usage，旧版本可缺少估算字段 |
| `status` | building、active、superseded、invalid、failed；同会话最多一个 active |
| 时间字段 | created_at、updated_at、activated_at、invalidated_at，毫秒时间戳，可空时间为 null |

原始消息和步骤不因压缩删除。编辑重发使覆盖被编辑消息的摘要失效，并清除摘要正文及对应模型结果副本；仍有效摘要的模型结果保留，旧分支审计不进入新上下文。待核实操作独立从当前分支审计恢复，摘要不能解除重新审批要求。摘要内容可追溯原文核对。

## 10. 工作区

### workspace.create / workspace.get / workspace.list

把 `<workspace_path>` 换成第 1 节输出的绝对路径。工具测试需要该目录实际存在并有可读文件。

```json
{"jsonrpc":"2.0","id":"workspace-create","method":"workspace.create","params":{"name":"JSON-RPC 测试工作区","root_path":"<workspace_path>"}}
{"jsonrpc":"2.0","id":"workspace-get","method":"workspace.get","params":{"id":"<workspace_id>"}}
{"jsonrpc":"2.0","id":"workspace-list","method":"workspace.list","params":{"archived":false,"deleted":false,"limit":100,"offset":0}}
```

`create`、`get` 返回工作区对象：

```json
{"id":"<workspace_id>","name":"JSON-RPC 测试工作区","root_path":"<workspace_path>","other_paths":[],"pinned_at":null,"archived_at":null,"deleted_at":null,"created_at":1700000000000,"updated_at":1700000000000}
```

`list` 返回对象数组，`limit` 为 1 至 200。提供非空主目录时必须是绝对路径，已存在的主目录返回冲突。省略主目录或使用空字符串可创建无目录项目，此时 `other_paths` 必须为空；多个无目录项目不会合并。创建时可附带 `other_paths`，最多 15 个其他目录。多目录创建会解析符号链接、检查所有目录实际存在，并拒绝同项目内重复的目录。项目和其他目录在同一事务保存。

工作区对象中的 `other_paths` 按路径排序，无其他目录时返回空数组。同一非空主目录重新添加已软删除的项目时，省略 `other_paths` 保留原目录，显式提供该字段时以新列表为准，包括空数组。

### workspace.update

```json
{"jsonrpc":"2.0","id":"workspace-update","method":"workspace.update","params":{"id":"<workspace_id>","name":"修改后的工作区名称","pinned":true}}
{"jsonrpc":"2.0","id":"workspace-unpin","method":"workspace.update","params":{"id":"<workspace_id>","pinned":false}}
{"jsonrpc":"2.0","id":"workspace-archive","method":"workspace.update","params":{"id":"<workspace_id>","archived":true}}
{"jsonrpc":"2.0","id":"workspace-unarchive","method":"workspace.update","params":{"id":"<workspace_id>","archived":false}}
{"jsonrpc":"2.0","id":"workspace-primary","method":"workspace.update","params":{"id":"<workspace_id>","name":"修改后的工作区名称","root_path":"<existing_source_directory>"}}
```

返回更新后的工作区对象。仅更新 `root_path` 时可将已有源目录切换为主目录；服务端解析实际路径并检查目录存在，目标必须属于该项目，原主目录转为其他目录。切换与名称在同一事务提交，保留项目 ID、对话及所有源目录，不移动磁盘文件，后续相对路径使用新主目录。若目标是其他项目（包括软删除项目）的主目录，返回 `1003`，不保存名称或目录变更。已删除项目不能切换主目录。完整目录更新同时提供 `root_path`、`other_paths` 和 `expected_folders`，支持添加和移除源目录。后者为打开编辑时的原目录快照，第一项必须是原主目录，其余为原附加目录；无目录项目使用空数组。服务校验每个实际目录并拒绝重复身份，在事务内复核原快照、活动执行、主目录唯一约束后一次保存目录及名称。原快照已变化返回 `1003`，不覆盖并发修改。移除目录只解除关联，保留磁盘文件、项目 ID 和历史对话。

```json
{"jsonrpc":"2.0","id":"workspace-folders","method":"workspace.update","params":{"id":"<workspace_id>","root_path":"<main_path>","other_paths":["<new_folder>"],"expected_folders":["<old_main>","<old_other>"]}}
{"jsonrpc":"2.0","id":"workspace-no-folders","method":"workspace.update","params":{"id":"<workspace_id>","root_path":"","other_paths":[],"expected_folders":["<main_path>","<other_path>"]}}
```

无目录项目返回 `root_path:""` 和 `other_paths:[]`，其对话仍归属原项目，工具使用未绑定目录时的路径规则；相对路径不可用，不回退服务进程当前目录。

工作区有关联活动执行（运行中、等待审批或等待用户输入）时，增删源目录、切换主目录、归档或删除状态变更会返回 `1006`；只改名称或提交未变化的主目录不触发切换限制。

### workspace.delete / workspace.restore

```json
{"jsonrpc":"2.0","id":"workspace-delete","method":"workspace.delete","params":{"id":"<workspace_id>"}}
{"jsonrpc":"2.0","id":"workspace-list-deleted","method":"workspace.list","params":{"deleted":true,"limit":100,"offset":0}}
{"jsonrpc":"2.0","id":"workspace-restore","method":"workspace.restore","params":{"id":"<workspace_id>"}}
```

工作区软删除不删除磁盘上的目录和文件。恢复仅清除删除状态；归档状态如需清除，另发 `workspace.update`。

## 11. 工具调用及审批

Agent 不设固定模型轮次、累计工具次数或单次响应工具调用数量上限，也不再因调用次数产生 iteration_limit。执行持续到模型完成、用户取消、连接/应用退出或不可继续的错误。历史执行中已有的错误记录保留原值。并发、单次模型/工具超时、审批、Token 预算及内容边界继续生效。

工具定义种类数不设本地固定上限，由实际请求大小和远端协议校验；每个工具参数不超过 16 KiB，响应中调用 ID、名称和参数的累计字段字节不超过 8 MiB，原始上游响应不超过 16 MiB。工具调用参数完整后才执行；执行前检查整批调用及最小结果结构容量，实际结果逐次检查累计上下文。执行期间触及资源边界停止并保留已发生操作及结果，不自动重试；整批尚未执行的单项参数超限按下文参数纠正规则处理。当前问题和正在执行的工具批次保留原文，较早完成的批次可通过步骤摘要继续复用。

### 11.1 默认工具调用

使用已有启用模型即可。所有模型在普通对话中默认获得工具定义，不需要更新模型能力或类型；已有 `capabilities.tools:false` 也不会关闭工具。
若要验证逐次审批，读取最新设置并保存 `approval_policy:always`，使用实际 `revision`。必须在发送本次问题之前保存，因为受理后设置已固定成快照。

绑定工作区创建会话，可在问题中使用相对路径或工作区内绝对路径：

```json
{"jsonrpc":"2.0","id":"chat-tools","method":"conversation.send","params":{"model_id":"<model_id>","workspace_id":"<workspace_id>","stream":true,"content":[{"type":"text","text":"请使用文件读取工具读取工作区的 note.txt，告诉我完整内容。"}]}}
```

也可以不创建、不绑定工作区，直接提供第 1 节临时测试文件的绝对路径，将 `<workspace_path>` 替换为实际值：

```json
{"jsonrpc":"2.0","id":"chat-file-without-workspace","method":"conversation.send","params":{"model_id":"<model_id>","stream":true,"content":[{"type":"text","text":"请使用文件读取工具读取 <workspace_path>/note.txt，根据实际内容回答。"}]}}
```

工具提供不以绑定工作区为前提。无工作区时文件工具必须使用绝对路径；相对路径会得到 `path_base_required` 工具错误，不会以 Go 服务当前目录作为基准。

客户端不提供 `tool`、工具参数或“已批准”字段。只有模型实际发起工具调用时，才出现 `tool_call` 步骤及相应审批；纯文本回答不会触发审批。

所有内置文件和命令工具采用统一的参数规则：单个 UTF-8 JSON 对象，最多 16 KiB；拒绝重复字段（包括嵌套对象）、未知或大小写不匹配字段、`null`、类型错误、过深嵌套及尾随内容。各工具的业务默认值和范围分别校验；参数未通过时不会准备目标、启动命令或申请审批。读取工具此前接受的重复字段现在明确拒绝，合法请求与审批指纹保持兼容。

当前提供的模型工具如下，它们不是 JSON-RPC 方法：

| 工具 | 主要参数 | 用途 |
| --- | --- | --- |
| `list_directory` | `path`，可选 `limit` | 查看指定目录；有工作区时可用 `path:"."` |
| `read_file` | `path`，可选 `start_line`、`end_line` | 按行读取 UTF-8 文本，例如 `path:"note.txt"` |
| `search_text` | `path`、`query`，可选 `limit` | 搜索字面文本 |
| `apply_patch` | `patch`、`base_versions` | 创建或修改 UTF-8 文本文件；修改需提供原文件 SHA-256 |
| `run_command` | `command` 数组，可选 `cwd`、`sandbox_permissions`、`justification` | 非交互命令执行，实时推送输出并保存最终结果。根据服务端固定的沙箱边界和审批策略判定 |

四个文件工具都接受绝对路径；相对路径需要工作区且不能使用 `..` 越界。工作区内绝对路径与相对路径采用相同规则，符号链接按实际目标判断范围。
纯读取在 `on-request` 与 `never` 下自动执行，包括无工作区和工作区外路径，仍受当前系统用户访问权限及文件工具的校验约束；`always` 逐次询问。无工作区或工作区外普通修改在 `on-request` 下需要审批，`never` 拒绝仍需审批的操作。默认批准只授权该次固定目标；具备目录选项时，用户可明确选择当前会话的目录及子目录授权。
目录访问限制在本次目标目录内，搜索不跟随子项符号链接；等待期间目标被替换或链接被重定向时，批准后仍拒绝执行。文件创建与修改使用 `apply_patch`；当前没有独立删除、移动、交互终端或插件工具。MCP 工具由用户配置启用。`run_command` 可显式启动解释器，但不自动套 Shell，cwd 不构成访问隔离。
`search_text` 搜索空目录返回空匹配，遇到空子目录继续搜索；空目录不作为工具错误。

### 11.2 approval.get / approval.list

```json
{"jsonrpc":"2.0","id":"approval-pending","method":"approval.list","params":{"run_id":"<run_id>","status":"pending","limit":100,"offset":0}}
{"jsonrpc":"2.0","id":"approval-get","method":"approval.get","params":{"id":"<approval_id>"}}
```

`get` 返回单条审批，`list` 返回数组。`run_id`、`status` 都可省略；状态支持 `pending`、`approved`、`rejected`、`cancelled`。分页默认 100，最大 200。

审批字段包括 `id`、`run_id`、`step_id`、`request`、`request_hash`、`status`、`decided_by`、`decision_note`、`created_at`、`updated_at`、`decided_at`。

`request` 是 Go 生成的工具定义、可选工作区、实际目标和规范化参数快照；`request_hash` 绑定本次操作。审批没有过期时间。命令还包含服务端生成的 `request.details`（实际可执行文件、cwd、身份及环境配置摘要），参与指纹；环境值不落库。
无工作区时 `request.workspace` 为 `null`。文件工具的 `request.target` 包含 `requested_path`（请求绝对路径，相对路径已基于工作区解析）、`path`（解析符号链接后的实际绝对路径）、`kind`（`file` 或 `directory`）、`within_workspace`（实际目标是否在工作区内）。这些字段由服务端生成，客户端只提交审批决定及说明。

待审批通知示例，下面只展示事件定位和待决定状态所需的关键字段；实际 `approval` 还包含上述操作快照、哈希及时间字段：

```json
{"jsonrpc":"2.0","method":"approval.requested","params":{"conversation_id":"<conversation_id>","run_id":"<run_id>","step_id":"<step_id>","approval_id":"<approval_id>","approval":{"id":"<approval_id>","run_id":"<run_id>","step_id":"<step_id>","status":"pending","decided_by":null,"decision_note":null,"decided_at":null}}}
```

### 11.3 approval.decide

批准：

```json
{"jsonrpc":"2.0","id":"approval-approve","method":"approval.decide","params":{"approval_id":"<approval_id>","decision":"approved","decision_note":"允许本次读取"}}
```

或者拒绝同一条尚待决定的审批：

```json
{"jsonrpc":"2.0","id":"approval-reject","method":"approval.decide","params":{"approval_id":"<approval_id>","decision":"rejected","decision_note":"不允许本次操作"}}
```

二选一进行测试。同一人工决定按原授权范围重复提交保持幂等。提交相反决定或尝试改动已完成的 AI 决定时返回 `1003`。说明可省略，提供时必须是最多 4096 字节的 UTF-8 文本。

返回保存后的完整审批记录；用户身份由服务写入为 `local_user`。不能由客户端提供或修改 `request`、`request_hash`、`decided_by`。

批准保存成功不代表工具或整个执行已完成，继续等待执行终态。拒绝会将结构化拒绝结果交给模型，模型可以解释或选择其他允许的操作，不必导致 `run.failed`。同一执行中相同被拒绝操作不会重复申请审批。

待审批时可使用 `run.cancel` 取消整个执行，审批随之进入 `cancelled`。`approval.decide` 不接受 `cancelled`、`expired` 或 `user_input` 作为决定。

### 11.4 受限沙箱下三种策略的测试区别

| 策略 | 纯读取（含无工作区／工作区外绝对路径）及工作区内普通修改 | 工作区外普通修改及其他需要审批的操作 |
| --- | --- | --- |
| `on-request` | 自动执行，不创建虚假的用户批准记录 | 询问用户 |
| `always` | 每次有效调用都询问 | 询问用户 |
| `never` | 自动执行 | 直接拒绝，不创建待审批记录 |

默认 workspace-write 模式下，`never` 允许纯读取、工作区内普通补丁及普通沙箱命令；read-only 模式下补丁修改需要审批并被 never 拒绝。其他情况下，纯读取及工作区内普通补丁修改仍可执行，无工作区或工作区外普通修改、大范围覆盖及其他需要审批的操作直接拒绝。删除、外发类别使用受控工具测试验证，并不表示存在相应产品工具。

## 12. 附件输入与文件交付

普通文件以 `file` 内容块提交，不要求模型启用图片类型：

```json
{"jsonrpc":"2.0","id":"chat-file","method":"conversation.send","params":{"model_id":"<model_id>","stream":true,"content":[{"type":"text","text":"请分析文档。"},{"type":"file","path":"<absolute_file_path>","name":"report.docx"}]}}
```

服务受理时保存独立副本，消息块返回 `attachment_ref`、`name`、`mime`、`size`。零字节文件允许提交，JSON 中零大小可能省略。发送给模型的是附件元数据，正文由 Agent 按需读取：读取技能说明、用 `open_attachment` 获取本轮副本，再通过命令工具运行技能脚本或解释器。文件不经 Responses API 预处理，也不自动转成提示词全文。格式能力由客户端实际提供的技能和依赖决定。

附件不存在、无法读取、引用失效或原件超过读取边界时，返回错误码 `1013`，`data.kind` 为 `attachment_unavailable`，消息为受控的附件说明，不包含底层路径或错误正文。真正的内部存储错误仍按内部错误处理；取消与超时保留原有分类。执行中的附件错误也使用 `attachment_unavailable` 分类保存。

每条消息的图片和文件合计最多 8 个，单个原件最多 16 MiB，合计最多 32 MiB。选择、移除和保留文件使用与图片相同的消息受理及重发事务。以下图片能力和像素规则只作用于 `image` 内容块。

仅在厂商模型实际支持图片输入时执行。以下完整更新记录模型能力，并通过 `model_type` 选择启用文本、图片类型；其余可选元数据会清空：

```json
{"jsonrpc":"2.0","id":"model-enable-image","method":"model.update","params":{"id":"<model_id>","provider_id":"<provider_id>","display_name":"测试模型","remote_model_id":"<remote_model_id>","enabled":true,"capabilities":{"image_input":true},"model_type":["text","image"]}}
```

工具默认提供，不需要为图片与工具组合另设开关。图片输入只在类型数组包含 `image` 时启用；`capabilities.image_input` 记录模型能力，不作为用户启用开关。

图片内容块使用本地绝对路径：

```json
{"jsonrpc":"2.0","id":"chat-image","method":"conversation.send","params":{"model_id":"<model_id>","stream":true,"content":[{"type":"text","text":"请描述这张图片。"},{"type":"image","path":"<absolute_image_path>"}]}}
```

图片要求使用规范绝对路径、模型的 `model_type` 包含 `image`，并由具体端点支持。Go 在受理时把原图写入数据目录下的 `attachments/<conversation_id>/<run_id>/<sha256>.<ext>`。消息内容块保存 `type: "image"` 和相对 `attachment_ref`。旧消息中的绝对 `path` 仍可读取，编辑重发时导入副本。模型请求将图片编码为内联数据 URL，原文件路径保留在本机。

每条消息最多 8 张图，原文件每张最多 16 MiB，合计最多 32 MiB。发送版的像素边界为长边 2048、32×32 像素块最多 2500，处理前限制 1600 万像素和单边 16384。PNG 和 JPEG 超过发送边界时等比缩小或重编码。GIF 和 WebP 以原编码发送，超限时提示转换或缩小。发送版单图最多 4 MiB，实际请求 JSON 上限 12 MiB。预检和发送复用本次执行的托管图片准备结果。图片读取、格式和处理上限错误在受理前返回，错误码为 `1013`，`data.kind` 为 `image_read`、`image_format`、`image_limit` 或 `input_limit`。

`conversation.resend` 可提交 `expected_run_id` 和 `retained_attachments`。后者为原提问中保留图片或文件块的零基索引数组，必须与原执行一同提交。服务器只接受该消息的附件索引，新选择的附件继续以 `content` 提交。消息或执行不匹配时拒绝重发。

`conversation.attachment_preview` 接收 `conversation_id`、`message_id` 和零基 `index`，返回 `{ "mime": "image/png", "data": "<Base64>" }`。客户端可用独立的 `path` 参数预览尚未发送的草稿图。预览使用有界的发送尺寸，原图副本保持原字节。`conversation.context_usage` 接收可选的 `draft_images`，按设置中的单图估算计入草稿用量。

图片读取只接受核对身份后的普通文件，使用已打开的固定句柄。Unix 使用非阻塞打开；路径在检查后被替换为命名管道时明确失败。会话附件属于本机应用数据，发送给模型时遵守上面的图片输入规则。

`view_image` 的稳定图片引用保存在工具步骤上下文中；适配层在整批工具结果之后提供视觉输入。`publish_artifact` 保存独立交付副本，执行结束前追加到助手消息的 `file` 块。成功步骤已持久化后发生的中断，在启动时恢复当前分支的交付引用。后续追问可通过 `open_attachment` 重新读取当前分支中的交付物，不依赖已删除的本轮中间目录。

`conversation.attachment_read` 按当前会话、消息、内容块索引和偏移读取原件。可选的 `expected_run_id` 绑定消息版本，版本不符返回错误码 `1003`。桌面端的每个分片请求都携带所选消息的版本。

```json
{"jsonrpc":"2.0","id":"attachment-read","method":"conversation.attachment_read","params":{"conversation_id":"<conversation_id>","message_id":"<message_id>","expected_run_id":"<run_id>","index":1,"offset":0}}
```

返回 `{ "run_id": "<run_id>", "sha256": "<hex>", "name": "report.docx", "mime": "...", "size": 4096, "offset": 0, "data": "<Base64>", "next_offset": null }`。每段不超过 1 MiB，服务端核对完整文件哈希。`next_offset` 为下一段偏移，`null` 表示结束。客户端应逐片核对消息版本、摘要、名称、大小和偏移，并于保存前校验合并后的 SHA-256。空文件返回空 Base64、大小 `0` 和 `next_offset:null`。已替换消息及跨会话索引拒绝读取。

## 13. 执行查询和取消

### run.get / run.list

```json
{"jsonrpc":"2.0","id":"run-get","method":"run.get","params":{"id":"<run_id>"}}
{"jsonrpc":"2.0","id":"run-list","method":"run.list","params":{"conversation_id":"<conversation_id>","limit":100,"offset":0}}
```

`get` 返回执行对象，`list` 返回数组。分页默认 100，最大 200。

执行字段如下：

| 字段 | 说明 |
| --- | --- |
| `id`、`conversation_id` | 执行与会话 ID |
| `replaces_run_id` | 编辑重发时被替代执行的 ID，其他情况为 `null` |
| `model` | 模型及厂商身份快照，含本地 ID、展示名和远端标识 |
| `stream` | 本次模型请求是否流式 |
| `settings_snapshot` | 实际设置及 `revision`；旧执行可能为 `null` |
| `status` | 当前执行状态 |
| `error_kind`、`error_message` | 执行错误，正常完成时为 `null` |
| `created_at`、`updated_at`、`finished_at` | Unix 毫秒时间，未结束时完成时间为 `null` |

当前运行流程产生 `running`、`awaiting_approval`、`awaiting_user_input`、`completed`、`failed`、`cancelled` 状态；重启恢复可将未结束执行标为 `interrupted`。`awaiting_user_input` 表示已持久化问题并等待用户回复；回复提交后继续同一执行，取消或重启不会自动重放。

### run.cancel

```json
{"jsonrpc":"2.0","id":"run-cancel","method":"run.cancel","params":{"run_id":"<run_id>"}}
```

响应：

```json
{"jsonrpc":"2.0","id":"run-cancel","result":{"cancel_requested":true}}
```

返回值表示是否请求取消，不等待清理完成。执行不存在或已确定终态时返回 `false`；已请求取消后仍以终态事件或查询结果为准。

同一会话再次发送会返回忙碌错误；测试并行时，省略 `conversation_id` 发起另一条首次提问，或使用另一个已存在的会话。取消一个执行不会取消其他会话。

## 14. 步骤、原始模型响应和用量

### step.list / step.get

```json
{"jsonrpc":"2.0","id":"step-list","method":"step.list","params":{"run_id":"<run_id>","after_sequence":0,"limit":100}}
{"jsonrpc":"2.0","id":"step-get","method":"step.get","params":{"id":"<step_id>"}}
```

`step.list` 选择 `sequence > after_sequence` 的记录，默认从 0 开始，`limit` 默认 100、最大 200。`step.get` 返回单条步骤元数据。

步骤包含 `id`、`conversation_id`、`run_id`、`parent_step_id`、`sequence`、`type`、`name`、`status`、`input`、模型身份、请求／工具调用标识、错误和时间字段，以及 `output_bytes`、`usage_bytes`、`definition_bytes`。

通知、列表和 `step.get` 均将大型 `output`、`usage`、`definition` 置为 `null`，这不代表数据库中没有数据。通过下面的 `step.data` 获取原始字段。

`step.list` 和 `step.get` 在存储层读取元数据和字段字节数。`step.data` 按偏移从指定字段读取有界字节窗口，长度与窗口取自同一次查询。

参数纠正期间执行保持 running。完整模型响应中的工具参数 JSON 损坏时，失败模型步骤保留原响应和 usage，本轮不创建任何工具步骤；下一模型步骤 input.tool_arguments_correction 记录 source_step_id 和从 0 开始的 call_index。该反馈仅用于本次请求且计入容量校验，不是用户输入或授权。纠正后重新校验和审批；重复同一坏参数且无进展时通过 run.failed 的 invalid_response 和具体安全说明结束。类型错误或简单 Shell 包装则产生 failed 工具步骤，error_kind=invalid_arguments，error_message 提供字段纠正说明，operation.outcome=not_applied。详见 [Agent 工具与审批](tools-and-approvals.md#非交互命令执行)。

单项参数超过 16 KiB 时，失败模型步骤的 `error_kind` 为 `tool_arguments_limit`，说明包含工具名、接收字节数和上限。流式响应可在结束标记前因该边界关闭。确认整批工具未执行且无其他失败后进入同一纠正流程，`input.tool_arguments_correction` 额外记录 `tool`、`actual_bytes`、`limit_bytes`。超限片段及缺失的结束标记保留在失败模型结果中，缺失 usage 不补造。

Windows 沙箱目录计划、ACL 对象数或恢复日志超限时，工具步骤可返回 `resource_limit`，受控说明包含资源名称、实际值和上限，区别于参数或输出超限。命令尚未启动的沙箱装配或进程创建失败返回 `execution_prepare_failed`，只暴露固定阶段及可用的系统错误码，不回显路径、环境或底层错误正文。取消、超时、权限拒绝及未知结果仍优先保留原有分类；特别是资源回收失败不能伪装为命令未执行或执行成功。这些分类不新增 RPC 方法或改变消息结构。

模型步骤 input.token_budget 保存按受理策略解析的规划 input_limit、context_window、max_output_tokens、estimated_input_tokens、estimation_method，估算和模型身份/设置快照分开于实际 usage。关闭自动压缩时普通回答不强制执行该规划预算，且无法解析预算时不附加此字段。

当前实际创建 `model_call`、`tool_call`、`context_compression` 步骤；辅助标题也是单独的 `model_call`。工具步骤通过 `parent_step_id` 关联产生调用的模型步骤，适合客户端按层级折叠和展开。

### step.data

```json
{"jsonrpc":"2.0","id":"step-input","method":"step.data","params":{"step_id":"<step_id>","field":"input","offset":0,"limit":65536}}
{"jsonrpc":"2.0","id":"step-output","method":"step.data","params":{"step_id":"<step_id>","field":"output","offset":0,"limit":65536}}
{"jsonrpc":"2.0","id":"step-usage","method":"step.data","params":{"step_id":"<step_id>","field":"usage","offset":0,"limit":65536}}
{"jsonrpc":"2.0","id":"step-definition","method":"step.data","params":{"step_id":"<step_id>","field":"definition","offset":0,"limit":65536}}
{"jsonrpc":"2.0","id":"step-text","method":"step.data","params":{"step_id":"<step_id>","field":"text","offset":0,"limit":65536}}
```

`field` 支持 `input`、`output`、`usage`、`definition`、`text` 和 `reasoning`。`text` 读取模型步骤中角色为 `assistant` 的统一消息 `context_message.content`，只返回字符串值。`reasoning` 读取模型步骤独立保存的思考正文。两者都直接以 UTF-8 文本返回，无需读取或解析完整的 `output`，旧记录缺少对应字段时返回 `present:false`。`offset` 是字节偏移，必须非负且位于合法 UTF-8 边界。`limit` 默认 65536，范围 4 至 65536。

usage 片段响应示例：

```json
{"jsonrpc":"2.0","id":"step-usage","result":{"step_id":"<step_id>","field":"usage","present":true,"offset":0,"next_offset":18,"total_bytes":18,"done":true,"fragment":"{\"total_tokens\":7}"}}
```

`fragment` 是字符串。`text` 和 `reasoning` 的片段可直接拼接成文本，其他字段拼接完整后再按 JSON 解析。未读完时，把返回的 `next_offset` 原样作为下一次请求的 `offset`。字段缺失时 `present:false`、片段为空，不生成估算用量。

- 模型调用步骤的 `output` 保存协议适配后的完整结果及相关原始响应数据；格式和保存时机见本节后文。
- 模型调用步骤的 `usage` 原样保存厂商返回的用量；主回答、每轮继续调用及辅助标题分别记录，缺失保持未知。
- 工具步骤的 `input` 保存规范化请求、哈希、审批策略、审批人、`settings_revision` 和权限判定。
- `authorization.action` 为 `allow`、`ask`、`deny`；它是规则判定，实际批准或拒绝通过审批记录查询。
- 新工具步骤的 `input.operation_version` 为 `1`。`output` 保存 `result`、`operation`、可选的独立受控 `error`，以及上下文恢复所需的统一消息。错误时仍保留已获得的有效实际输出；没有有效输出的失败保持 `result.error` 结构。

正文与消息状态保存在 conversation_messages，模型原始结果和 usage 保存在具体 model_call 步骤。
非流式 output 包含协议标识、json_response 格式和原响应对象；流式为 stream_result，标准字段组装，未知 delta 扩展按字段保留片段。
未取得可用模型响应时，以 request_error 保存受控 HTTP 状态、调用阶段和供应商请求标识，不保存可能回显凭据的错误体。
usage 原样保留供应商字段，缺失为 NULL；不把零值或估算值当作已返回的用量。标题单独计入其模型步骤，不在父执行重复累计。
流式正文分批保存，终态前保存最终或部分结果；异常进程退出可能丢失尚未落库的最后增量。
消息正文及其更新通知只采用通过累计文本上限检查的增量。超限时执行失败，并保留已接收的部分正文；步骤中的原始响应和实际 usage 独立保存，不会把被拒收的片段重新写入消息。

工具结果中的 `operation` 由服务端保存，例如：

```json
{"result":{"written":true},"operation":{"version":1,"outcome":"applied","request_hash":"<fixed_operation_hash>"},"error":{"kind":"cancelled","message":"操作已取消"}}
```

此例说明“操作已生效、调用随后取消”的记录格式；读取工具的事实为 `none`；`apply_patch` 可以产生修改事实，该工具由模型调用，不是独立 JSON-RPC 方法。
`outcome` 为 `none`（无副作用）、`not_applied`（确认未生效）、`applied`（已生效）、`partially_applied`（部分生效）或 `unknown`（无法确认）；不能仅用步骤或运行的失败／取消状态判断是否生效。
恢复未完成的新步骤时附加 `recovered:true`，已保存的明确事实及实际输出保留，未启动的调用为 `not_applied`，已启动但缺少结果的只读调用为 `none`，其他调用为 `unknown`。旧记录不补造这些字段，数据库结构版本不变。

后续对话会恢复当前分支中失败、取消或中断执行留下的已生效、部分生效或未知操作。通过 `conversation.continue` 显式继续时，也会恢复已保存的只读工具结果。工具调用与结果保持配对，失败回答正文留在历史中。同轮未执行的调用补齐为未执行；编辑重发前的旧分支仍只作审计。
同一固定操作留下未知、部分生效或已生效但报错的结果后，再次调用会要求用户确认，`authorization.reason` 为 `previous_result_requires_confirmation`；`never` 直接拒绝。批准仍需通过执行前校验，明确成功才解除待核实状态；不会自动重试未知操作。

对内置 `run_command`，服务端在重建私有临时目录后仍检查同一命令的待核实状态及原执行中的历史拒绝。审批的 `request_hash` 继续对应本次完整快照，退出码为 0 的成功执行才解除待核实状态。
本节字段通过现有 `step.data` 读取，通知结构和 JSON-RPC 方法不变。工具原始输出仍限 64 KiB，外层事实及上下文封装不计入该工具输出上限。

## 15. 无历史模型调用 model.invoke

此接口用于兼容调用，不创建会话、消息或持久化执行。客户端自己提交完整文本上下文，最多 256 条消息；只接受 `system`、`user`、`assistant` 角色及字符串 `content`。

每次调用重新查询厂商和模型配置，不在网络等待期间占用数据库连接。受理后使用独立的配置快照、消息副本及取消上下文；后续配置修改只影响新调用。

```json
{"jsonrpc":"2.0","id":"invoke-stream","method":"model.invoke","params":{"model_id":"<model_id>","stream":true,"messages":[{"role":"system","content":"请用中文回答。"},{"role":"user","content":"你好，请介绍一下你自己。"}]}}
```

非流式模型请求：

```json
{"jsonrpc":"2.0","id":"invoke-json","method":"model.invoke","params":{"model_id":"<model_id>","stream":false,"messages":[{"role":"user","content":"用一句话说明 Go 的用途。"}]}}
```

两者均先返回：

```json
{"jsonrpc":"2.0","id":"invoke-stream","result":{"run_id":"<invoke_run_id>"}}
```

`stream` 默认 `true`。流式增量使用 `run.text_delta`：

```json
{"jsonrpc":"2.0","method":"run.text_delta","params":{"run_id":"<invoke_run_id>","text":"你好","provider_request_id":"<provider_request_id>"}}
```

非流式完整回答在完成事件中：

```json
{"jsonrpc":"2.0","method":"run.completed","params":{"run_id":"<invoke_run_id>","text":"Go 适合构建网络服务和命令行工具。","provider_request_id":"<provider_request_id>"}}
```

流式完成事件不要求重复携带完整 `text`，客户端累计前面的增量。失败／取消事件的 `params.error` 为带 `code`、`message`、可选 `data` 的受控错误对象。

此接口只接受文本，不提供工具定义或工具循环；模型内容类型及能力元数据不阻止文本请求。图片输入和工具审批使用 `conversation.send` 测试。

`<invoke_run_id>` 是临时执行标识，不是持久化 UUIDv7；可用于 `run.cancel`，不能用于 `run.get`、`run.list` 或 `step.list`。

## 16. 服务端事件与界面处理

通知没有顶层 `id`，`method` 为事件类型；`params` 按需携带会话、执行、步骤和消息标识。普通对话与兼容的 `model.invoke` 共用输出连接，通过 `conversation_id` 区分。每个受理的执行只确定一次终态，收到部分文本不能视为成功；断连不保证终态送达，不提供逐事件重放。

### 16.1 普通对话事件

| 事件 | 主要 `params` 字段 | 处理方式 |
| --- | --- | --- |
| `system.ready` | 服务信息 | 当前连接已就绪 |
| `conversation.created` | `conversation_id`、`run_id`、`conversation` | 首次问题创建会话 |
| `conversation.updated` | `conversation_id`、`conversation`，执行内通常还有 `run_id` | 更新会话属性或标题 |
| `conversation.context_usage.updated` | `conversation_id`、`run_id`、`context_usage` | 更新当前执行数字快照；refresh_required 时重新查询有效历史 |
| `run.started` | `conversation_id`、`run_id`、`run` | 记录受理执行及设置快照 |
| `run.resumed` | `conversation_id`、`run_id`、`run` | 原执行回到运行状态，`run.resumed_at` 为最近一次继续的受理时间 |
| `run.updated` | `conversation_id`、`run_id`、`run` | 更新运行／等待审批状态 |
| `message.created` | 会话、执行、消息标识及 `message` | 新增用户或回答消息 |
| `message.delta` | 消息标识、`block_index`、`delta` | 追加对应文本增量 |
| `message.updated` | 消息标识及完整 `message` | 替换当前消息，包括工具调用轮暂存内容清空 |
| `step.created` | 会话、执行、步骤标识及 `step` | 新增模型／工具步骤 |
| `step.updated` | 标识及 `step` | 更新步骤状态和数据大小，按需查询原始字段 |
| `tool.output` | 会话、执行、步骤标识及 `output` | 输出含步骤内 sequence、stdout/stderr、base64 字节；不是最终结果 |
| `approval.requested` | 会话、执行、步骤标识、`approval_id`、`approval` | 展示确定操作，等待用户决定 |
| `approval.updated` | 同上 | 更新审批决定；不能当作执行完成 |
| `user_input.requested` | 会话、执行、步骤标识、`input_id`、`user_input` | 展示固定问题和选项，等待用户回复 |
| `user_input.updated` | 同上 | 更新已回答、跳过或取消状态；不能当作执行完成 |
| `run.completed` | 会话、执行标识及 `run` | 本次执行完成 |
| `run.failed` | 标识、`run`、通常还有 `error` | 展示失败；最终持久化失败时可能含 `persisted:false` |
| `run.cancelled` | 标识、`run`、通常还有 `error` | 本次执行取消 |

状态落库后通知；若终态持久化失败，run.failed 明确附带 persisted=false，表示数据库终态未确认，不能按成功保存处理。
原始大结果不随每次步骤通知重复发送。重新打开会话通过消息、运行和步骤查询恢复展示。
工作区、会话有未结束执行时，禁止归档、删除和移动等影响执行的操作；标题及置顶可在执行中修改。

普通对话失败事件中，`params.error` 形状是 `{"kind":"incomplete","message":"模型输出未完整完成"}`；与无历史调用的错误对象不同。

对于同一次执行，受理响应排在该执行事件之前；不同会话、标题任务和多个连接的事件可能交错。通过 `conversation_id`、`run_id`、`message_id`、`step_id` 区分，不依赖所有步骤的固定到达顺序。

工具调用过程中可能先出现文本增量，再用 `message.updated` 清空暂存正文，接着继续生成最终回答。客户端收到完整消息更新时应执行替换，不能始终累加。

### 16.2 无历史调用事件

`model.invoke` 使用 `run.text_delta`、`run.completed`、`run.failed`、`run.cancelled`，其 `params` 不包含持久化 `run` 对象或 `conversation_id`。生成事件可带 `provider_request_id`，它与接口请求 ID、执行 ID 分开管理；非流式调用失败时可能附带不完整文本，不能按成功结果处理。

当前不发送 `step.output_delta`、`run.interrupted` 或独立的上下文压缩通知。压缩复用 step.created/step.updated 与执行事件。重启恢复中断状态及新工具步骤的保守操作事实，客户端查询执行记录获取结果，不承诺重放旧事件。

## 17. 错误码与负向测试

请求格式错误、参数错误、接口不存在以及接受前的业务错误通过接口响应的 `error` 返回；
接受后的生成错误通过 `run.failed` / `run.cancelled` 返回。错误只包含受控描述及必要的供应商请求标识、
HTTP 状态，不暴露凭据、原始供应商响应体或底层错误链。

| 错误码 | 常见含义 |
| --- | --- |
| `-32700` | JSON 语法或 UTF-8 无效 |
| `-32600` | 请求对象无效、协议版本错误、批量数组或 ID 类型无效 |
| `-32601` | 接口不存在 |
| `-32602` | 参数缺失、字段未知、类型错误或业务参数无效 |
| `-32603` | 内部处理、存储或查询失败 |
| `1001` | 对应资源不存在 |
| `1002` | 同一厂商下远端模型标识重复 |
| `1003` | 按接口表示设置版本冲突、审批改判冲突、状态限制、关联引用或工作区路径重复等 |
| `1004` | 模型已禁用 |
| `1005` | 所选功能或输出不受当前适配器支持 |
| `1006` | 同会话忙碌、工作区有活动执行或全局活动执行达到上限 |
| `1007` | 操作取消 |
| `1008` | 操作超时 |
| `1009` | 无历史模型调用的受控模型错误等，结合 `error.data.kind` 判断 |
| `1010` | 输出超过字节限制 |
| `1011` | 服务正在关闭 |
| `1012` | 系统凭据不可用或凭据无法解密，`data.kind=credentials_unavailable` |
| `1013` | 附件、图片或请求输入不可用、格式不支持或超过处理边界，结合 `data.kind` 判断 |

错误码存在跨接口复用，应结合方法、`message` 和实际存在的 `data.kind` 解读。普通对话执行后的失败主要通过终态事件中的 `error.kind`、`run.error_kind` 表达，不把 RPC 受理成功当作模型调用成功。

以下 JSON 均可单独发送，用于测试协议校验：

```json
{"jsonrpc":"2.0","id":"bad-method","method":"missing.method","params":{}}
{"jsonrpc":"2.0","id":"bad-field","method":"system.info","params":{"unknown":true}}
{"jsonrpc":"2.0","id":"bad-id","method":"model.get","params":{"id":"not-a-uuid"}}
{"jsonrpc":"2.0","id":"bad-reviewer","method":"settings.update","params":{"key":"execution","revision":1,"value":{"approval_policy":"never","approvals_reviewer":"auto_review"}}}
```

预期依次为 `-32601`、`-32602`、`-32602`、`-32602`。另可手动输入不完整 JSON 验证 `-32700`。

业务边界建议逐项验证：

| 测试 | 预期 |
| --- | --- |
| 保存设置后用旧 `revision` 再保存 | `1003`，原设置不被覆盖 |
| 禁用模型后发起调用 | `1004` |
| 同一会话执行中再次发送 | `1006` |
| 另一个会话同时发送，再取消其中一个 | 其他会话继续；取消结果按事件或查询确认 |
| 将较早的用户消息用于重发 | 拒绝，不能创建旧分支 |
| 待审批时查询及修改应用设置 | 查询／更新可完成，旧任务仍保持旧快照 |
| 批准后重复提交相同决定 | 成功且不重复执行同一步骤 |
| 对已批准的审批再提交拒绝 | `1003` |
| 拒绝后模型再次请求相同操作 | 不再次申请审批，不自动执行该操作 |
| 已归档或删除会话继续发送 | 状态错误；恢复并取消归档后可重试 |
| 工具读取工作区内绝对路径 | 与对应相对路径采用相同审批规则 |
| 纯读取工作区外路径／无工作区绝对路径 | `on-request`、`never` 自动执行，不创建审批；`always` 逐次询问 |
| 普通修改工作区外路径／无工作区绝对路径 | `on-request` 在没有匹配的会话目录写授权时询问；`always` 逐次询问；`never` 拒绝 |
| 无工作区时工具使用相对路径 | 工具结果为 `path_base_required` |
| 等待审批时目标文件或符号链接被替换 | 批准后仍拒绝执行，不读取替换目标 |
| 进程关闭后重新启动同一测试数据目录 | 设置和消息保留，未结束执行标为中断，不自动重试 |

## 18. 实现依据

- 请求、参数和逐行协议：[protocol](../internal/stdio/protocol)、[transport](../internal/stdio/transport)。
- 路由及就绪信息：[router.go](../internal/stdio/router.go)、[server.go](../internal/stdio/server.go)。
- 配置接口：[catalog](../internal/stdio/catalog)、[settings](../internal/stdio/settings)。
- 对话及执行接口：[conversation](../internal/stdio/conversation)、[execution](../internal/stdio/execution)、[approval](../internal/stdio/approval)、[workspace](../internal/stdio/workspace)。
- 进一步的数据与执行约定见 [对话设计](design/conversations.md)。

## 19. 文件补丁工具参数与结果

`apply_patch` 由模型在 `conversation.send` 执行过程中调用，不作为 JSON-RPC 方法单独发送。给模型描述创建或修改要求即可；补丁内容、版本前提和实际目标由 Go 校验，流式参数片段不会触发执行。

读取工具结果的 `result.sha256` 是整个文件内容的 SHA-256，与请求的显示行范围无关。模型工具参数示例：

```json
{"patch":"*** Begin Patch\n*** Update File: notes.txt\n@@\n-hello\n+hello Callum\n*** End Patch\n","base_versions":[{"path":"notes.txt","sha256":"<read_file 返回的 sha256>"}]}
```

新增文件使用 `*** Add File: path` 和以 `+` 开始的正文，`base_versions` 为 `[]`；不覆盖已有目标。更新只接受唯一精确匹配，支持 `@@` 定位行及末尾 `*** End of File` 约束；拒绝删除、移动、不完整语法及无效版本。参数限 16 KiB，每次最多 8 个文件、16 个缺失父目录、单个文件最多 1 MiB，目标路径限 1024 字节。新内容为 LF，更新保留已有换行及被替换文件尾的无换行状态。

多目标工具的审批快照在 `request.plan.targets` 中提供全部目标，客户端需要完整展示，不能只检查旧的 `request.target`。每个目标保存 `requested_path`、`path`、`kind`、`within_workspace`、`action`；文件目标还含 `expected_sha256` 和辅助路径 `recovery_path`、`staging_path`。目录创建是本次操作的一部分。`request.tool.effects` 包括可信计划的额外影响，不能由客户端或模型改写。

普通工作区创建和修改沿用当前策略；可能覆盖全部原文，或移除字节上限至少 4 KiB 且达到原文件一半的修改要求审批。路径含 `.git`、`.codex`、`.agents` 目录时按未知影响询问。工作区外或无工作区普通修改需要审批；`never` 直接拒绝需要审批的操作。冲突以工具 `error.kind:"file_conflict"` 回传，不是新的 JSON-RPC 错误码，也不必导致整次回答失败。

通过 `step.data` 读取 `output` 后，工具的 `result` 包含：

```json
{"changes":[{"path":"/absolute/notes.txt","action":"update","outcome":"applied","before_sha256":"<original>","intended_sha256":"<expected>","observed_sha256":"<observed>"}],"created_directories":[],"recovery_files":[]}
```

这个 `result` 外层仍有 `operation`、可选 `error` 及 `context_message`。`changes` 包括未执行的剩余文件，不能仅按数组中最后一项判断整体成功。取消、写入或清理失败后，已生效结果和实际内容哈希保留；辅助文件位置通过 `recovery_files` 返回。

副本使用 `.callum-patch-<操作指纹>-before`（原文，仅更新）及 `-after`（预期内容），在批准后创建，成功后清理。发生部分写入、未知结果或清理失败时保留，客户端可提示用户核实和人工恢复。不会自动回滚、覆盖同名副本或重试。进程中断后可从步骤 input 查固定路径，但不能把未知状态当作某个文件已成功或尚未写入。已有文件通过原句柄更新以保留权限和 ACL；单文件及多文件均不承诺事务隔离或原子替换。


## 20. 非交互命令执行

服务以 `--runtime-dir` 接入内置解释器后，`python`、`python3`、`node` 裸命令固定到可信资源清单入口，命令工具定义版本为 `9`。子进程 PATH 优先使用同套运行时；启动检查全部文件和链接，命令准备复核解释器完整性。审批 `details.read_only_roots` 展示实际只读资源目录，Windows 的 `readable_roots` 同时包含所需标准库和配套资源。工具说明每轮提供直接 `python3`/`node` 调用示例及内置绝对入口，默认不用登录 Shell 包装；只有确需 Shell 语法时才显式使用非登录 Shell 与内置绝对路径。参数及事件契约保持不变，完整资源和权限规则见 [Agent 工具与审批](tools-and-approvals.md#非交互命令执行)。

`run_command` 是模型工具，通过 `conversation.send` 请求任务，不能将以下工具参数直接作为 stdio 请求发送：

```json
{"command":["go","test","./..."],"cwd":"."}
```

command 是 1 至 256 项字符串数组，整个参数 JSON 不超过 16 KiB。cwd 省略或相对时以绑定工作区为基准；无工作区必须提供绝对 cwd，不使用 Callum 进程目录。可执行文件解析为绝对路径并记录身份；Windows 直接启动 exe/com，脚本需显式指定解释器。stdin 为空，无 PTY、后续输入或后台会话。
命令 effects 固定为 `unknown`。macOS 使用 `/usr/bin/sandbox-exec` 启动 Seatbelt，默认只读，网络关闭，仅本次命令的私有临时目录可写。内置文件工具和 Seatbelt 命令禁止访问 Callum 自身数据目录，目录搜索跳过该目录。沙箱内项目写入也限制重命名该目录在项目内的祖先路径。文件工具拒绝以其他路径访问 SQLite 文件及附属文件。SQLite 文件存在硬链接时拒绝启动 Seatbelt 命令。项目中的 `.git`、`.codex`、`.agents`、`.aws` 仍受写入限制。Go/npm 临时缓存使用本次命令的私有临时目录。

`on-request` 自动执行普通只读沙箱命令，已识别的高风险命令逐次询问。`always` 对有效调用逐次询问，`never` 拒绝需要审批的调用。沙箱失败保留退出码及错误，任何更高权限都需要新的明确请求。

`sandbox_permissions` 省略或为 `use_default` 时，macOS 与 Windows 命令保持只读沙箱。需要项目写入时，提交 `workspace_write` 及非空 `justification`。服务端要求绑定工作区、受理快照允许项目写入和单次审批。批准后，命令可修改或删除真实工作区内的文件，网络仍关闭。请求 `require_escalated` 同样需要说明和单次审批，批准后使用当前系统用户的文件和网络权限。Linux 当前命令逐次审批，`workspace_write` 在没有系统沙箱时不可用。Windows x64 已完成命令启动、隔离与恢复的定向原生验证；Node 子进程管道、Git 辅助程序、完整回归和 ARM64 实机验收仍有缺口，详见 [Windows 原生验证](development.md#windows-原生验证)。

程序解析、环境白名单、Windows AppContainer、ACL 恢复与平台原生验收范围见 [非交互命令执行](tools-and-approvals.md#非交互命令执行)。

Seatbelt 是共享文件系统上的路径访问边界，不是容器或独立文件系统：项目内既有文件的其他硬链接会共享修改，项目内已可写的别名也不构成独立副本；新建硬链接被默认拒绝。路径固定及执行前复核不保证抵抗同时发生的外部重命名，也不锁定程序的完整依赖图。应将项目根目录设为实际任务目录，而非整个用户目录。

审批 `details` 还保存 `execution_boundary`、`sandbox_backend`、`writable_roots`、`network_access`、临时目录规则和策略摘要；临时随机路径不改变操作指纹。工具定义版本为 2，历史快照及指纹不改写。全局旧设置缺少 sandbox_mode 时仅为新任务补足默认；历史任务快照保持缺失并延续旧审批语义，旧客户端更新两字段保留现有模式。

客户端持续读取 JSONL，在命令结束前即可收到：

```json
{"jsonrpc":"2.0","method":"tool.output","params":{"conversation_id":"<conversation_id>","run_id":"<run_id>","step_id":"<step_id>","output":{"sequence":1,"stream":"stdout","encoding":"base64","data":"aGVsbG8K"}}}
```

sequence 在单个步骤内递增，从 1 开始；按 step_id 分流后解码 base64 字节。两个流各自保持读取顺序，不承诺跨流原始写入顺序，也不能把每片视为完整 UTF-8 字符或成功信号。模型 stream=false 仍可收到命令输出；model.invoke 不提供此工具。
每片最多 4 KiB，一次调用最多推送 64 KiB、128 片；最终分别保留 stdout/stderr 的前 16 KiB，按 utf-8 或 base64 编码，每流最多 24 KiB JSON，总结果不超过 64 KiB。超出后继续排空管道，用 truncated、stream_truncated 标记并保存实际读取字节数。

命令结束后用 step.list 定位 name=run_command 的步骤，通过 step.data 查询 output。最终 result 含 execution_boundary、started、pid、exit_code、可选 signal、timed_out、cancelled、cleanup_complete、stdout、stderr、stream_truncated。输出对象为 encoding、data、bytes、truncated。片段不逐片持久化，不承诺断线重放，最终有界结果可查询。
启动失败为 not_applied；正常退出并完成收尾为 applied，仅表示命令调用已执行至退出，业务成败仍看 exit_code，非零码原样返回。启动后取消、超时或结果不明为 unknown，保存部分输出且不自动重试；pid 仅供核实，不授权重启后按旧 PID 结束进程。

沿用 --tool-timeout，默认 30 秒，不包含审批等待。run.cancel 与连接/应用关闭会取消并等待所属执行。Unix 清理独立进程组内的后代，不保证回收主动脱离进程组、由外部服务启动，或在 Callum 异常退出后继续运行的进程；Windows 10+/Server 2016+ 以 Job 管理普通子进程。主进程、管道各最多 2 秒收尾，Windows 另有最多 2 秒 Job 成员确认；清理失败如实报告，审批不等于沙箱隔离。平台原生验证与交叉编译结果分别说明。


## 21. 用户补充输入

普通对话向模型提供 `request_user_input` 工具。模型提交完整参数后，服务验证并冻结问题；这与文件、命令工具的审批相互独立，用户回复不授予操作权限。

```json
{"question":"另一个任务是否已经结束？","options":["已结束，可以复验","仍在进行"]}
```

问题最多 4096 个 UTF-8 字节，`options` 必须是数组，可为空，最多 8 个互不重复的非空选项，每项最多 1024 字节；完整参数最多 16 KiB。拒绝重复、未知字段、空问题及尾随 JSON。选项下标从 0 开始。客户端不能修改已冻结的问题或选项。

```json
{"jsonrpc":"2.0","id":"input-list","method":"user_input.list","params":{"run_id":"<run_id>","status":"pending","limit":100,"offset":0}}
{"jsonrpc":"2.0","id":"input-get","method":"user_input.get","params":{"id":"<input_id>"}}
{"jsonrpc":"2.0","id":"input-option","method":"user_input.submit","params":{"input_id":"<input_id>","run_id":"<run_id>","answer":{"option_index":0,"text":"可选的补充说明","skipped":false}}}
{"jsonrpc":"2.0","id":"input-text","method":"user_input.submit","params":{"input_id":"<input_id>","run_id":"<run_id>","answer":{"option_index":null,"text":"自行撰写的回复","skipped":false}}}
{"jsonrpc":"2.0","id":"input-skip","method":"user_input.submit","params":{"input_id":"<input_id>","run_id":"<run_id>","answer":{"option_index":null,"text":"","skipped":true}}}
```

`get`、`submit` 返回问题对象；`list` 返回数组，`run_id` 必填，`status` 只支持省略或 `pending`，分页范围同其他列表。问题对象包含 `id`、`step_id`（与 `id` 相同）、`conversation_id`、`run_id`、`question`、`options`、`status`、`answer`、`created_at`、`updated_at`。状态为 `pending`、`answered`、`skipped`、`cancelled`、`interrupted` 或 `failed`。未回复时 `answer:null`，已回答和跳过时为提交的固定回复。

文字最多 4096 个 UTF-8 字节；非跳过时必须选中有效选项或填写非空文字，允许选择后附加说明。跳过时必须没有选项和文字。相同回复重复提交幂等，不重复触发模型调用；不同回复、跨执行、取消或中断后的提交会被拒绝。提交失败或结果未知时先查询，不自动重新执行。

请求在现有 `user_input` 类型的步骤中持久化；问题、步骤、执行和回答的等待状态在同一事务中改变。等待期间不持有事务或模型请求槽位，不设置用户回复期限，仍受全局活动执行上限和会话互斥保护。提交成功后固定结果作为对应工具结果继续送给模型，调用与结果保持配对。`run.cancel`、连接关闭或应用退出结束等待；重启恢复把未结束步骤和执行标为 `interrupted`，不自动恢复调用。客户端收起卡片不对应任何决定或取消接口。

## 会话目录授权

目录授权由服务端根据已固定的实际目标与影响类别推导（真实绝对目录 `root_path`、`access: read/read_write`），不改变原始操作快照与指纹，历史待核实操作继续匹配原身份；仅对 on-request 下因工作区外普通修改而询问的有效操作提供；审批对象顶层 `directory_scope` 存在时客户端才可展示选项。新普通修改授权提供包含读取的 read_write；历史 read 授权继续保留、可查询和撤销，但默认纯读取不再依赖它；不隐式扩大为删除、外发、未知操作或命令执行权限。

`approval.decide` 的可选 `scope` 默认 `once`；选择 `conversation_directory` 时，审批决定与 `conversation_directory_grants` 授权在同一事务保存。授权绑定当前 conversation_id，跨提问及重启保留，其他会话不继承。历史一次性审批不会自动升级。授权范围是实际目录路径，目录改名不会自动迁移授权；判断使用路径层级而非字符串前缀，并覆盖多文件计划及辅助路径，符号链接按实际目标校验。

`approval.directory.list` 按 conversation_id 分页查询（limit 默认 100、最大 200，offset 默认 0），返回包含撤销记录的数组；记录包含 id、conversation_id、approval_id、scope、created_at、revoked_at。`approval.directory.revoke` 接收 conversation_id 和 id，重复撤销幂等，不改变来源审批。创建及撤销发布 `directory_grant.updated`，通知包含 conversation_id 与 directory_grant。工具步骤 input.directory_grant_ids 和 authorization.reason=conversation_directory_grant 记录继承来源，不伪造新的用户决定。工具认领事务再次核验撤销状态及范围；撤销不撤回已开始或已单独批准的操作，只使依赖该目录授权的后续操作重新判断。被拒绝或结果待核实的操作、always/never 策略继续执行各自的限制。

```json
{"jsonrpc":"2.0","id":"approve-directory","method":"approval.decide","params":{"approval_id":"<approval_id>","decision":"approved","scope":"conversation_directory"}}
{"jsonrpc":"2.0","id":"directory-grants","method":"approval.directory.list","params":{"conversation_id":"<conversation_id>","limit":100,"offset":0}}
{"jsonrpc":"2.0","id":"revoke-directory","method":"approval.directory.revoke","params":{"conversation_id":"<conversation_id>","id":"<directory_grant_id>"}}
```

scope 仅接受 once、conversation_directory；拒绝决定不能授予目录权限。不支持选项的审批提交目录授权返回 -32602，已决定审批以不同范围重复提交返回 1003，同一决定与范围保持幂等；重复批准不能重新激活已撤销授权。客户端不允许提交 root_path、access 或其他自定义授权字段。

## 独立推理内容

主对话支持 `reasoning.delta` 通知，参数为 `conversation_id`、`run_id`、`step_id` 与字符串 `text`，绑定一个 `model_call` 步骤，不写入回答正文。仅在供应商实际提供推理字段时发送，可能包含显式空字符串，通知不表示步骤成功。结束、取消或失败后通过 `step.data` 的 `reasoning` 字段读取思考正文。活动期间定期保存已接受的片段，进程异常退出可能丢失最近未落盘片段，恢复不会自动重试。失败和取消的推理可能不完整，客户端应结合步骤状态展示。

Chat Completions 适配器识别 `reasoning_content`，缺失或 null 表示未提供，非字符串报协议错误；不从正文中的 `<think>` 等标签推断。成功结果的 `context_message.reasoning` 保留显式字段供适配器在工具循环回传，推理计入输入预算与累计内容边界；失败的部分推理不生成成功上下文。原始供应商结果与 usage 按原有规则保留。旧步骤没有统一推理投影时保持缺失，不解析原始供应商 JSON 补造内容。无需数据库结构迁移。

## MCP 设置与授权

| 方法 | 参数 | 返回 |
| --- | --- | --- |
| `mcp.list` | 空对象 | `revision`、能力标识 `scope_update` 和服务列表。含连接状态、授权状态、到期时间、加密环境变量键名及已发现工具。 |
| `mcp.save` | `revision`、`server`、可选 `secrets`、`confirmed` 和 `clear_scope` | `id`。创建时留空 `server.id`。服务配置整体校验，更新以 revision 校验冲突。|
| `mcp.delete` | `id`、`revision` | `true`。删除服务记录并清除凭据。 |
| `mcp.test` | `id`，本地 stdio 另需 `revision`、`confirmed` | 工具列表，每项含 `name` 和 `description`。 |
| `mcp.oauth.start` | `id` | `status = pending` 和仅提供给桌面主进程的授权 `url`。 |
| `mcp.oauth.status`、`mcp.oauth.cancel` | `id` | `status` 为 `idle`、`pending`、`authorized`、`cancelled` 或 `failed`，可含受控说明。 |
| `mcp.disconnect` | `id` | `true`。清除本地保存的 HTTP 凭据并关闭连接。|

本地服务配置使用 `transport = stdio` 和 `auth = none`，填写 `command`、`args`、可选 `directory` 和普通 `env`。测试和启用本地程序时，客户端展示命令和工作目录后提交 `confirmed = true`。远程配置使用 `transport = streamable_http`，填写 HTTPS `url`，`auth` 可取 `none`、`token` 或 `oauth`。OAuth 可配置 `client_id`、完整的 `redirect_uri` 和 `scope`。两种方式均可配置 `allowed_tools`。替换手填令牌和加密环境变量分别使用 `secrets.token`、`secrets.env`。凭据字段只用于写入，查询返回状态和元数据。

Go 在 `127.0.0.1` 启动临时 OAuth 回调，使用 PKCE S256，默认端口由系统分配。支持预注册的公共 OAuth 客户端和支持动态注册的授权服务。配置固定回调时，按登记路径和端口绑定。授权码交换和刷新都由 Go 发起。浏览器回调页等待换取令牌和保存凭据的最终结果，展示授权成功、取消或失败。页面加载时清理地址栏的回调参数，随后临时监听关闭。服务商拒绝本机回调时，可在服务商支持的情况下配置手填访问令牌。仅允许公网回调的 OAuth 对接需另行设计。常见 MCP 协议错误码为 3010（配置版本冲突）、3012（需要授权）、3013（本机回调）、3014（授权失败）、3015（配置已变化）、3017（连接失败）和 3018（需要预注册客户端）。

`scope` 只适用于远程 OAuth 服务，是以空格分隔的权限名称字符串。显式配置时，动态注册、浏览器授权和令牌刷新均使用该范围。未配置显式范围时，从认证 challenge 或资源元数据发现初始授权范围，刷新沿用原授权。更新连接身份相同的 OAuth 服务时，省略 `server.scope` 保留原范围。服务返回 `scope_update: true` 时，保存请求可在省略 `server.scope` 的同时传入 `clear_scope: true`，明确恢复自动发现。改变或清除原范围会清除凭据和工具选择，需要重新授权。服务商拒绝请求范围时返回 3019。服务商在令牌响应中明确返回的范围与配置不一致时拒绝该令牌并返回 3020。回调已开始时，对应原因通过授权失败状态及浏览器结果页展示。[OAuth 2.0 允许在授予范围与请求一致时省略响应的 `scope`](https://www.rfc-editor.org/rfc/rfc6749.html#section-5.1)。
