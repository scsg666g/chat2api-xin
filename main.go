package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/handler"
	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	cfg, err := config.Load("config.yaml")
	if err != nil {
		log.Fatal(err)
	}
	repo, err := repository.Open(cfg.DatabaseURL)
	if err != nil {
		log.Fatal(err)
	}
	defer repo.Close()
	proxyService := service.NewProxyService(cfg)
	accountService := service.NewAccountService(repo, proxyService)
	imageService := service.NewImageService(repo, cfg)
	uploadService := service.NewUploadService(cfg)
	logService := service.NewLogService(repo)
	conversationService := service.NewConversationService(repo)
	catalogService := service.NewCatalogService(accountService, proxyService, cfg)
	aiService := service.NewAIService(accountService, catalogService, imageService, logService, proxyService, cfg)
	audioService := service.NewAudioService(accountService, logService, proxyService, cfg)
	authService := service.NewAuthService(repo, cfg.APIKey)
	requestLimiter := service.NewRequestLimiter(cfg)
	stopMonitor, err := requestLimiter.StartMonitor(repo)
	if err != nil {
		log.Fatal(err)
	}
	defer stopMonitor()
	taskService := service.NewTaskService(repo, aiService, cfg, requestLimiter)
	authHandler := handler.NewAuthHandler(authService, cfg.Version)
	systemHandler := handler.NewSystemHandler(cfg, proxyService, requestLimiter)
	engine := gin.New()
	engine.Use(gin.Recovery(), handler.CORS, handler.LimitBody(cfg), handler.Compress())
	authHandler.RegisterLogin(engine)
	systemHandler.RegisterVersion(engine)
	imageHandler := handler.NewImageHandler(imageService)
	imageHandler.RegisterPublic(engine)
	taskHandler := handler.NewTaskHandler(taskService, uploadService, imageService, cfg)
	identity := handler.Identity(authService)
	api := engine.Group("/api", identity)
	handler.NewConversationHandler(conversationService).RegisterRoutes(api)
	handler.NewUploadHandler(uploadService).RegisterRoutes(api)
	taskHandler.RegisterRoutes(api)
	admin := engine.Group("/api", identity, handler.Admin)
	handler.NewAccountHandler(accountService).RegisterRoutes(admin)
	authHandler.RegisterRoutes(admin)
	systemHandler.RegisterRoutes(admin)
	handler.NewOAuthHandler(service.NewOAuthService(proxyService), accountService).RegisterRoutes(admin)
	handler.NewSourceHandler(service.NewSourceService(repo, accountService, proxyService)).RegisterRoutes(admin)
	imageHandler.RegisterRoutes(admin)
	handler.NewLogHandler(logService, requestLimiter).RegisterRoutes(admin)
	handler.RegisterMonitor(admin, requestLimiter, repo)
	overview := service.NewOverviewService(repo, cfg)
	handler.NewOverviewHandler(overview).RegisterRoutes(admin)
	a6 := service.NewA6Service("data/a6-merchant.json", overview)
	handler.RegisterA6(admin, a6)
	v1 := engine.Group("/v1", identity)
	handler.NewCatalogHandler(catalogService, cfg).RegisterRoutes(v1)
	inference := v1.Group("", handler.LimitInferenceRequests(requestLimiter))
	handler.NewAIHandler(aiService, logService, uploadService, imageService, cfg).RegisterRoutes(inference)
	handler.NewAudioHandler(audioService, logService).RegisterRoutes(inference)
	engine.NoRoute(handler.Static("web"))
	if err := repo.InterruptRunningLogs(ctx, time.Now()); err != nil {
		log.Fatal(err)
	}
	repo.FailRunningTasks(context.Background(), time.Now().UTC())
	repo.ResetAccountImageInflight(context.Background())
	if err := repo.RecoverLegacyLimitedAccounts(context.Background()); err != nil {
		log.Printf("恢复历史限流账号失败: %v", err)
	}

	scheduler := service.NewScheduler(accountService, imageService, uploadService, taskService, logService, cfg)
	scheduler.Run(ctx)
	stopA6 := a6.Start(ctx)
	defer stopA6()
	server := &http.Server{Addr: net.JoinHostPort(cfg.Bind, cfg.Port), Handler: engine, ReadHeaderTimeout: 10 * time.Second}
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			log.Printf("HTTP shutdown: %v", err)
		}
	}()
	if err = server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	<-shutdownDone
}
