package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"tickd/internal/model"
	"tickd/internal/service"
)

func (h *Handlers) listTaskGroups(c *gin.Context) {
	groups, err := h.service.ListTaskGroups(c.Request.Context())
	if err != nil {
		h.fail(c, err)
		return
	}
	items := make([]taskGroupDTO, 0, len(groups))
	for i := range groups {
		items = append(items, taskGroupToDTO(&groups[i]))
	}
	c.JSON(http.StatusOK, taskGroupListResponse{Items: items})
}

func (h *Handlers) listGroupedTasks(c *gin.Context) {
	view, err := h.service.ListGroupedTasks(c.Request.Context(), c.Query("group_id"))
	if err != nil {
		h.fail(c, err)
		return
	}
	response := groupedTaskListResponse{
		Groups: make([]taskGroupWithTasksDTO, 0, len(view.Groups)),
		Ungrouped: ungroupedTasksDTO{
			TaskCount: len(view.Ungrouped),
			Tasks:     make([]taskDTO, 0, len(view.Ungrouped)),
		},
		Total: view.Total,
	}
	for i := range view.Groups {
		group := &view.Groups[i]
		tasks := make([]taskDTO, 0, len(group.Tasks))
		for j := range group.Tasks {
			tasks = append(tasks, taskSummaryToDTO(&group.Tasks[j]))
		}
		response.Groups = append(response.Groups, taskGroupWithTasksDTO{
			ID:          group.Group.ID,
			Name:        group.Group.Name,
			Description: group.Group.Description,
			TaskCount:   group.Group.TaskCount,
			CreatedAt:   formatTime(group.Group.CreatedAt),
			UpdatedAt:   formatTime(group.Group.UpdatedAt),
			Tasks:       tasks,
		})
	}
	for i := range view.Ungrouped {
		response.Ungrouped.Tasks = append(response.Ungrouped.Tasks, taskSummaryToDTO(&view.Ungrouped[i]))
	}
	c.JSON(http.StatusOK, response)
}

func (h *Handlers) createTaskGroup(c *gin.Context) {
	var req taskGroupRequest
	if err := bindJSON(c, &req); err != nil {
		h.fail(c, err)
		return
	}
	group, err := h.service.CreateTaskGroup(c.Request.Context(), service.CreateTaskGroupInput{
		Name:        req.Name,
		Description: req.Description,
	})
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusCreated, taskGroupToDTO(group))
}

func (h *Handlers) updateTaskGroup(c *gin.Context) {
	var req patchTaskGroupRequest
	if err := bindJSON(c, &req); err != nil {
		h.fail(c, err)
		return
	}
	group, err := h.service.UpdateTaskGroup(c.Request.Context(), c.Param("id"), service.UpdateTaskGroupInput{
		Name:        req.Name,
		Description: req.Description,
	})
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, taskGroupToDTO(group))
}

func (h *Handlers) deleteTaskGroup(c *gin.Context) {
	if err := h.service.DeleteTaskGroup(c.Request.Context(), c.Param("id")); err != nil {
		h.fail(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func taskGroupToDTO(group *model.TaskGroup) taskGroupDTO {
	return taskGroupDTO{
		ID:          group.ID,
		Name:        group.Name,
		Description: group.Description,
		TaskCount:   group.TaskCount,
		CreatedAt:   formatTime(group.CreatedAt),
		UpdatedAt:   formatTime(group.UpdatedAt),
	}
}
