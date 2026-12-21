package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"tickd/internal/model"
	"tickd/internal/store"
)

func TestTaskGroupValidationAndCRUD(t *testing.T) {
	ctx := context.Background()
	svc, clk := newTestService(t)

	created, err := svc.CreateTaskGroup(ctx, CreateTaskGroupInput{
		Name:        "  每日签到  ",
		Description: "  签到相关任务  ",
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || created.Name != "每日签到" || created.Description != "签到相关任务" ||
		created.TaskCount != 0 || !created.CreatedAt.Equal(clk.T) || !created.UpdatedAt.Equal(clk.T) {
		t.Fatalf("created group = %+v", created)
	}

	list, err := svc.ListTaskGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != created.ID || list[0].Name != created.Name ||
		list[0].Description != created.Description || list[0].TaskCount != 0 {
		t.Fatalf("listed groups = %+v", list)
	}

	if _, err := svc.CreateTaskGroup(ctx, CreateTaskGroupInput{Name: " 每日签到 "}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate create error = %v, want ErrConflict", err)
	}

	for _, tc := range []struct {
		name        string
		groupName   string
		description string
		field       string
	}{
		{"empty name", "", "", "name"},
		{"whitespace name", "   \t ", "", "name"},
		{"65 rune name", strings.Repeat("组", 65), "", "name"},
		{"newline name", "bad\nname", "", "name"},
		{"tab name", "bad\tname", "", "name"},
		{"nul name", "bad\x00name", "", "name"},
		{"description too long", "合法名称", strings.Repeat("a", 4097), "description"},
		{"nul description", "合法名称", "bad\x00description", "description"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.CreateTaskGroup(ctx, CreateTaskGroupInput{
				Name:        tc.groupName,
				Description: tc.description,
			})
			requireInvalidField(t, err, tc.field)
		})
	}

	maxName := strings.Repeat("组", 64)
	maxDescription := strings.Repeat("a", 4096)
	second, err := svc.CreateTaskGroup(ctx, CreateTaskGroupInput{
		Name:        maxName,
		Description: maxDescription,
	})
	if err != nil {
		t.Fatalf("boundary group create: %v", err)
	}

	clk.Advance(time.Minute)
	newDescription := "  新的描述  "
	updated, err := svc.UpdateTaskGroup(ctx, created.ID, UpdateTaskGroupInput{Description: &newDescription})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != created.Name || updated.Description != "新的描述" ||
		!updated.CreatedAt.Equal(created.CreatedAt) || !updated.UpdatedAt.Equal(clk.T) {
		t.Fatalf("updated description group = %+v", updated)
	}

	clk.Advance(time.Second)
	if _, err := svc.UpdateTaskGroup(ctx, created.ID, UpdateTaskGroupInput{Name: &second.Name}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate rename error = %v, want ErrConflict", err)
	}
	persisted, err := svc.store.GetTaskGroup(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Name != created.Name || persisted.Description != updated.Description ||
		!persisted.UpdatedAt.Equal(updated.UpdatedAt) {
		t.Fatalf("duplicate rename changed group: before=%+v after=%+v", updated, persisted)
	}

	beforeInvalid, err := svc.store.GetTaskGroup(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	emptyName := ""
	whitespaceName := "   \t "
	longName := strings.Repeat("组", 65)
	newlineName := "bad\nname"
	tabName := "bad\tname"
	nulName := "bad\x00name"
	longDescription := strings.Repeat("a", 4097)
	nulDescription := "bad\x00description"
	partialName := "不应写入"
	clk.Advance(time.Minute)
	for _, tc := range []struct {
		name  string
		input UpdateTaskGroupInput
		field string
	}{
		{"empty name", UpdateTaskGroupInput{Name: &emptyName}, "name"},
		{"whitespace name", UpdateTaskGroupInput{Name: &whitespaceName}, "name"},
		{"65 rune name", UpdateTaskGroupInput{Name: &longName}, "name"},
		{"newline name", UpdateTaskGroupInput{Name: &newlineName}, "name"},
		{"tab name", UpdateTaskGroupInput{Name: &tabName}, "name"},
		{"nul name", UpdateTaskGroupInput{Name: &nulName}, "name"},
		{"description too long", UpdateTaskGroupInput{Description: &longDescription}, "description"},
		{"long description with valid name", UpdateTaskGroupInput{Name: &partialName, Description: &longDescription}, "description"},
		{"nul description", UpdateTaskGroupInput{Description: &nulDescription}, "description"},
	} {
		t.Run("update invalid "+tc.name, func(t *testing.T) {
			_, err := svc.UpdateTaskGroup(ctx, created.ID, tc.input)
			requireInvalidField(t, err, tc.field)
		})
	}
	afterInvalid, err := svc.store.GetTaskGroup(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterInvalid.Name != beforeInvalid.Name || afterInvalid.Description != beforeInvalid.Description ||
		afterInvalid.TaskCount != beforeInvalid.TaskCount || !afterInvalid.UpdatedAt.Equal(beforeInvalid.UpdatedAt) {
		t.Fatalf("invalid update changed group: before=%+v after=%+v", beforeInvalid, afterInvalid)
	}

	clk.Advance(time.Minute)
	renamed := "  基础运维  "
	updated, err = svc.UpdateTaskGroup(ctx, created.ID, UpdateTaskGroupInput{Name: &renamed})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "基础运维" || updated.Description != "新的描述" || !updated.UpdatedAt.Equal(clk.T) {
		t.Fatalf("renamed group = %+v", updated)
	}

	beforePatch, err := svc.store.GetTaskGroup(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Minute)
	same, err := svc.UpdateTaskGroup(ctx, created.ID, UpdateTaskGroupInput{})
	if err != nil {
		t.Fatal(err)
	}
	if same.Name != beforePatch.Name || same.Description != beforePatch.Description ||
		same.TaskCount != beforePatch.TaskCount || !same.UpdatedAt.Equal(beforePatch.UpdatedAt) {
		t.Fatalf("empty patch changed group: before=%+v after=%+v", beforePatch, same)
	}
	persisted, err = svc.store.GetTaskGroup(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !persisted.UpdatedAt.Equal(beforePatch.UpdatedAt) {
		t.Fatalf("empty patch updated_at = %v, want %v", persisted.UpdatedAt, beforePatch.UpdatedAt)
	}

	missingName := "任意名称"
	if _, err := svc.UpdateTaskGroup(ctx, "missing-group", UpdateTaskGroupInput{}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("empty update missing group error = %v, want ErrNotFound", err)
	}
	if _, err := svc.UpdateTaskGroup(ctx, "missing-group", UpdateTaskGroupInput{Name: &missingName}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("update missing group error = %v, want ErrNotFound", err)
	}
	if err := svc.DeleteTaskGroup(ctx, "missing-group"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("delete missing group error = %v, want ErrNotFound", err)
	}
	if _, err := svc.store.GetTaskGroup(ctx, "missing-group"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("get missing group error = %v, want ErrNotFound", err)
	}

	if err := svc.DeleteTaskGroup(ctx, created.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.store.GetTaskGroup(ctx, created.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("get deleted group error = %v, want ErrNotFound", err)
	}
	if err := svc.DeleteTaskGroup(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteTaskGroup(ctx, second.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("repeated delete error = %v, want ErrNotFound", err)
	}
	list, err = svc.ListTaskGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("groups after delete = %+v, want empty", list)
	}
}

func TestTaskGroupAssignmentPreservesScheduleAndDeleteUnassigns(t *testing.T) {
	ctx := context.Background()
	svc, clk := newTestService(t)

	group, err := svc.CreateTaskGroup(ctx, CreateTaskGroupInput{Name: "每日签到", Description: "签到相关任务"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := svc.CreateTask(ctx, shellTaskInput())
	if err != nil {
		t.Fatal(err)
	}
	if task.GroupID != nil || task.GroupName != "" {
		t.Fatalf("new task group = (%v, %q), want ungrouped", task.GroupID, task.GroupName)
	}
	originalNext := *task.NextRunAt
	originalRevision := task.Revision

	clk.Advance(time.Minute)
	paddedGroupID := "  " + group.ID + "  "
	assigned, err := svc.UpdateTask(ctx, task.ID, UpdateTaskInput{GroupIDSet: true, GroupID: &paddedGroupID})
	if err != nil {
		t.Fatal(err)
	}
	if assigned.GroupID == nil || *assigned.GroupID != group.ID || assigned.GroupName != group.Name {
		t.Fatalf("assigned task group = (%v, %q), want (%q, %q)", assigned.GroupID, assigned.GroupName, group.ID, group.Name)
	}
	if assigned.NextRunAt == nil || !assigned.NextRunAt.Equal(originalNext) {
		t.Fatalf("group-only update changed next_run_at from %v to %v", originalNext, assigned.NextRunAt)
	}
	if assigned.Revision != originalRevision+1 {
		t.Fatalf("revision after group assignment = %d, want %d", assigned.Revision, originalRevision+1)
	}
	groups, err := svc.ListTaskGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].TaskCount != 1 {
		t.Fatalf("groups after assignment = %+v", groups)
	}

	unknown := "missing-group"
	_, err = svc.UpdateTask(ctx, task.ID, UpdateTaskInput{GroupIDSet: true, GroupID: &unknown})
	requireInvalidField(t, err, "group_id")
	unknownInput := shellTaskInput()
	unknownInput.Name = "unknown-group-task"
	unknownInput.GroupID = &unknown
	_, err = svc.CreateTask(ctx, unknownInput)
	requireInvalidField(t, err, "group_id")
	persisted, err := svc.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.GroupID == nil || *persisted.GroupID != group.ID || persisted.GroupName != group.Name {
		t.Fatalf("task group after rejected update = (%v, %q)", persisted.GroupID, persisted.GroupName)
	}

	clk.Advance(time.Minute)
	renamedTask := "renamed-task"
	renamed, err := svc.UpdateTask(ctx, task.ID, UpdateTaskInput{Name: &renamedTask})
	if err != nil {
		t.Fatal(err)
	}
	if renamed.Name != renamedTask || renamed.GroupID == nil || *renamed.GroupID != group.ID || renamed.GroupName != group.Name {
		t.Fatalf("renamed task = %+v", renamed)
	}
	if renamed.NextRunAt == nil || !renamed.NextRunAt.Equal(originalNext) {
		t.Fatalf("rename changed next_run_at from %v to %v", originalNext, renamed.NextRunAt)
	}

	paused, err := svc.PauseTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if paused.GroupID == nil || *paused.GroupID != group.ID || paused.GroupName != group.Name {
		t.Fatalf("paused task group = (%v, %q)", paused.GroupID, paused.GroupName)
	}
	resumed, err := svc.ResumeTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if resumed.GroupID == nil || *resumed.GroupID != group.ID || resumed.GroupName != group.Name {
		t.Fatalf("resumed task group = (%v, %q)", resumed.GroupID, resumed.GroupName)
	}
	scheduledNext := *resumed.NextRunAt

	cleared, err := svc.UpdateTask(ctx, task.ID, UpdateTaskInput{GroupIDSet: true})
	if err != nil {
		t.Fatal(err)
	}
	if cleared.GroupID != nil || cleared.GroupName != "" {
		t.Fatalf("cleared task group = (%v, %q), want ungrouped", cleared.GroupID, cleared.GroupName)
	}
	if cleared.NextRunAt == nil || !cleared.NextRunAt.Equal(scheduledNext) {
		t.Fatalf("clearing group changed next_run_at from %v to %v", scheduledNext, cleared.NextRunAt)
	}

	if _, err := svc.UpdateTask(ctx, task.ID, UpdateTaskInput{GroupIDSet: true, GroupID: &group.ID}); err != nil {
		t.Fatal(err)
	}
	empty := ""
	cleared, err = svc.UpdateTask(ctx, task.ID, UpdateTaskInput{GroupIDSet: true, GroupID: &empty})
	if err != nil {
		t.Fatal(err)
	}
	if cleared.GroupID != nil || cleared.GroupName != "" {
		t.Fatalf("empty-string cleared task group = (%v, %q), want ungrouped", cleared.GroupID, cleared.GroupName)
	}

	if _, err := svc.UpdateTask(ctx, task.ID, UpdateTaskInput{GroupIDSet: true, GroupID: &group.ID}); err != nil {
		t.Fatal(err)
	}
	spaces := "   "
	cleared, err = svc.UpdateTask(ctx, task.ID, UpdateTaskInput{GroupIDSet: true, GroupID: &spaces})
	if err != nil {
		t.Fatal(err)
	}
	if cleared.GroupID != nil || cleared.GroupName != "" {
		t.Fatalf("whitespace cleared task group = (%v, %q), want ungrouped", cleared.GroupID, cleared.GroupName)
	}

	reassigned, err := svc.UpdateTask(ctx, task.ID, UpdateTaskInput{GroupIDSet: true, GroupID: &group.ID})
	if err != nil {
		t.Fatal(err)
	}
	if reassigned.GroupID == nil || *reassigned.GroupID != group.ID || reassigned.GroupName != group.Name {
		t.Fatalf("reassigned task group = (%v, %q)", reassigned.GroupID, reassigned.GroupName)
	}
	if reassigned.NextRunAt == nil || !reassigned.NextRunAt.Equal(scheduledNext) {
		t.Fatalf("reassignment changed next_run_at from %v to %v", scheduledNext, reassigned.NextRunAt)
	}

	run, err := svc.TriggerTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != model.RunQueued {
		t.Fatalf("queued run status = %s", run.Status)
	}
	beforeDelete, err := svc.store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Minute)
	if err := svc.DeleteTaskGroup(ctx, group.ID); err != nil {
		t.Fatal(err)
	}

	afterDelete, err := svc.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterDelete.GroupID != nil || afterDelete.GroupName != "" {
		t.Fatalf("task group after group delete = (%v, %q), want ungrouped", afterDelete.GroupID, afterDelete.GroupName)
	}
	if afterDelete.Revision != beforeDelete.Revision {
		t.Fatalf("group delete changed revision from %d to %d", beforeDelete.Revision, afterDelete.Revision)
	}
	if afterDelete.NextRunAt == nil || beforeDelete.NextRunAt == nil || !afterDelete.NextRunAt.Equal(*beforeDelete.NextRunAt) {
		t.Fatalf("group delete changed next_run_at from %v to %v", beforeDelete.NextRunAt, afterDelete.NextRunAt)
	}
	if !afterDelete.UpdatedAt.Equal(beforeDelete.UpdatedAt) {
		t.Fatalf("group delete changed updated_at from %v to %v", beforeDelete.UpdatedAt, afterDelete.UpdatedAt)
	}

	queued, err := svc.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if queued.Status != model.RunQueued || queued.Reason != "" {
		t.Fatalf("queued run after group delete = %+v", queued)
	}
	newRun, err := svc.TriggerTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if newRun.Status != model.RunQueued {
		t.Fatalf("new run status = %s", newRun.Status)
	}
	if _, err := svc.PauseTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	resumedAgain, err := svc.ResumeTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if resumedAgain.GroupID != nil || resumedAgain.GroupName != "" {
		t.Fatalf("resumed task after group delete = (%v, %q)", resumedAgain.GroupID, resumedAgain.GroupName)
	}

	groups, err = svc.ListTaskGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 0 {
		t.Fatalf("groups after delete = %+v, want empty", groups)
	}
}

func TestCheckinTaskGroupPreservedAndNewTaskUngrouped(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	root := t.TempDir()
	writeCheckinPlugin(t, root)
	svc.cfg.CheckinDir = root

	view, err := svc.SaveCheckin(ctx, "v2ex", CheckinSaveInput{Values: map[string]string{
		"V2EX_COOKIE": "cookie-one",
	}})
	if err != nil {
		t.Fatal(err)
	}
	task, err := svc.GetTask(ctx, view.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.GroupID != nil || task.GroupName != "" {
		t.Fatalf("new checkin task group = (%v, %q), want ungrouped", task.GroupID, task.GroupName)
	}

	group, err := svc.CreateTaskGroup(ctx, CreateTaskGroupInput{Name: "签到分组", Description: "签到任务"})
	if err != nil {
		t.Fatal(err)
	}
	groupID := group.ID
	assigned, err := svc.UpdateTask(ctx, task.ID, UpdateTaskInput{GroupIDSet: true, GroupID: &groupID})
	if err != nil {
		t.Fatal(err)
	}
	if assigned.GroupID == nil || *assigned.GroupID != group.ID {
		t.Fatalf("assigned checkin task group = %v, want %q", assigned.GroupID, group.ID)
	}

	if _, err := svc.SaveCheckin(ctx, "v2ex", CheckinSaveInput{Values: map[string]string{
		"V2EX_COOKIE": "cookie-two",
	}}); err != nil {
		t.Fatal(err)
	}
	task, err = svc.GetTask(ctx, view.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.GroupID == nil || *task.GroupID != group.ID || task.GroupName != group.Name {
		t.Fatalf("checkin save task group = (%v, %q), want (%q, %q)", task.GroupID, task.GroupName, group.ID, group.Name)
	}
	env := checkinTaskEnv(t, svc, task.ID)
	if env["V2EX_COOKIE"] != "cookie-two" {
		t.Fatalf("checkin save did not update env: %+v", env)
	}

	if err := svc.DeleteTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	groups, err := svc.ListTaskGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].ID != group.ID || groups[0].TaskCount != 0 {
		t.Fatalf("groups after task delete = %+v", groups)
	}
}
