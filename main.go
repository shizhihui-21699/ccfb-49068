package main

import (
	"context"
	"embed"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

//go:embed web
var webEmbed embed.FS

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func main() {
	addr := envOr("BEDQUEUE_ADDR", "127.0.0.1:8080")
	dataPath := envOr("BEDQUEUE_DATA", filepath.Join("data", "bedqueue.json"))

	store, err := OpenStore(dataPath)
	if err != nil {
		log.Fatalf("初始化存储失败: %v", err)
	}

	mux := NewRouter(store)

	srv := &http.Server{
		Addr:              addr,
		Handler:           withLogging(mux),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Printf("==============================================")
		log.Printf("  公办养老院床位轮候工具已启动")
		log.Printf("  页面地址: http://%s/", addr)
		log.Printf("  数据文件: %s", dataPath)
		log.Printf("  测试: go test ./...")
		log.Printf("==============================================")
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("HTTP 服务失败: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop
	log.Printf("收到退出信号，正在关闭服务…")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Printf("优雅关闭失败: %v", err)
	}
}
