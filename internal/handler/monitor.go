package handler

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

func RegisterMonitor(admin *gin.RouterGroup, l *service.RequestLimiter, repo *repository.Repository) {
	g := admin.Group("/monitor")
	g.GET("/count", func(c *gin.Context) {
		waiting, capacity := l.Counts()
		c.JSON(http.StatusOK, gin.H{"waiting": waiting, "capacity": capacity})
	})
	g.GET("/live", func(c *gin.Context) { c.JSON(http.StatusOK, l.Snapshot()) })
	g.POST("/requests/:id/cancel", func(c *gin.Context) {
		if !l.CancelRequest(c.Param("id")) {
			writeError(c, 409, errors.New("请求已结束或正在取消"))
			return
		}
		c.JSON(200, gin.H{"ok": true})
	})
	g.GET("/logs/:id", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		item, err := repo.RequestLog(c.Request.Context(), c.Param("id"))
		if errors.Is(err, repository.ErrNotFound) {
			writeError(c, 404, errors.New("调用日志已清除或尚未生成"))
			return
		}
		l.AttachSelections(item)
		writeResult(c, toLogResponse(item), err)
	})
	g.GET("/quality", func(c *gin.Context) {
		window := map[string]time.Duration{"1h": time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour}[c.Query("period")]
		if window == 0 {
			writeError(c, 400, errors.New("无效的统计周期"))
			return
		}
		rows, err := repo.ImageMetrics(c.Request.Context(), time.Now().Add(-window).Unix())
		writeResult(c, service.SummarizeImages(rows), err)
	})
	g.GET("/trend", func(c *gin.Context) {
		var window, step time.Duration
		switch c.Query("period") {
		case "1h":
			window, step = time.Hour, time.Minute
		case "24h":
			window, step = 24*time.Hour, 5*time.Minute
		case "7d":
			window, step = 7*24*time.Hour, 30*time.Minute
		default:
			writeError(c, 400, errors.New("无效的统计周期"))
			return
		}
		data, err := l.Trend(c.Request.Context(), repo, window, step)
		writeResult(c, data, err)
	})
	g.GET("/records", func(c *gin.Context) {
		f, err := queueFilter(c)
		if err != nil {
			writeError(c, 400, err)
			return
		}
		page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
		size, _ := strconv.Atoi(c.DefaultQuery("size", "20"))
		if page < 1 || page > 10000000 || size < 1 || size > 100 {
			writeError(c, 400, errors.New("无效的分页参数"))
			return
		}
		out, err := repo.QueueRecords(c.Request.Context(), f, page, size)
		writeResult(c, out, err)
	})
	g.DELETE("/records", func(c *gin.Context) {
		f, err := queueFilter(c)
		if err != nil {
			writeError(c, 400, err)
			return
		}
		through, err := strconv.ParseInt(c.Query("through"), 10, 64)
		scope := "filtered"
		if f == (repository.QueueFilter{}) {
			scope = "all"
		}
		if err != nil || through <= 0 || c.Query("scope") != scope {
			writeError(c, 400, errors.New("请确认清除范围并刷新排队记录"))
			return
		}
		count, err := repo.ClearQueueRecords(c.Request.Context(), f, through)
		writeResult(c, gin.H{"removed": count}, err)
	})
}

func queueFilter(c *gin.Context) (repository.QueueFilter, error) {
	f := repository.QueueFilter{Result: c.Query("result")}
	switch f.Result {
	case "", "full", "limited", "timeout", "cancelled", "granted":
	default:
		return f, errors.New("无效的排队结果")
	}
	if c.Query("start") != "" || c.Query("end") != "" {
		start, e1 := time.ParseInLocation(time.DateOnly, c.Query("start"), service.Beijing)
		end, e2 := time.ParseInLocation(time.DateOnly, c.Query("end"), service.Beijing)
		if e1 != nil || e2 != nil || end.Before(start) || start.UnixMilli() <= 0 {
			return f, errors.New("请填写有效的起止日期")
		}
		f.Start = start.UnixMilli()
		f.End = end.AddDate(0, 0, 1).UnixMilli()
	}
	return f, nil
}
