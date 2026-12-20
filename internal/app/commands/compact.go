package commands

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/app/runexecutor"
	"github.com/GatewayJ/lark-bridge-agent-sdk/internal/domain/capability"
	agentport "github.com/GatewayJ/lark-bridge-agent-sdk/internal/ports/agent"
)

type compactExecutor interface {
	Compact(context.Context, runexecutor.SubmitRunInput) (*runexecutor.RunExecution, error)
}

func (s *Service) handleCompact(ctx context.Context, req Request) (Response, error) {
	if strings.TrimSpace(req.Args) != "" {
		return message(req.Command, "用法：`/compact`，压缩当前会话。"), nil
	}
	if s.opts.Capability.AgentID != capability.IDCodex {
		return message(req.Command, "当前 Agent 尚未支持会话压缩；`/compact` 目前支持 Codex。"), nil
	}
	identity, policy, ok, explanation, err := s.catalogIdentity(req)
	if err != nil {
		return Response{}, err
	}
	if !ok {
		return message(req.Command, explanation), nil
	}
	if s.opts.SessionCatalog == nil {
		return message(req.Command, "当前没有可压缩的会话。请发送消息建立会话，或者使用 `/resume` 恢复会话。"), nil
	}
	entry, active := s.opts.SessionCatalog.ActiveFor(identity)
	if !active {
		return message(req.Command, "当前没有可压缩的会话。请发送消息建立会话，或者使用 `/resume` 恢复会话。"), nil
	}
	executor, ok := s.opts.Executor.(compactExecutor)
	if !ok {
		return message(req.Command, "当前运行环境尚未提供会话压缩能力。"), nil
	}
	execution, err := executor.Compact(ctx, runexecutor.SubmitRunInput{
		ScopeID: req.ScopeID, ThreadID: entry.ThreadID, Model: entry.Model, Nowait: true,
		Policy: runexecutor.RunPolicy{
			CWDRealpath: policy.CWDRealpath,
			AccessMode:  policy.AccessMode,
			Sandbox:     policy.Sandbox,
			ExpiresAt:   policy.ExpiresAt,
		},
		Observability: runexecutor.Observability{
			Profile: s.opts.ProfileName, Agent: string(s.opts.Capability.AgentID), Source: "command", Stage: "compact",
		},
	})
	if err != nil {
		var rejected *runexecutor.RunRejected
		if errors.As(err, &rejected) {
			switch rejected.Code {
			case runexecutor.RunRejectedAlreadyActive:
				return message(req.Command, "当前会话正在执行任务，请等待任务结束，或使用 `/stop` 停止任务后重新发送 `/compact`。"), nil
			case runexecutor.RunRejectedPoolFull:
				return message(req.Command, "当前可用进程已全部占用，请等待任务结束后重新发送 `/compact`。"), nil
			}
		}
		return message(req.Command, fmt.Sprintf("会话压缩失败：%s", err)), nil
	}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = execution.Stop(stopCtx)
	}()
	for event := range execution.Subscribe(ctx) {
		switch event.Type {
		case agentport.EventDone:
			if event.TerminationReason == agentport.TerminationNormal {
				return appliedMessage(req.Command, "当前会话已完成压缩，会话 ID 保持不变，可以继续发送消息。"), nil
			}
			return message(req.Command, "会话压缩已中断，请重新发送 `/compact`。"), nil
		case agentport.EventError:
			detail := "未收到压缩完成确认"
			if event.Message != nil {
				detail = *event.Message
			}
			return message(req.Command, "会话压缩失败："+detail), nil
		}
	}
	return message(req.Command, "会话压缩已中断，未收到压缩完成确认。"), nil
}
