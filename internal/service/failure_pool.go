package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"tickd/internal/failurepool"
	"tickd/internal/model"
	"tickd/internal/store"
)

type FailurePoolFilterInput struct {
	States          []string
	TaskID, GroupID string
	Query           string
	Page, PageSize  int
}

type FailurePoolActionMeta struct {
	Source, Actor, ClientIP, UserAgent, RequestID string
}

type FailureActionOutcome string

const (
	FailureActionConfirm  FailureActionOutcome = "confirm"
	FailureActionApplied  FailureActionOutcome = "applied"
	FailureActionAlready  FailureActionOutcome = "already"
	FailureActionStale    FailureActionOutcome = "stale"
	FailureActionResolved FailureActionOutcome = "resolved"
	FailureActionNotFound FailureActionOutcome = "not_found"
)

type FailureActionView struct {
	Outcome      FailureActionOutcome
	Action       model.FailurePoolAction
	PoolID       string
	TaskName     string
	ErrorSummary string
	LastFailedAt time.Time
	ExpiresAt    time.Time
	Message      string
}

var failurePoolStates = map[string]bool{
	string(model.FailurePoolOpen): true, string(model.FailurePoolIgnored): true,
	string(model.FailurePoolHandled): true, string(model.FailurePoolResolved): true,
}

func (s *Service) ListFailurePool(ctx context.Context, input FailurePoolFilterInput) (store.Page[model.FailurePoolItem], error) {
	states := make([]string, 0, len(input.States))
	seen := make(map[string]bool, len(input.States))
	for _, raw := range input.States {
		state := strings.TrimSpace(raw)
		if state == "" {
			continue
		}
		if !failurePoolStates[state] {
			return store.Page[model.FailurePoolItem]{}, invalid("state", fmt.Sprintf("unsupported failure pool state %q", state))
		}
		if !seen[state] {
			seen[state] = true
			states = append(states, state)
		}
	}
	if len(states) == 0 {
		states = []string{string(model.FailurePoolOpen)}
	}
	query := strings.TrimSpace(input.Query)
	if len([]rune(query)) > 128 {
		return store.Page[model.FailurePoolItem]{}, invalid("q", "q must not exceed 128 characters")
	}
	page, err := s.store.ListFailurePool(ctx, store.FailurePoolFilter{
		States:  states,
		TaskID:  strings.TrimSpace(input.TaskID),
		GroupID: strings.TrimSpace(input.GroupID),
		Query:   query, Page: input.Page, PageSize: input.PageSize,
	})
	if err != nil {
		return page, err
	}
	if page.Items == nil {
		page.Items = []model.FailurePoolItem{}
	}
	return page, nil
}

func (s *Service) ApplyFailurePoolAction(ctx context.Context, id string, action model.FailurePoolAction,
	meta FailurePoolActionMeta) (*model.FailurePoolItem, error) {
	if action != model.FailurePoolActionIgnored && action != model.FailurePoolActionHandled &&
		action != model.FailurePoolActionRestored {
		return nil, invalid("action", fmt.Sprintf("unsupported failure pool action %q", action))
	}
	if meta.Source == "" {
		meta.Source = "api"
	}
	now := s.clock.Now().UTC()
	item, result, err := s.store.ApplyFailurePoolAction(ctx, store.FailurePoolActionInput{
		ID: id, Action: action, Source: meta.Source, Actor: meta.Actor,
		ClientIP: meta.ClientIP, UserAgent: meta.UserAgent, RequestID: meta.RequestID, Now: now,
	})
	if err != nil {
		return nil, err
	}
	switch result {
	case store.FailurePoolActionApplied:
		runID := ""
		if item.LatestRunID != nil {
			runID = *item.LatestRunID
		}
		s.logger.Info("failure pool action",
			"task_id", item.TaskID, "run_id", runID, "action", string(action),
			"source", meta.Source, "actor", meta.Actor, "request_id", meta.RequestID)
		if s.metrics != nil {
			s.metrics.ObserveFailurePoolAction(string(action), meta.Source)
		}
		return item, nil
	case store.FailurePoolActionAlready:
		return item, nil
	case store.FailurePoolActionResolved:
		return nil, store.ErrConflict
	case store.FailurePoolActionStaleRun:
		return nil, store.ErrConflict
	default:
		return nil, store.ErrConflict
	}
}

func (s *Service) failureActionView(ctx context.Context, token string, now time.Time) (*FailureActionView, *model.FailurePoolItem, *failurepool.ActionTokenClaims, error) {
	if s.failureSigner == nil {
		return nil, nil, nil, errors.New("failure action signer is not configured")
	}
	claims, err := s.failureSigner.Verify(token, now)
	if err != nil {
		return nil, nil, nil, err
	}
	item, err := s.store.GetFailurePoolItem(ctx, claims.PoolID)
	if errors.Is(err, store.ErrNotFound) {
		return &FailureActionView{
			Outcome: FailureActionNotFound, Action: claims.Action, PoolID: claims.PoolID,
			ExpiresAt: claims.ExpiresAt, Message: "任务不存在或已删除，无需处理。",
		}, nil, claims, nil
	}
	if err != nil {
		return nil, nil, nil, err
	}
	if item.TaskID != claims.TaskID {
		return nil, nil, nil, failurepool.ErrInvalidToken
	}
	return nil, item, claims, nil
}

func failureActionBaseView(item *model.FailurePoolItem, claims *failurepool.ActionTokenClaims) *FailureActionView {
	view := &FailureActionView{
		Action: claims.Action, PoolID: claims.PoolID, ExpiresAt: claims.ExpiresAt,
	}
	if item != nil {
		view.PoolID = item.ID
		view.TaskName = item.TaskName
		view.ErrorSummary = item.ErrorSummary
		view.LastFailedAt = item.LastFailedAt
	}
	return view
}

func (s *Service) InspectFailureAction(ctx context.Context, token string) (*FailureActionView, error) {
	now := s.clock.Now().UTC()
	view, item, claims, err := s.failureActionView(ctx, token, now)
	if err != nil || view != nil {
		return view, err
	}
	view = failureActionBaseView(item, claims)
	latestRunID := ""
	if item.LatestRunID != nil {
		latestRunID = *item.LatestRunID
	}
	switch {
	case item.State == model.FailurePoolResolved:
		view.Outcome = FailureActionResolved
		view.Message = "任务已恢复正常，无需处理。"
	case latestRunID != claims.RunID:
		view.Outcome = FailureActionStale
		view.Message = "该失败记录已被新的运行替代，请打开失败任务池处理最新记录。"
	case item.State == model.FailurePoolState(claims.Action):
		view.Outcome = FailureActionAlready
		if claims.Action == model.FailurePoolActionIgnored {
			view.Message = "该任务已忽略。"
		} else {
			view.Message = "该任务已处理。"
		}
	default:
		view.Outcome = FailureActionConfirm
		if claims.Action == model.FailurePoolActionIgnored {
			view.Message = "确认忽略该任务的当前失败？"
		} else {
			view.Message = "确认将该任务的当前失败标记为已处理？"
		}
	}
	return view, nil
}

func (s *Service) ApplyFailureActionLink(ctx context.Context, token string, meta FailurePoolActionMeta) (*FailureActionView, error) {
	now := s.clock.Now().UTC()
	view, item, claims, err := s.failureActionView(ctx, token, now)
	if err != nil || view != nil {
		return view, err
	}
	view = failureActionBaseView(item, claims)
	latestRunID := ""
	if item.LatestRunID != nil {
		latestRunID = *item.LatestRunID
	}
	if item.State == model.FailurePoolResolved {
		view.Outcome = FailureActionResolved
		view.Message = "任务已恢复正常，无需处理。"
		return view, nil
	}
	if latestRunID != claims.RunID {
		view.Outcome = FailureActionStale
		view.Message = "该失败记录已被新的运行替代，请打开失败任务池处理最新记录。"
		return view, nil
	}
	updated, result, err := s.store.ApplyFailurePoolAction(ctx, store.FailurePoolActionInput{
		ID: item.ID, Action: claims.Action, ExpectedRunID: claims.RunID, CheckExpectedRunID: true,
		Source: "digest_link", Actor: "link",
		ClientIP: meta.ClientIP, UserAgent: meta.UserAgent, RequestID: meta.RequestID, Now: now,
	})
	if errors.Is(err, store.ErrNotFound) {
		view.Outcome = FailureActionNotFound
		view.Message = "任务不存在或已删除，无需处理。"
		return view, nil
	}
	if err != nil {
		return nil, err
	}
	if updated != nil {
		view = failureActionBaseView(updated, claims)
	}
	switch result {
	case store.FailurePoolActionApplied:
		view.Outcome = FailureActionApplied
		if claims.Action == model.FailurePoolActionIgnored {
			view.Message = "已忽略该任务的当前失败。"
		} else {
			view.Message = "已将该任务的当前失败标记为已处理。"
		}
		runID := latestRunID
		s.logger.Info("failure pool action",
			"task_id", item.TaskID, "run_id", runID, "action", string(claims.Action),
			"source", "digest_link", "actor", "link", "client_ip", meta.ClientIP,
			"request_id", meta.RequestID)
		if s.metrics != nil {
			s.metrics.ObserveFailurePoolAction(string(claims.Action), "digest_link")
		}
	case store.FailurePoolActionAlready:
		view.Outcome = FailureActionAlready
		if claims.Action == model.FailurePoolActionIgnored {
			view.Message = "该任务已忽略。"
		} else {
			view.Message = "该任务已处理。"
		}
	case store.FailurePoolActionResolved:
		view.Outcome = FailureActionResolved
		view.Message = "任务已恢复正常，无需处理。"
	case store.FailurePoolActionStaleRun:
		view.Outcome = FailureActionStale
		view.Message = "该失败记录已被新的运行替代，请打开失败任务池处理最新记录。"
	default:
		view.Outcome = FailureActionResolved
		view.Message = "任务状态已变化，无需处理。"
	}
	return view, nil
}
