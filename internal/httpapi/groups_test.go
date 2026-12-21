package httpapi

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func createTaskGroupHTTP(t *testing.T, router http.Handler, name, description string) taskGroupDTO {
	t.Helper()
	body := map[string]any{"name": name}
	if description != "" {
		body["description"] = description
	}
	rec := doJSON(t, router, http.MethodPost, "/api/v1/task-groups", testAdminKey, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create task group status = %d body=%s", rec.Code, rec.Body.String())
	}
	var group taskGroupDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &group); err != nil {
		t.Fatalf("decode task group: %v body=%s", err, rec.Body.String())
	}
	return group
}

func decodeTaskGroupList(t *testing.T, data []byte) taskGroupListResponse {
	t.Helper()
	var list taskGroupListResponse
	if err := json.Unmarshal(data, &list); err != nil {
		t.Fatalf("decode task group list: %v body=%s", err, data)
	}
	return list
}

func TestTaskGroupAPIAndPermissions(t *testing.T) {
	router, _ := newTestRouter(t)

	if rec := doJSON(t, router, http.MethodGet, "/api/v1/task-groups", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET status = %d body=%s", rec.Code, rec.Body.String())
	}

	rec := doJSON(t, router, http.MethodGet, "/api/v1/task-groups", testOperatorKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("operator GET status = %d body=%s", rec.Code, rec.Body.String())
	}
	initial := decodeTaskGroupList(t, rec.Body.Bytes())
	if initial.Items == nil || len(initial.Items) != 0 {
		t.Fatalf("initial task groups = %#v, want non-null empty array", initial.Items)
	}

	operatorWrites := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, "/api/v1/task-groups", map[string]any{"name": "operator-group"}},
		{http.MethodPatch, "/api/v1/task-groups/missing", map[string]any{"name": "operator-rename"}},
		{http.MethodDelete, "/api/v1/task-groups/missing", nil},
	}
	for _, tc := range operatorWrites {
		rec := doJSON(t, router, tc.method, tc.path, testOperatorKey, tc.body)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("operator %s %s status = %d body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		got := decodeErrorResponseBody(t, rec.Body.Bytes())
		if got.Error.Code != "forbidden" {
			t.Fatalf("operator %s %s error code = %q, want forbidden", tc.method, tc.path, got.Error.Code)
		}
	}

	rec = doJSON(t, router, http.MethodPost, "/api/v1/task-groups", testAdminKey, map[string]any{
		"name":        "  每日签到  ",
		"description": "  签到相关任务  ",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("admin create status = %d body=%s", rec.Code, rec.Body.String())
	}
	var created taskGroupDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created group: %v body=%s", err, rec.Body.String())
	}
	if created.ID == "" {
		t.Fatalf("created group missing id: %+v", created)
	}
	if created.Name != "每日签到" || created.Description != "签到相关任务" {
		t.Fatalf("created group was not trimmed: %+v", created)
	}
	if created.TaskCount != 0 {
		t.Fatalf("created group task_count = %d, want 0", created.TaskCount)
	}
	if created.CreatedAt == "" || created.UpdatedAt == "" {
		t.Fatalf("created group missing timestamps: %+v", created)
	}

	rec = doJSON(t, router, http.MethodPost, "/api/v1/task-groups", testAdminKey, map[string]any{
		"name": "  每日签到  ",
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate create status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := decodeErrorResponseBody(t, rec.Body.Bytes()); got.Error.Code != "conflict" {
		t.Fatalf("duplicate create error code = %q, want conflict", got.Error.Code)
	}

	for _, name := range []string{"", "   ", "bad\tname", "line\nbreak"} {
		rec := doJSON(t, router, http.MethodPost, "/api/v1/task-groups", testAdminKey, map[string]any{
			"name": name,
		})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid name %q status = %d body=%s", name, rec.Code, rec.Body.String())
		}
		got := decodeErrorResponseBody(t, rec.Body.Bytes())
		if got.Error.Code != "invalid_request" || got.Error.Field != "name" {
			t.Fatalf("invalid name %q error = %+v, want invalid_request field=name", name, got.Error)
		}
	}

	rec = doJSON(t, router, http.MethodPost, "/api/v1/task-groups", testAdminKey, map[string]any{
		"name":  "unknown-field-group",
		"extra": true,
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field create status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := decodeErrorResponseBody(t, rec.Body.Bytes()); got.Error.Code != "invalid_request" {
		t.Fatalf("unknown field create error code = %q, want invalid_request", got.Error.Code)
	}

	rec = doJSON(t, router, http.MethodPatch, "/api/v1/task-groups/"+created.ID, testAdminKey, map[string]any{
		"name":        "  新名称  ",
		"description": "  新描述  ",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("patch group status = %d body=%s", rec.Code, rec.Body.String())
	}
	var updated taskGroupDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode updated group: %v body=%s", err, rec.Body.String())
	}
	if updated.ID != created.ID || updated.Name != "新名称" || updated.Description != "新描述" {
		t.Fatalf("updated group = %+v", updated)
	}
	if updated.TaskCount != 0 || updated.CreatedAt != created.CreatedAt || updated.UpdatedAt == "" {
		t.Fatalf("updated group metadata = %+v", updated)
	}

	for _, tc := range []struct {
		name  string
		body  map[string]any
		field string
	}{
		{"empty name", map[string]any{"name": ""}, "name"},
		{"whitespace name", map[string]any{"name": "   "}, "name"},
		{"tab name", map[string]any{"name": "bad\tname"}, "name"},
		{"newline name", map[string]any{"name": "line\nbreak"}, "name"},
		{"nul name", map[string]any{"name": "bad\x00name"}, "name"},
		{"65 rune name", map[string]any{"name": strings.Repeat("组", 65)}, "name"},
		{"description too long", map[string]any{"description": strings.Repeat("a", 4097)}, "description"},
		{"long description with valid name", map[string]any{
			"name":        "不应写入",
			"description": strings.Repeat("a", 4097),
		}, "description"},
		{"nul description", map[string]any{"description": "bad\x00description"}, "description"},
	} {
		rec := doJSON(t, router, http.MethodPatch, "/api/v1/task-groups/"+created.ID, testAdminKey, tc.body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("patch %s status = %d body=%s", tc.name, rec.Code, rec.Body.String())
		}
		got := decodeErrorResponseBody(t, rec.Body.Bytes())
		if got.Error.Code != "invalid_request" || got.Error.Field != tc.field {
			t.Fatalf("patch %s error = %+v, want invalid_request field=%s", tc.name, got.Error, tc.field)
		}
	}
	rec = doJSON(t, router, http.MethodGet, "/api/v1/task-groups", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list task groups after invalid patches status = %d body=%s", rec.Code, rec.Body.String())
	}
	afterInvalid := decodeTaskGroupList(t, rec.Body.Bytes())
	if len(afterInvalid.Items) != 1 || afterInvalid.Items[0].ID != created.ID {
		t.Fatalf("task groups after invalid patches = %+v", afterInvalid.Items)
	}
	if afterInvalid.Items[0].Name != updated.Name || afterInvalid.Items[0].Description != updated.Description ||
		afterInvalid.Items[0].UpdatedAt != updated.UpdatedAt {
		t.Fatalf("invalid patch changed group: before=%+v after=%+v", updated, afterInvalid.Items[0])
	}

	conflictGroup := createTaskGroupHTTP(t, router, "冲突任务组", "")
	rec = doJSON(t, router, http.MethodPatch, "/api/v1/task-groups/"+created.ID, testAdminKey, map[string]any{
		"name": "  " + conflictGroup.Name + "  ",
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate rename status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := decodeErrorResponseBody(t, rec.Body.Bytes()); got.Error.Code != "conflict" {
		t.Fatalf("duplicate rename error code = %q, want conflict", got.Error.Code)
	}
	rec = doJSON(t, router, http.MethodGet, "/api/v1/task-groups", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list task groups after conflict status = %d body=%s", rec.Code, rec.Body.String())
	}
	afterConflict := decodeTaskGroupList(t, rec.Body.Bytes())
	var conflicted taskGroupDTO
	for _, item := range afterConflict.Items {
		if item.ID == created.ID {
			conflicted = item
		}
	}
	if conflicted.ID != created.ID || conflicted.Name != updated.Name || conflicted.Description != updated.Description ||
		conflicted.UpdatedAt != updated.UpdatedAt {
		t.Fatalf("duplicate rename changed group: before=%+v after=%+v", updated, conflicted)
	}

	rec = doJSON(t, router, http.MethodPatch, "/api/v1/task-groups/"+created.ID, testAdminKey, map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("empty patch status = %d body=%s", rec.Code, rec.Body.String())
	}
	var unchanged taskGroupDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &unchanged); err != nil {
		t.Fatalf("decode empty-patch group: %v body=%s", err, rec.Body.String())
	}
	if unchanged.Name != updated.Name || unchanged.Description != updated.Description || unchanged.UpdatedAt != updated.UpdatedAt {
		t.Fatalf("empty patch changed group: before=%+v after=%+v", updated, unchanged)
	}

	rec = doJSON(t, router, http.MethodPatch, "/api/v1/task-groups/missing", testAdminKey, map[string]any{"name": "x"})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("patch missing status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := decodeErrorResponseBody(t, rec.Body.Bytes()); got.Error.Code != "not_found" {
		t.Fatalf("patch missing error code = %q, want not_found", got.Error.Code)
	}

	rec = doJSON(t, router, http.MethodDelete, "/api/v1/task-groups/missing", testAdminKey, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("delete missing status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := decodeErrorResponseBody(t, rec.Body.Bytes()); got.Error.Code != "not_found" {
		t.Fatalf("delete missing error code = %q, want not_found", got.Error.Code)
	}

	rec = doJSON(t, router, http.MethodDelete, "/api/v1/task-groups/"+created.ID, testAdminKey, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete group status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, router, http.MethodDelete, "/api/v1/task-groups/"+created.ID, testAdminKey, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("repeat delete status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := decodeErrorResponseBody(t, rec.Body.Bytes()); got.Error.Code != "not_found" {
		t.Fatalf("repeat delete error code = %q, want not_found", got.Error.Code)
	}
}

func TestTaskGroupAssignmentFilterAndDeleteOverHTTP(t *testing.T) {
	router, _ := newTestRouter(t)

	group := createTaskGroupHTTP(t, router, "每日签到", "签到相关任务")
	groupID := group.ID

	groupedBody := taskBody("grouped-task")
	groupedBody["group_id"] = groupID
	rec := doJSON(t, router, http.MethodPost, "/api/v1/tasks", testAdminKey, groupedBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create grouped task status = %d body=%s", rec.Code, rec.Body.String())
	}
	var grouped taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &grouped); err != nil {
		t.Fatalf("decode grouped task: %v body=%s", err, rec.Body.String())
	}
	if grouped.GroupID == nil || *grouped.GroupID != groupID || grouped.GroupName != group.Name {
		t.Fatalf("grouped task group fields = id=%v name=%q, want id=%q name=%q",
			grouped.GroupID, grouped.GroupName, groupID, group.Name)
	}

	rec = doJSON(t, router, http.MethodPost, "/api/v1/tasks", testAdminKey, taskBody("ungrouped-task"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create ungrouped task status = %d body=%s", rec.Code, rec.Body.String())
	}
	rawUngrouped := rec.Body.String()
	if !strings.Contains(rawUngrouped, `"group_id":null`) || !strings.Contains(rawUngrouped, `"group_name":""`) {
		t.Fatalf("ungrouped task missing explicit null/empty group fields: %s", rawUngrouped)
	}
	var ungrouped taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &ungrouped); err != nil {
		t.Fatalf("decode ungrouped task: %v body=%s", err, rec.Body.String())
	}
	if ungrouped.GroupID != nil || ungrouped.GroupName != "" {
		t.Fatalf("ungrouped task group fields = id=%v name=%q", ungrouped.GroupID, ungrouped.GroupName)
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/tasks?page_size=100", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list tasks status = %d body=%s", rec.Code, rec.Body.String())
	}
	var listed taskListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode task list: %v body=%s", err, rec.Body.String())
	}
	seen := make(map[string]taskDTO, len(listed.Items))
	for _, item := range listed.Items {
		seen[item.ID] = item
	}
	listedGrouped, ok := seen[grouped.ID]
	if !ok || listedGrouped.GroupID == nil || *listedGrouped.GroupID != groupID || listedGrouped.GroupName != group.Name {
		t.Fatalf("listed grouped task = %+v (found=%v)", listedGrouped, ok)
	}
	listedUngrouped, ok := seen[ungrouped.ID]
	if !ok || listedUngrouped.GroupID != nil || listedUngrouped.GroupName != "" {
		t.Fatalf("listed ungrouped task = %+v (found=%v)", listedUngrouped, ok)
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/tasks?group_id="+url.QueryEscape(groupID), testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("filter grouped tasks status = %d body=%s", rec.Code, rec.Body.String())
	}
	var filtered taskListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &filtered); err != nil {
		t.Fatalf("decode filtered tasks: %v body=%s", err, rec.Body.String())
	}
	if filtered.Total != 1 || len(filtered.Items) != 1 || filtered.Items[0].ID != grouped.ID {
		t.Fatalf("grouped filter = %+v, want only task %s", filtered, grouped.ID)
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/tasks?group_id=none", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("filter ungrouped tasks status = %d body=%s", rec.Code, rec.Body.String())
	}
	var noneFiltered taskListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &noneFiltered); err != nil {
		t.Fatalf("decode ungrouped filtered tasks: %v body=%s", err, rec.Body.String())
	}
	if noneFiltered.Total != 1 || len(noneFiltered.Items) != 1 || noneFiltered.Items[0].ID != ungrouped.ID {
		t.Fatalf("ungrouped filter = %+v, want only task %s", noneFiltered, ungrouped.ID)
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/tasks?group_id=missing-group", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("filter unknown group status = %d body=%s", rec.Code, rec.Body.String())
	}
	var unknownFiltered taskListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &unknownFiltered); err != nil {
		t.Fatalf("decode unknown group filtered tasks: %v body=%s", err, rec.Body.String())
	}
	if unknownFiltered.Total != 0 || len(unknownFiltered.Items) != 0 {
		t.Fatalf("unknown group filter = %+v, want empty", unknownFiltered)
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/tasks/"+grouped.ID, testOperatorKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("operator GET task status = %d body=%s", rec.Code, rec.Body.String())
	}
	var operatorTask taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &operatorTask); err != nil {
		t.Fatalf("decode operator task: %v body=%s", err, rec.Body.String())
	}
	if operatorTask.GroupID == nil || *operatorTask.GroupID != groupID || operatorTask.GroupName != group.Name {
		t.Fatalf("operator task group fields = id=%v name=%q", operatorTask.GroupID, operatorTask.GroupName)
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/task-groups", testOperatorKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("operator GET task-groups status = %d body=%s", rec.Code, rec.Body.String())
	}
	operatorGroups := decodeTaskGroupList(t, rec.Body.Bytes())
	if len(operatorGroups.Items) != 1 || operatorGroups.Items[0].ID != groupID || operatorGroups.Items[0].TaskCount != 1 {
		t.Fatalf("operator task groups = %+v", operatorGroups)
	}

	rec = doJSON(t, router, http.MethodPatch, "/api/v1/tasks/"+grouped.ID, testAdminKey, map[string]any{
		"description": "  changed description  ",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("patch description status = %d body=%s", rec.Code, rec.Body.String())
	}
	var described taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &described); err != nil {
		t.Fatalf("decode described task: %v body=%s", err, rec.Body.String())
	}
	if described.GroupID == nil || *described.GroupID != groupID || described.GroupName != group.Name {
		t.Fatalf("description patch lost group: id=%v name=%q", described.GroupID, described.GroupName)
	}

	rec = doJSON(t, router, http.MethodPatch, "/api/v1/tasks/"+grouped.ID, testAdminKey, map[string]any{
		"group_id": nil,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("clear group null status = %d body=%s", rec.Code, rec.Body.String())
	}
	var clearedNull taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &clearedNull); err != nil {
		t.Fatalf("decode cleared task: %v body=%s", err, rec.Body.String())
	}
	if clearedNull.GroupID != nil || clearedNull.GroupName != "" {
		t.Fatalf("clear null group fields = id=%v name=%q", clearedNull.GroupID, clearedNull.GroupName)
	}

	rec = doJSON(t, router, http.MethodPatch, "/api/v1/tasks/"+grouped.ID, testAdminKey, map[string]any{
		"group_id": groupID,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("reassign group status = %d body=%s", rec.Code, rec.Body.String())
	}
	var reassigned taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &reassigned); err != nil {
		t.Fatalf("decode reassigned task: %v body=%s", err, rec.Body.String())
	}
	if reassigned.GroupID == nil || *reassigned.GroupID != groupID || reassigned.GroupName != group.Name {
		t.Fatalf("reassigned group fields = id=%v name=%q", reassigned.GroupID, reassigned.GroupName)
	}

	rec = doJSON(t, router, http.MethodPatch, "/api/v1/tasks/"+grouped.ID, testAdminKey, map[string]any{
		"group_id": "",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("clear group empty string status = %d body=%s", rec.Code, rec.Body.String())
	}
	var clearedEmpty taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &clearedEmpty); err != nil {
		t.Fatalf("decode cleared task: %v body=%s", err, rec.Body.String())
	}
	if clearedEmpty.GroupID != nil || clearedEmpty.GroupName != "" {
		t.Fatalf("clear empty group fields = id=%v name=%q", clearedEmpty.GroupID, clearedEmpty.GroupName)
	}

	rec = doJSON(t, router, http.MethodPatch, "/api/v1/tasks/"+grouped.ID, testAdminKey, map[string]any{
		"group_id": groupID,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("final reassign group status = %d body=%s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, router, http.MethodPatch, "/api/v1/tasks/"+grouped.ID, testAdminKey, map[string]any{
		"group_id": "missing-group",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("patch unknown group status = %d body=%s", rec.Code, rec.Body.String())
	}
	got := decodeErrorResponseBody(t, rec.Body.Bytes())
	if got.Error.Code != "invalid_request" || got.Error.Field != "group_id" {
		t.Fatalf("patch unknown group error = %+v, want invalid_request field=group_id", got.Error)
	}

	rec = doJSON(t, router, http.MethodPatch, "/api/v1/tasks/"+grouped.ID, testAdminKey, map[string]any{
		"group_id": 123,
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("patch non-string group status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := decodeErrorResponseBody(t, rec.Body.Bytes()); got.Error.Code != "invalid_request" {
		t.Fatalf("patch non-string group error code = %q, want invalid_request", got.Error.Code)
	}

	badCreate := taskBody("bad-group-task")
	badCreate["group_id"] = "missing-group"
	rec = doJSON(t, router, http.MethodPost, "/api/v1/tasks", testAdminKey, badCreate)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("create task with unknown group status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := decodeErrorResponseBody(t, rec.Body.Bytes()); got.Error.Code != "invalid_request" || got.Error.Field != "group_id" {
		t.Fatalf("create task unknown group error = %+v, want invalid_request field=group_id", got.Error)
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/tasks/"+grouped.ID, testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get grouped task after rejected patch status = %d body=%s", rec.Code, rec.Body.String())
	}
	var stillGrouped taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &stillGrouped); err != nil {
		t.Fatalf("decode task after rejected patch: %v body=%s", err, rec.Body.String())
	}
	if stillGrouped.GroupID == nil || *stillGrouped.GroupID != groupID {
		t.Fatalf("rejected patch changed group: %v", stillGrouped.GroupID)
	}

	rec = doJSON(t, router, http.MethodDelete, "/api/v1/task-groups/"+groupID, testAdminKey, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete task group status = %d body=%s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/tasks/"+grouped.ID, testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get task after group delete status = %d body=%s", rec.Code, rec.Body.String())
	}
	rawAfterDelete := rec.Body.String()
	if !strings.Contains(rawAfterDelete, `"group_id":null`) || !strings.Contains(rawAfterDelete, `"group_name":""`) {
		t.Fatalf("task after group delete missing explicit null/empty group fields: %s", rawAfterDelete)
	}
	var afterDelete taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &afterDelete); err != nil {
		t.Fatalf("decode task after group delete: %v body=%s", err, rec.Body.String())
	}
	if afterDelete.GroupID != nil || afterDelete.GroupName != "" {
		t.Fatalf("task after group delete group fields = id=%v name=%q", afterDelete.GroupID, afterDelete.GroupName)
	}

	rec = doJSON(t, router, http.MethodPost, "/api/v1/tasks/"+grouped.ID+"/run", testOperatorKey, nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("trigger task after group delete status = %d body=%s", rec.Code, rec.Body.String())
	}
	var trigger runIDResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &trigger); err != nil || trigger.RunID == "" {
		t.Fatalf("trigger after group delete = %+v err=%v", trigger, err)
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/task-groups", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list task groups after delete status = %d body=%s", rec.Code, rec.Body.String())
	}
	afterGroups := decodeTaskGroupList(t, rec.Body.Bytes())
	if len(afterGroups.Items) != 0 {
		t.Fatalf("task groups after delete = %+v, want empty", afterGroups.Items)
	}
}
