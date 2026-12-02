package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/xiaoyu98628/callum/internal/agent"
	"github.com/xiaoyu98628/callum/internal/conversation"
	"github.com/xiaoyu98628/callum/internal/model"
	"github.com/xiaoyu98628/callum/internal/model/tokens"
	"github.com/xiaoyu98628/callum/internal/tool"
)

func (e *Engine) loop(ctx context.Context, ex conversation.Execution, resolved agent.Resolved, steering *runSteering, startTitle func()) error {
	transcripts, messages, err := e.prepareHistory(ctx, &ex, resolved, false)
	if err != nil {
		return err
	}
	current := executionContext{traces: transcripts, past: messages}
	var reviewGuidance []model.Message
	denied := map[string]bool{}
	if ex.Resumed {
		saved, err := e.repository.ResumeTranscript(ctx, ex.Conversation.ID, ex.Run.ID)
		if err != nil {
			return operationStorageError(ctx, err)
		}
		checkpoint, err := e.repository.LatestCheckpoint(ctx, ex.Conversation.ID, ex.Run.ID)
		if err != nil {
			return operationStorageError(ctx, err)
		}
		if err := current.restore(saved, checkpoint); err != nil {
			return err
		}
		reviewGuidance = slices.Clone(current.steering)
		keys, err := e.repository.RejectedOperationKeys(ctx, ex.Run.ID)
		if err != nil {
			return operationStorageError(ctx, err)
		}
		for _, key := range keys {
			denied[key] = true
		}
	}
	facts, err := e.repository.OperationFacts(ctx, ex.Conversation.ID)
	if err != nil {
		return operationStorageError(ctx, err)
	}
	uncertain := map[string]bool{}
	for _, fact := range facts {
		uncertain[fact.HistoryKey] = true
	}
	extra := e.extraTools(ctx, true, ex.Run.SettingsSnapshot.MCPRevision)
	extraByName := make(map[string]tool.Tool, len(extra))
	for _, t := range extra {
		extraByName[t.Definition().Name] = t
	}
	fixed, definitions, err := e.requestParts(ctx, ex.Conversation, ex.Run.SettingsSnapshot, facts, extra...)
	if err != nil {
		return err
	}
	if ex.Resumed {
		fixed[0].Content += "\n\n用户通过「继续任务」恢复上次停止或中断的任务。结合原需求、已收到的引导及工具结果，完成剩余工作。把确认已经生效的操作作为进度使用。结果未知或部分生效时先用只读方式核实，任何进一步操作仍须经过现有权限检查。"
	}
	totalText := 0
	step := ex.Step
	var meter tokens.Meter
	var correction *argumentCorrection
	previousRejection := ""
	appliedSteering := len(current.steering)
	for round := int64(0); ; round++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		// 参数反馈是本次请求的有界固定上下文，计入预算，不写入用户消息或历史摘要。
		requestFixed := append([]model.Message(nil), fixed...)
		if correction != nil {
			requestFixed = append(requestFixed, correction.message())
		}
		pending, generation, err := e.snapshotSteering(ctx, steering)
		if err != nil {
			return operationStorageError(ctx, err)
		}
		pendingMessages := steeringMessages(pending)
		current.steering = append(current.steering[:appliedSteering], pendingMessages...)
		// 审核只保留真实用户来源；恢复轨迹中的历史摘要即使使用 user 角色，也不能成为授权依据。
		roundGuidance := append(append([]model.Message(nil), reviewGuidance...), pendingMessages...)
		if err := current.fit(ctx, e, &ex, resolved, requestFixed, definitions, &meter, 0, nil); err != nil {
			return err
		}
		effective := current.request(requestFixed, ex)
		e.recordContext(ex, resolved, effective, definitions, &meter, true)
		steeringIDs := make([]string, 0, len(pending))
		for _, item := range pending {
			steeringIDs = append(steeringIDs, item.ID)
		}
		if round > 0 {
			id, err := uuid.NewV7()
			if err != nil {
				return err
			}
			now := time.Now().UnixMilli()
			fields := map[string]any{"purpose": "answer", "protocol": resolved.Protocol, "round": round + 1, "previous_step_id": step.ID}
			if len(steeringIDs) > 0 {
				fields["steering_ids"] = steeringIDs
			}
			if correction != nil {
				fields["tool_arguments_correction"] = correction
			}
			input, err := json.Marshal(fields)
			if err != nil {
				return err
			}
			step, err = e.repository.CreateStep(ctx, agent.Step{ID: id.String(), ConversationID: ex.Conversation.ID, RunID: ex.Run.ID, Type: "model_call", Name: "继续生成回答", Status: agent.Pending, Input: input, Model: &resolved.Snapshot, CreatedAt: now, UpdatedAt: now})
			if err != nil {
				return operationStorageError(ctx, err)
			}
			if err := e.event(ex, "step.created", step.ID, "", step); err != nil {
				return err
			}
		}
		if round == 0 && len(steeringIDs) > 0 {
			var fields map[string]any
			if err := json.Unmarshal(step.Input, &fields); err != nil {
				return err
			}
			fields["steering_ids"] = steeringIDs
			step.Input, err = json.Marshal(fields)
			if err != nil {
				return err
			}
		}
		callback := func() {}
		if round == 0 {
			callback = startTitle
		}
		samplingCtx, finishSampling := steering.samplingContext(ctx, generation)
		result, callErr := e.callModel(ctx, samplingCtx, ex, resolved, step, effective, definitions, callback, &totalText)
		finishSampling()
		if callErr == nil {
			if err := e.applySteering(ctx, ex, step.ID, pending); err != nil {
				return err
			}
			appliedSteering = len(current.steering)
			reviewGuidance = roundGuidance
		}
		if errors.Is(callErr, conversation.ErrSteered) && !errors.Is(callErr, agent.ErrStorage) && ctx.Err() == nil {
			if err := e.saveAnswer(ctx, ex, []model.Block{}, ""); err != nil {
				return err
			}
			continue
		}
		if callErr == nil || !ex.Resumed || round > 0 || len(result.Content) > 0 || result.Text != "" {
			if err := e.saveAnswer(ctx, ex, result.Content, result.Text); err != nil {
				return err
			}
		}
		if callErr != nil {
			if ctx.Err() != nil {
				return errors.Join(ctx.Err(), callErr)
			}
			invalid, repairable := soleArgumentError(callErr)
			if !repairable || (invalid.LimitBytes == 0 && result.FinishReason != "tool_calls") || len(result.Output) == 0 || len(result.ToolCalls) != 0 {
				return callErr
			}
			// 尚未进入工具循环，整批均未执行；保留失败模型步骤及实际 usage，重新生成参数。
			if correction != nil && correction.fingerprint == invalid.Fingerprint {
				return &model.ToolCorrectionStalledError{}
			}
			correction = &argumentCorrection{SourceStepID: step.ID, CallIndex: invalid.Index, Tool: invalid.Tool, ActualBytes: invalid.ActualBytes, LimitBytes: invalid.LimitBytes, fingerprint: invalid.Fingerprint}
			meter.Observe(effective, definitions, result.InputTokens)
			if err := e.saveAnswer(ctx, ex, []model.Block{}, ""); err != nil {
				return err
			}
			continue
		}
		correction = nil
		meter.Observe(effective, definitions, result.InputTokens)
		if len(result.ToolCalls) == 0 {
			sealed, err := e.sealAnswer(ctx, steering)
			if err != nil || sealed {
				return err
			}
			current.current = append(current.current, model.Message{Role: model.RoleAssistant, Content: result.Text, Reasoning: result.Reasoning})
			if err := e.saveAnswer(ctx, ex, []model.Block{}, ""); err != nil {
				return err
			}
			continue
		}
		// 工具调用轮的文本保留在模型步骤中；回答占位恢复为空，再流式展示下一轮正文。
		if err := e.saveAnswer(ctx, ex, []model.Block{}, ""); err != nil {
			return err
		}
		current.current = append(current.current, model.Message{Role: model.RoleAssistant, Content: result.Text, Reasoning: result.Reasoning, ToolCalls: result.ToolCalls})
		// 调用次数不设配额，但每次追加都检查实际上下文，避免大批调用或结果累积失控。
		beforeFit := len(current.past) + len(current.current)
		if err := current.fit(ctx, e, &ex, resolved, fixed, definitions, nil, step.Sequence, result.ToolCalls); err != nil {
			return err
		}
		if len(current.past)+len(current.current) != beforeFit {
			e.recordContext(ex, resolved, current.request(fixed, ex), definitions, nil, true)
		}
		roundResults := make([]model.Message, 0, len(result.ToolCalls))
		for index, call := range result.ToolCalls {
			if err := ctx.Err(); err != nil {
				return err
			}
			var value model.Message
			var err error
			if err = e.beforeTool(ctx, steering, func() error { return nil }); err == nil {
				if call.Name == agent.UserInputTool {
					value, err = e.askUser(ctx, ex, steering, step, call)
				} else {
					value, err = e.callTool(ctx, ex, resolved, steering, reviewGuidance, step, call, denied, uncertain, extraByName[call.Name])
				}
			}
			if errors.Is(err, conversation.ErrSteered) {
				value, err = e.skipSteeredCall(ctx, ex, step, call)
			}
			if err != nil {
				return err
			}
			roundResults = append(roundResults, value)
			current.current = append(current.current, value)
			e.recordContext(ex, resolved, current.request(fixed, ex), definitions, nil, true)
			beforeFit := len(current.past) + len(current.current)
			if err := current.fit(ctx, e, &ex, resolved, fixed, definitions, nil, step.Sequence, result.ToolCalls[index+1:]); err != nil {
				return err
			}
			// 正常工具追加已统计；只有压缩改写上下文后才再次扫描并发布缩减值。
			if len(current.past)+len(current.current) != beforeFit {
				e.recordContext(ex, resolved, current.request(fixed, ex), definitions, nil, true)
			}
		}
		rejected := rejectedArgumentsRound(result.ToolCalls, roundResults)
		if rejected != "" && rejected == previousRejection {
			return &model.ToolCorrectionStalledError{}
		}
		previousRejection = rejected
	}
}

func (e *Engine) saveAnswer(ctx context.Context, ex conversation.Execution, blocks []model.Block, text string) error {
	if len(blocks) == 0 && text != "" {
		blocks = []model.Block{{Type: "text", Text: text}}
	}
	if blocks == nil {
		blocks = []model.Block{}
	}
	blocks = answerBlocks(ex, blocks)
	cleanup, cancel := cleanupContext(ctx)
	defer cancel()
	if err := e.repository.SaveMessage(cleanup, ex.Assistant.ID, blocks, agent.Running); err != nil {
		return errors.Join(agent.ErrStorage, err)
	}
	value := ex.Assistant
	value.Content = blocks
	value.UpdatedAt = time.Now().UnixMilli()
	return e.event(ex, "message.updated", "", value.ID, value)
}

func answerBlocks(ex conversation.Execution, blocks []model.Block) []model.Block {
	if len(ex.PublishedArtifacts) == 0 {
		return blocks
	}
	// 旧交付物留在正文前，流式增量可以用固定索引创建和更新新的正文块。
	content := append([]model.Block(nil), ex.PublishedArtifacts...)
	seen := make(map[string]bool, len(content))
	for _, block := range content {
		seen[block.AttachmentRef] = true
	}
	for _, block := range blocks {
		if block.AttachmentRef == "" || !seen[block.AttachmentRef] {
			content = append(content, block)
			seen[block.AttachmentRef] = true
		}
	}
	return content
}

func toolFailure(err error) json.RawMessage {
	kind, message := "tool_failed", "工具执行失败"
	switch {
	case errors.Is(err, conversation.ErrSteered):
		kind, message = "steered", conversation.ErrSteered.Error()
	case errors.Is(err, tool.ErrConflict):
		kind, message = "file_conflict", tool.ErrConflict.Error()
	case errors.Is(err, tool.ErrUnknownOutcome):
		kind, message = "outcome_unknown", tool.ErrUnknownOutcome.Error()
	case errors.Is(err, tool.ErrPartialOutcome):
		kind, message = "partially_applied", tool.ErrPartialOutcome.Error()
	case errors.Is(err, tool.ErrPathBase):
		kind, message = "path_base_required", tool.ErrPathBase.Error()
	case errors.Is(err, tool.ErrDenied):
		kind, message = "permission_denied", "操作超出权限范围或已被拒绝"
	case errors.Is(err, tool.ErrInvalid):
		kind, message = "invalid_arguments", "工具参数无效"
		if detail, ok := errors.AsType[*tool.ArgumentError](err); ok {
			message = detail.Error()
		}
	case errors.Is(err, tool.ErrUnavailable):
		kind, message = "unavailable", "工具或文件不可用"
	case errors.Is(err, tool.ErrLimit):
		kind, message = "output_limit", "工具输入或结果超过限制"
		if detail, ok := errors.AsType[*tool.ResourceLimitError](err); ok {
			kind, message = "resource_limit", detail.Error()
		}
	case errors.Is(err, context.Canceled):
		kind, message = "cancelled", "操作已取消"
	case errors.Is(err, context.DeadlineExceeded):
		kind, message = "timeout", "工具执行超时"
	case errors.Is(err, model.ErrAttachment):
		kind, message = "attachment_unavailable", model.ErrAttachment.Error()
	}
	if kind == "tool_failed" || kind == "unavailable" {
		if detail, ok := errors.AsType[*tool.PreparationError](err); ok {
			switch {
			case errors.Is(err, context.Canceled):
				kind, message = "cancelled", "操作已取消"
			case errors.Is(err, context.DeadlineExceeded):
				kind, message = "timeout", "工具执行超时"
			default:
				kind, message = "execution_prepare_failed", detail.Error()
			}
		}
	}
	value, _ := json.Marshal(map[string]any{"error": map[string]string{"kind": kind, "message": message}})
	return value
}

// withContextMessage 为跨供应商上下文恢复保存统一消息，不解析供应商协议。
func withContextMessage(output json.RawMessage, message model.Message) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if len(output) > 0 {
		if err := json.Unmarshal(output, &fields); err != nil {
			return nil, err
		}
	}
	if fields == nil {
		fields = map[string]json.RawMessage{}
	}
	raw, err := json.Marshal(message)
	if err != nil {
		return nil, err
	}
	fields["context_message"] = raw
	return json.Marshal(fields)
}
