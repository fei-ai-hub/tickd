package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"

	"github.com/gin-gonic/gin"

	"tickd/internal/service"
	"tickd/internal/store"
)

type errorDetail struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Field     string `json:"field,omitempty"`
	RequestID string `json:"request_id,omitempty"`
}

type errorResponse struct {
	Error errorDetail `json:"error"`
}

func respondError(c *gin.Context, status int, code, message string) {
	c.AbortWithStatusJSON(status, errorResponse{Error: errorDetail{
		Code: code, Message: message, RequestID: requestIDFrom(c),
	}})
}

func respondValidation(c *gin.Context, err *service.ValidationError) {
	status := http.StatusBadRequest
	if err.Code == "invalid_schedule" {
		status = http.StatusUnprocessableEntity
	}
	c.AbortWithStatusJSON(status, errorResponse{Error: errorDetail{
		Code: err.Code, Message: err.Message, Field: err.Field, RequestID: requestIDFrom(c),
	}})
}

func (h *Handlers) fail(c *gin.Context, err error) {
	var validation *service.ValidationError
	if errors.As(err, &validation) {
		respondValidation(c, validation)
		return
	}
	var maxBytes *http.MaxBytesError
	if errors.As(err, &maxBytes) {
		respondError(c, http.StatusRequestEntityTooLarge, "payload_too_large", "request body is too large")
		return
	}
	var upstream *service.UpstreamError
	if errors.As(err, &upstream) {
		respondError(c, http.StatusBadGateway, "upstream_error", upstream.Message)
		return
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		respondError(c, http.StatusNotFound, "not_found", "resource not found")
	case errors.Is(err, store.ErrConflict):
		respondError(c, http.StatusConflict, "conflict", "resource was modified concurrently or is in an invalid state")
	case errors.Is(err, store.ErrOverlap):
		respondError(c, http.StatusConflict, "conflict", "task is already running")
	case errors.Is(err, store.ErrQueueFull):
		respondError(c, http.StatusConflict, "queue_full", "pending run queue is full")
	case errors.Is(err, service.ErrLogNotFound):
		respondError(c, http.StatusNotFound, "log_not_found", "run log is not available")
	default:
		h.logger.Error("http handler failed", "request_id", requestIDFrom(c), "path", c.Request.URL.Path, "error", err)
		respondError(c, http.StatusInternalServerError, "internal", "internal server error")
	}
}

func isJSONContentType(value string) bool {
	mediaType, _, err := mime.ParseMediaType(value)
	return err == nil && mediaType == "application/json"
}

func bindJSON(c *gin.Context, dst any) error {
	dec := json.NewDecoder(c.Request.Body)
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		var maxBytes *http.MaxBytesError
		if errors.As(err, &maxBytes) {
			return maxBytes
		}
		return invalidJSONBody()
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		var maxBytes *http.MaxBytesError
		if errors.As(err, &maxBytes) {
			return maxBytes
		}
		return invalidJSONBody()
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return invalidJSONBody()
	}
	strict := json.NewDecoder(bytes.NewReader(raw))
	strict.DisallowUnknownFields()
	if err := strict.Decode(dst); err != nil {
		return invalidJSONBody()
	}
	return nil
}

func invalidJSONBody() error {
	return &service.ValidationError{Field: "body", Message: "invalid JSON body", Code: "invalid_request"}
}
