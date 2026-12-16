// Command v2sub runs the subscription port-mapping service.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"v2sub/internal/config"
	"v2sub/internal/httpserver"
	"v2sub/internal/service"
	"v2sub/internal/v2ray"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(1)
	}
}

func run() error {
	configPath := flag.String("config", "config.yaml", "YAML 配置文件路径")
	checkOnly := flag.Bool("check", false, "仅校验配置与模板后退出")
	showVersion := flag.Bool("version", false, "打印版本后退出")
	flag.Parse()

	if *showVersion {
		fmt.Println("v2sub 1.0.0")
		return nil
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	if *checkOnly {
		if _, err := v2ray.LoadTemplate(cfg.V2Ray.TemplateFile); err != nil {
			return err
		}
		if _, err := v2ray.NewWriter(v2ray.WriteOptions{
			OutputDir:  cfg.OutputDir,
			Apply:      cfg.V2Ray.Apply,
			ReloadCmd:  cfg.V2Ray.ReloadCmd,
			RestartCmd: cfg.V2Ray.RestartCmd,
		}); err != nil {
			return err
		}
		fmt.Println("配置与模板校验通过")
		return nil
	}

	if cfg.Token == "" {
		log.Warn("未配置访问令牌 token：订阅与 API 端点不做鉴权，请勿暴露到不可信网络")
	}
	svc, err := service.New(cfg, log)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go svc.Run(ctx)

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           httpserver.New(svc, log).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	errCh := make(chan error, 1)
	go func() {
		log.Info("v2sub 已启动", "listen", cfg.Listen, "refresh_interval", cfg.RefreshInterval.Duration.String(),
			"subscriptions", len(cfg.Subscriptions), "mode", cfg.V2Ray.Mode)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		log.Info("收到退出信号，正在关闭")
	case err := <-errCh:
		return fmt.Errorf("HTTP 服务异常退出: %w", err)
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	return nil
}
