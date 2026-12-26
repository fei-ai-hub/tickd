package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestGroupedTasksEndpoint(t *testing.T) {
	router, _ := newTestRouter(t)
	groupA := createTaskGroupHTTP(t, router, "alpha", "first group")
	groupB := createTaskGroupHTTP(t, router, "beta", "")

	create := func(name string, groupID *string) taskDTO {
		t.Helper()
		body := taskBody(name)
		if groupID != nil {
			body["group_id"] = *groupID
		}
		rec := doJSON(t, router, http.MethodPost, "/api/v1/tasks", testAdminKey, body)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create %s status = %d body=%s", name, rec.Code, rec.Body.String())
		}
		var task taskDTO
		if err := json.Unmarshal(rec.Body.Bytes(), &task); err != nil {
			t.Fatal(err)
		}
		return task
	}
	taskA := create("grouped-a", &groupA.ID)
	taskB := create("grouped-b", &groupB.ID)
	taskFree := create("grouped-free", nil)

	get := func(query string) groupedTaskListResponse {
		t.Helper()
		rec := doJSON(t, router, http.MethodGet, "/api/v1/tasks/grouped"+query, testOperatorKey, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("grouped tasks %q status = %d body=%s", query, rec.Code, rec.Body.String())
		}
		var list groupedTaskListResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
			t.Fatalf("decode grouped tasks %q: %v body=%s", query, err, rec.Body.String())
		}
		return list
	}
	taskNames := func(tasks []taskDTO) []string {
		names := make([]string, len(tasks))
		for i := range tasks {
			names[i] = tasks[i].Name
			if len(tasks[i].Config) != 0 {
				t.Fatalf("grouped task %s leaked config", tasks[i].Name)
			}
		}
		return names
	}

	all := get("")
	if all.Total != 3 || len(all.Groups) != 2 {
		t.Fatalf("all grouped tasks = total %d groups %+v", all.Total, all.Groups)
	}
	if all.Groups[0].ID != groupA.ID || all.Groups[0].Name != "alpha" ||
		all.Groups[0].Description != "first group" || all.Groups[0].TaskCount != 1 {
		t.Fatalf("group A metadata = %+v", all.Groups[0])
	}
	if names := taskNames(all.Groups[0].Tasks); len(names) != 1 || names[0] != taskA.Name {
		t.Fatalf("group A tasks = %v, want [%s]", names, taskA.Name)
	}
	if names := taskNames(all.Groups[1].Tasks); len(names) != 1 || names[0] != taskB.Name {
		t.Fatalf("group B tasks = %v, want [%s]", names, taskB.Name)
	}
	if all.Ungrouped.TaskCount != 1 || len(all.Ungrouped.Tasks) != 1 ||
		all.Ungrouped.Tasks[0].Name != taskFree.Name {
		t.Fatalf("ungrouped = %+v", all.Ungrouped)
	}

	onlyA := get("?group_id=" + groupA.ID)
	if onlyA.Total != 1 || len(onlyA.Groups) != 2 || len(onlyA.Groups[0].Tasks) != 1 ||
		len(onlyA.Groups[1].Tasks) != 0 || onlyA.Ungrouped.TaskCount != 0 {
		t.Fatalf("filtered group A = %+v", onlyA)
	}
	if onlyA.Groups[0].Tasks[0].ID != taskA.ID {
		t.Fatalf("filtered group A task = %+v", onlyA.Groups[0].Tasks[0])
	}

	onlyFree := get("?group_id=none")
	if onlyFree.Total != 1 || len(onlyFree.Groups) != 2 || len(onlyFree.Groups[0].Tasks) != 0 ||
		onlyFree.Ungrouped.TaskCount != 1 || onlyFree.Ungrouped.Tasks[0].ID != taskFree.ID {
		t.Fatalf("filtered ungrouped = %+v", onlyFree)
	}

	missing := get("?group_id=missing")
	if missing.Total != 0 || len(missing.Groups) != 2 || len(missing.Ungrouped.Tasks) != 0 {
		t.Fatalf("filtered missing group = %+v", missing)
	}

	if rec := doJSON(t, router, http.MethodGet, "/api/v1/tasks/grouped", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated grouped tasks status = %d body=%s", rec.Code, rec.Body.String())
	}
}
