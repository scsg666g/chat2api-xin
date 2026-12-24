package handler

import (
	"errors"
	"net/http"

	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

func RegisterA6(admin *gin.RouterGroup, s *service.A6Service) {
	group := admin.Group("/a6", func(c *gin.Context) { c.Header("Cache-Control", "no-store") })
	group.GET("", func(c *gin.Context) {
		data, err := s.Status()
		writeResult(c, data, err)
	})
	group.POST("/channels", func(c *gin.Context) {
		var input struct {
			Key string `json:"key"`
		}
		if c.ShouldBindJSON(&input) != nil {
			writeError(c, http.StatusBadRequest, errors.New("密钥请求格式不正确"))
			return
		}
		items, err := s.Channels(c.Request.Context(), input.Key)
		if err != nil {
			writeError(c, http.StatusBadRequest, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"items": items})
	})
	group.PUT("", func(c *gin.Context) {
		var input service.A6Update
		if c.ShouldBindJSON(&input) != nil {
			writeError(c, http.StatusBadRequest, errors.New("请检查 A6 参数格式，阈值和间隔须为整数"))
			return
		}
		data, err := s.Update(c.Request.Context(), input)
		if err != nil {
			writeError(c, http.StatusBadRequest, err)
			return
		}
		c.JSON(http.StatusOK, data)
	})
}
