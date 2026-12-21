package service

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"

	"tickd/internal/model"
)

const (
	maxTaskGroupNameRunes        = 64
	maxTaskGroupDescriptionBytes = 4096
)

// CreateTaskGroupInput is the task group definition supplied on creation.
type CreateTaskGroupInput struct {
	Name        string
	Description string
}

// UpdateTaskGroupInput contains optional task group updates. A nil field is
// unchanged; when both fields are nil the current group is returned without
// writing or changing updated_at. Explicit values are trimmed before validation,
// so an explicit empty name is rejected while an empty description clears it.
type UpdateTaskGroupInput struct {
	Name        *string
	Description *string
}

// validateTaskGroup validates a trimmed task group name and description.
func validateTaskGroup(name, description string) error {
	if name == "" {
		return invalid("name", "name is required")
	}
	if utf8.RuneCountInString(name) > maxTaskGroupNameRunes {
		return invalid("name", "name must not exceed 64 characters")
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return invalid("name", "name must not contain control characters")
		}
	}
	if len(description) > maxTaskGroupDescriptionBytes {
		return invalid("description", "description must not exceed 4096 bytes")
	}
	if strings.IndexByte(description, 0) >= 0 {
		return invalid("description", "description must not contain NUL characters")
	}
	return nil
}

// ListTaskGroups returns all task groups with their active task counts.
func (s *Service) ListTaskGroups(ctx context.Context) ([]model.TaskGroup, error) {
	return s.store.ListTaskGroups(ctx)
}

// CreateTaskGroup validates and persists a new task group.
func (s *Service) CreateTaskGroup(ctx context.Context, input CreateTaskGroupInput) (*model.TaskGroup, error) {
	name := strings.TrimSpace(input.Name)
	description := strings.TrimSpace(input.Description)
	if err := validateTaskGroup(name, description); err != nil {
		return nil, err
	}
	now := s.clock.Now().UTC()
	group := &model.TaskGroup{
		ID:          newID(),
		Name:        name,
		Description: description,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := s.store.CreateTaskGroup(ctx, group); err != nil {
		return nil, err
	}
	s.logger.Info("task group created", "group_id", group.ID, "name", group.Name)
	return group, nil
}

// UpdateTaskGroup applies a partial update to an existing task group.
func (s *Service) UpdateTaskGroup(ctx context.Context, id string, input UpdateTaskGroupInput) (*model.TaskGroup, error) {
	current, err := s.store.GetTaskGroup(ctx, id)
	if err != nil {
		return nil, err
	}
	if input.Name == nil && input.Description == nil {
		return current, nil
	}
	updated := *current
	if input.Name != nil {
		updated.Name = strings.TrimSpace(*input.Name)
	}
	if input.Description != nil {
		updated.Description = strings.TrimSpace(*input.Description)
	}
	if err := validateTaskGroup(updated.Name, updated.Description); err != nil {
		return nil, err
	}
	updated.UpdatedAt = s.clock.Now().UTC()
	if err := s.store.UpdateTaskGroup(ctx, &updated); err != nil {
		return nil, err
	}
	s.logger.Info("task group updated", "group_id", updated.ID, "name", updated.Name)
	result, err := s.store.GetTaskGroup(ctx, id)
	if err != nil {
		return nil, err
	}
	return result, nil
}

// DeleteTaskGroup unassigns all tasks in a task group and deletes the group.
func (s *Service) DeleteTaskGroup(ctx context.Context, id string) error {
	ungrouped, err := s.store.DeleteTaskGroup(ctx, id)
	if err != nil {
		return err
	}
	s.logger.Info("task group deleted", "group_id", id, "ungrouped_tasks", ungrouped)
	return nil
}
