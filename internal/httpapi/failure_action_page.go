package httpapi

import (
	"bytes"
	"errors"
	"html/template"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"tickd/internal/failurepool"
	"tickd/internal/model"
	"tickd/internal/service"
)

var failureActionTemplate = template.Must(template.New("failure-action").Parse(`<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>tickd 失败任务处理</title>
  <link rel="stylesheet" href="/ui/style.css">
</head>
<body class="failure-action-page">
  <main class="failure-action-card">
    <h1>{{.Heading}}</h1>
    <p class="failure-action-message">{{.Message}}</p>
    {{if .TaskName}}
    <dl class="failure-action-meta">
      <dt>任务</dt><dd>{{.TaskName}}</dd>
      <dt>错误摘要</dt><dd>{{if .ErrorSummary}}{{.ErrorSummary}}{{else}}—{{end}}</dd>
      <dt>最近失败</dt><dd>{{.LastFailedAt}}</dd>
      <dt>链接过期</dt><dd>{{.ExpiresAt}}</dd>
    </dl>
    {{end}}
    {{if .Confirm}}
    <form method="post" action="/failure-action" class="failure-action-form">
      <input type="hidden" name="token" value="{{.Token}}">
      <button type="submit" class="primary">确认{{.ActionLabel}}</button>
    </form>
    {{end}}
    <p class="failure-action-links"><a href="/ui/?view=failures">打开失败任务池</a> · <a href="/ui/">返回 tickd</a></p>
  </main>
</body>
</html>
`))

type failureActionPageData struct {
	Heading      string
	Message      string
	Confirm      bool
	ActionLabel  string
	TaskName     string
	ErrorSummary string
	LastFailedAt string
	ExpiresAt    string
	Token        string
}

func actionLabel(action model.FailurePoolAction) string {
	if action == model.FailurePoolActionIgnored {
		return "忽略"
	}
	return "已处理"
}

func failureActionDataFromView(view *service.FailureActionView, token string, confirm bool) failureActionPageData {
	data := failureActionPageData{
		Message: view.Message,
		Confirm: confirm,
		Token:   token,
	}
	data.ActionLabel = actionLabel(view.Action)
	if confirm {
		data.Heading = "确认" + data.ActionLabel + "异常任务"
	} else {
		data.Heading = "处理结果"
	}
	if view.Outcome == service.FailureActionNotFound {
		data.Heading = "任务不存在"
	}
	data.TaskName = view.TaskName
	data.ErrorSummary = view.ErrorSummary
	if !view.LastFailedAt.IsZero() {
		data.LastFailedAt = view.LastFailedAt.UTC().Format(time.RFC3339)
	}
	if !view.ExpiresAt.IsZero() {
		data.ExpiresAt = view.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return data
}

func renderFailureActionPage(c *gin.Context, status int, data failureActionPageData) {
	var buf bytes.Buffer
	if err := failureActionTemplate.Execute(&buf, data); err != nil {
		c.Data(http.StatusInternalServerError, "text/html; charset=utf-8",
			[]byte("<!doctype html><html><body><p>页面渲染失败。</p></body></html>"))
		return
	}
	c.Data(status, "text/html; charset=utf-8", buf.Bytes())
}

func renderFailureActionError(c *gin.Context, status int, message string) {
	renderFailureActionPage(c, status, failureActionPageData{
		Heading: "无法处理链接",
		Message: message,
	})
}

func (h *Handlers) failureActionPage(c *gin.Context) {
	token := c.Query("token")
	if token == "" {
		renderFailureActionError(c, http.StatusBadRequest, "链接无效或已过期，请重新从通知打开或登录 tickd 处理。")
		return
	}
	view, err := h.service.InspectFailureAction(c.Request.Context(), token)
	if err != nil {
		if errors.Is(err, failurepool.ErrInvalidToken) || errors.Is(err, failurepool.ErrExpiredToken) {
			renderFailureActionError(c, http.StatusBadRequest, "链接无效或已过期，请重新从通知打开或登录 tickd 处理。")
			return
		}
		h.logger.Error("inspect failure action failed", "request_id", requestIDFrom(c), "error", err)
		renderFailureActionError(c, http.StatusInternalServerError, "暂时无法确认该链接，请稍后重试。")
		return
	}
	confirm := view.Outcome == service.FailureActionConfirm
	renderFailureActionPage(c, http.StatusOK, failureActionDataFromView(view, token, confirm))
}

func (h *Handlers) failureActionSubmit(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	if err := c.Request.ParseForm(); err != nil {
		renderFailureActionError(c, http.StatusBadRequest, "链接无效或已过期，请重新从通知打开或登录 tickd 处理。")
		return
	}
	token := c.PostForm("token")
	if token == "" {
		renderFailureActionError(c, http.StatusBadRequest, "链接无效或已过期，请重新从通知打开或登录 tickd 处理。")
		return
	}
	view, err := h.service.ApplyFailureActionLink(c.Request.Context(), token, service.FailurePoolActionMeta{
		Source: "digest_link", Actor: "link", ClientIP: c.ClientIP(),
		UserAgent: c.Request.UserAgent(), RequestID: requestIDFrom(c),
	})
	if err != nil {
		if errors.Is(err, failurepool.ErrInvalidToken) || errors.Is(err, failurepool.ErrExpiredToken) {
			renderFailureActionError(c, http.StatusBadRequest, "链接无效或已过期，请重新从通知打开或登录 tickd 处理。")
			return
		}
		h.logger.Error("apply failure action failed", "request_id", requestIDFrom(c), "error", err)
		renderFailureActionError(c, http.StatusInternalServerError, "暂时无法处理该操作，请稍后重试。")
		return
	}
	renderFailureActionPage(c, http.StatusOK, failureActionDataFromView(view, token, false))
}
