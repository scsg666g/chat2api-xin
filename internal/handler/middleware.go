package handler

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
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
			writeError(c, http.StatusUnauthorized, service.ErrUnauthorized)
			c.Abort()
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

// compressMinSize 以下的响应不值得压缩：gzip 头尾的额外开销会让小响应变大。
const compressMinSize = 512

// Compress 对响应做 gzip 压缩。
//
// 号池列表是最大的响应（2k 账号约 5MB），压缩后可降到 1/4 左右。
// 只有普通 JSON 才压缩，事件流与静态资源原样透传；响应体小于 compressMinSize 时
// 也保持原样。写出前先攒一小段，才能在拿到 Content-Type 与实际长度后决定。
func Compress() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !strings.Contains(c.GetHeader("Accept-Encoding"), "gzip") {
			c.Next()
			return
		}
		// 静态资源与图片/缩略图交给原 ResponseWriter，保留 sendfile 与 Range 支持。
		path := c.Request.URL.Path
		if !strings.HasPrefix(path, "/api/") && !strings.HasPrefix(path, "/v1/") {
			c.Next()
			return
		}
		// 包装会屏蔽 io.ReaderFrom，API 响应本来也不走 sendfile，换成压缩收益更大。
		writer := &gzipWriter{ResponseWriter: c.Writer, status: http.StatusOK}
		c.Writer = writer
		c.Next()
		writer.Close()
	}
}

type gzipWriter struct {
	gin.ResponseWriter
	gzip       *gzip.Writer
	pending    []byte
	status     int
	decided    bool
	compressed bool
}

// WriteHeader 只记下状态码：真正的响应头要等到确定编码后再发。
func (w *gzipWriter) WriteHeader(status int) {
	w.status = status
}

// WriteHeaderNow 覆盖 gin 的立即写头行为，否则 Content-Encoding 会晚于响应头写出。
func (w *gzipWriter) WriteHeaderNow() {}

func (w *gzipWriter) Write(data []byte) (int, error) {
	if !w.decided {
		w.pending = append(w.pending, data...)
		if len(w.pending) < compressMinSize {
			return len(data), nil
		}
		// decide 会把攒下的内容（含本次）一并写出。
		w.decide()
		return len(data), nil
	}
	if !w.compressed {
		return w.ResponseWriter.Write(data)
	}
	return w.gzip.Write(data)
}

func (w *gzipWriter) WriteString(value string) (int, error) {
	return w.Write([]byte(value))
}

// Flush 让流式响应（事件流）立即落地：先发头，再把攒下的内容写出去。
func (w *gzipWriter) Flush() {
	w.decide()
	w.ResponseWriter.Flush()
}

// decide 确定编码、发出缓冲内容与响应头，只生效一次。
func (w *gzipWriter) decide() {
	if w.decided {
		return
	}
	w.decided = true
	buffered := w.pending
	w.pending = nil
	if len(buffered) >= compressMinSize && w.shouldCompress() {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Del("Content-Length")
		w.Header().Add("Vary", "Accept-Encoding")
		w.compressed = true
		w.gzip = gzip.NewWriter(w.ResponseWriter)
		w.ResponseWriter.WriteHeader(w.status)
		if len(buffered) > 0 {
			_, _ = w.gzip.Write(buffered)
		}
		return
	}
	w.ResponseWriter.WriteHeader(w.status)
	if len(buffered) > 0 {
		_, _ = w.ResponseWriter.Write(buffered)
	}
}

// shouldCompress 只压缩普通 JSON；图片、压缩包、事件流与静态资源原样透传。
// 静态文件自带 Last-Modified，交给 c.File 直接走 sendfile 更快。
func (w *gzipWriter) shouldCompress() bool {
	if len(w.Header().Get("Last-Modified")) > 0 || len(w.Header().Get("Etag")) > 0 {
		return false
	}
	if len(w.Header().Get("Content-Encoding")) > 0 {
		return false
	}
	return strings.HasPrefix(w.Header().Get("Content-Type"), "application/json")
}

func (w *gzipWriter) Close() {
	w.decide()
	if w.gzip != nil {
		_ = w.gzip.Close()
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
	if isV1(c) {
		writeV1Error(c, 429, "rate_limited", err.Error(), nil)
		return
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
	if isV1(c) {
		writeV1Failure(c, status, err)
		return
	}
	c.JSON(status, gin.H{"detail": gin.H{"error": err.Error()}})
}
