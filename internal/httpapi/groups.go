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
