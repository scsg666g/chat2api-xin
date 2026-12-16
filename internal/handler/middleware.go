package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

func Identity(auth *service.AuthService) gin.HandlerFunc {
	return func(c *gin.Context) {
		authorization := c.GetHeader("Authorization")
		if authorization == "" && c.GetHeader("x-api-key") != "" {
			authorization = "Bearer " + c.GetHeader("x-api-key")
		}
		identity, err := auth.Authenticate(c.Request.Context(), authorization, true)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"detail": gin.H{"error": service.ErrUnauthorized.Error()}})
			return
		}
		c.Set("identity", identity)
		c.Next()
	}
}

func Admin(c *gin.Context) {
	identity, exists := c.Get("identity")
	if !exists || identity.(service.Identity).Role != "admin" {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"detail": gin.H{"error": "需要管理员权限才能执行这个操作"}})
		return
	}
	c.Next()
}

func LimitBody(cfg *config.Config) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, cfg.MaxUploadMB<<20)
		c.Next()
	}
}

func setRequestModel(c *gin.Context, model string) {
	if value, ok := c.Get("monitorSlot"); ok {
		value.(*service.Reservation).SetModel(model)
	}
}

func LimitInferenceRequests(limiter *service.RequestLimiter) gin.HandlerFunc {
	return func(c *gin.Context) {
		slot, err := limiter.ReserveContext(c.Request.Context(), service.RequestInfo{Kind: c.FullPath(), Source: "API"})
		if err != nil {
			writeRequestConcurrencyError(c, err)
			c.Abort()
			return
		}
		c.Header("X-Request-ID", slot.ID)
		c.Request = c.Request.WithContext(slot.Context())
		req := c.Request
		var writer http.ResponseWriter = c.Writer
		if w, ok := writer.(interface{ Unwrap() http.ResponseWriter }); ok {
			writer = w.Unwrap()
		}
		controller := http.NewResponseController(writer)
		// Interrupt stalled uploads as well as upstream I/O, and restore the connection on exit.
		interrupted := make(chan struct{})
		stopRead := context.AfterFunc(req.Context(), func() { defer close(interrupted); controller.SetReadDeadline(time.Now()) })
		resetRead := func() {
			if !stopRead() {
				<-interrupted
			}
			controller.SetReadDeadline(time.Time{})
		}
		defer func() { resetRead(); slot.Release() }()
		if d, ok := req.Context().Deadline(); ok {
			controller.SetReadDeadline(d)
		}
		if req.ProtoMajor == 1 && req.Body != nil && req.Body != http.NoBody && !slot.Deadline().IsZero() {
			controller.SetReadDeadline(slot.Deadline())
			body, err := bufferQueuedBody(req.Body)
			if d, ok := req.Context().Deadline(); ok {
				controller.SetReadDeadline(d)
			} else {
				controller.SetReadDeadline(time.Time{})
			}
			if err != nil {
				if cause := context.Cause(req.Context()); cause != nil {
					if errors.Is(cause, service.ErrImageBudget) {
						slot.Expire()
					} else {
						slot.Cancel()
					}
					writeRequestConcurrencyError(c, cause)
					c.Abort()
					return
				}
				if errors.Is(err, os.ErrDeadlineExceeded) {
					slot.Expire()
				} else {
					slot.Cancel()
				}
				c.Abort()
				var tooLarge *http.MaxBytesError
				switch {
				case errors.Is(err, os.ErrDeadlineExceeded):
					writeRequestConcurrencyError(c, service.ErrQueueTimeout)
				case errors.As(err, &tooLarge):
					writeError(c, http.StatusRequestEntityTooLarge, err)
				default:
					writeError(c, http.StatusBadRequest, errors.New("无法读取排队请求内容"))
				}
				return
			}
			defer body.Close()
			req.Body = body
			// Only inspect buffered, small JSON bodies; never re-read uploads or store prompts.
			if b, ok := body.(*queuedJSON); ok && c.ContentType() == "application/json" {
				var data struct {
					Model string `json:"model"`
				}
				if json.Unmarshal(b.Bytes(), &data) == nil {
					slot.SetModel(data.Model)
				}
			}
		}
		if err := slot.Wait(req.Context()); err != nil {
			writeRequestConcurrencyError(c, err)
			c.Abort()
			return
		}

		c.Set("monitorSlot", slot)
		c.Next()
	}
}

// HTTP/1 detects a disconnected client once the POST body reaches EOF.
// Keep small requests in memory and spill uploads to a private temporary file.
type queuedJSON struct{ *bytes.Buffer }

func (*queuedJSON) Close() error { return nil }

func bufferQueuedBody(body io.Reader) (io.ReadCloser, error) {
	const memoryLimit = 256 << 10
	prefix, err := io.ReadAll(io.LimitReader(body, memoryLimit+1))
	if err != nil {
		return nil, err
	}
	if len(prefix) <= memoryLimit {
		return &queuedJSON{bytes.NewBuffer(prefix)}, nil
	}
	file, err := os.CreateTemp("", "chatgpt2api-queue-*")
	if err != nil {
		return nil, err
	}
	temp := &queuedUpload{file}
	// Unlink immediately where supported. Close also cleans up on Windows.
	os.Remove(file.Name())
	if _, err = io.Copy(file, io.MultiReader(bytes.NewReader(prefix), body)); err == nil {
		_, err = file.Seek(0, io.SeekStart)
	}
	if err != nil {
		temp.Close()
		return nil, err
	}
	return temp, nil
}

type queuedUpload struct{ *os.File }

func (f *queuedUpload) Close() error {
	err := f.File.Close()
	os.Remove(f.Name())
	return err
}

func writeRequestConcurrencyError(c *gin.Context, err error) {
	var code string
	switch err {
	case service.ErrAdminCancelled, service.ErrImageBudget, context.DeadlineExceeded:
		writeImageError(c, service.ImageContextError(err))
		return
	case service.ErrRequestConcurrency:
		code = "project_concurrency_limit"
	case service.ErrQueueFull:
		code = "project_queue_full"
	case service.ErrQueueTimeout:
		code = "project_queue_timeout"
	default:
		return // The client disconnected while waiting.
	}
	c.JSON(http.StatusTooManyRequests, gin.H{"error": gin.H{
		"message": err.Error(),
		"type":    "rate_limit_error",
		"code":    code,
	}})
}

func CORS(c *gin.Context) {
	c.Header("Access-Control-Allow-Origin", "*")
	c.Header("Access-Control-Allow-Headers", "*")
	c.Header("Access-Control-Allow-Methods", "*")
	if c.Request.Method == http.MethodOptions {
		c.AbortWithStatus(http.StatusNoContent)
		return
	}
	c.Next()
}

func identity(c *gin.Context) service.Identity {
	value, _ := c.Get("identity")
	return value.(service.Identity)
}

func writeResult(c *gin.Context, value any, err error) {
	if err != nil {
		writeError(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, value)
}

func writeError(c *gin.Context, status int, err error) {
	c.JSON(status, gin.H{"detail": gin.H{"error": err.Error()}})
}
