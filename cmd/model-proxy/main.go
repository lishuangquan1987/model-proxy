// Command model-proxy 启动数据面 HTTP 网关（Gin 服务、鉴权、最小管理 API）的 headless 入口。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/gateway"
	"github.com/lishuangquan/model-proxy/internal/providers"
	"github.com/lishuangquan/model-proxy/internal/providers/workbuddy"
	"github.com/lishuangquan/model-proxy/internal/server"
	"github.com/lishuangquan/model-proxy/internal/usage"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		slog.Error("model-proxy failed", "err", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("model-proxy", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "data directory (default: $MODEL_PROXY_DATA_DIR or ~/.local-model-proxy)")
	host := fs.String("host", "", "listen host override")
	port := fs.Int("port", 0, "listen port override")
	headless := fs.Bool("headless", false, "run HTTP gateway without desktop window")
	showVersion := fs.Bool("version", false, "print version and exit")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *showVersion {
		_, err := fmt.Fprintln(stdout, "model-proxy "+server.Version)
		return err
	}

	dataDirPath := *dataDir
	if dataDirPath == "" {
		dataDirPath = os.Getenv("MODEL_PROXY_DATA_DIR")
	}
	if dataDirPath == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("resolve home directory: %w", err)
		}
		dataDirPath = filepath.Join(home, ".local-model-proxy")
	}
	if err := os.MkdirAll(dataDirPath, 0700); err != nil {
		return fmt.Errorf("create data directory %s: %w", dataDirPath, err)
	}

	cfg, err := gateway.LoadConfig(dataDirPath)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	cfgNow := cfg.Get()
	overrideHost, overridePort := "", 0
	if *host != "" {
		overrideHost = server.NormalizeHost(*host)
	}
	if *port != 0 {
		if *port < 1 || *port > 65535 {
			return fmt.Errorf("invalid port %d", *port)
		}
		overridePort = *port
	}
	listenHost, listenPort := cfgNow.Server.Host, cfgNow.Server.Port
	if overrideHost != "" {
		listenHost = overrideHost
	}
	if overridePort != 0 {
		listenPort = overridePort
	}
	// 先按最终值校验并 bind；只有 bind 成功后才把 CLI 覆盖持久化。否则端口被占用等
	// 启动失败会把 config.json 改成后续启动同样失败的地址。
	if !server.IsLoopback(listenHost) && cfgNow.Server.APIKey == "" {
		return errors.New("non-loopback host requires server.apiKey")
	}
	addr := net.JoinHostPort(server.NormalizeHost(listenHost), strconv.Itoa(listenPort))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	defer ln.Close()
	if overrideHost != "" || overridePort != 0 {
		// CLI 覆盖走原子写与统一校验；Update 失败时关闭 listener 并保留磁盘旧配置。
		if err := cfg.Update(func(c *gateway.Config) error {
			if overrideHost != "" {
				c.Server.Host = overrideHost
			}
			if overridePort != 0 {
				c.Server.Port = overridePort
			}
			if !server.IsLoopback(c.Server.Host) && c.Server.APIKey == "" {
				return &core.Error{Code: core.CodeInvalidRequest, Message: "non-loopback host requires server.apiKey"}
			}
			return nil
		}); err != nil {
			return fmt.Errorf("apply listen override: %w", err)
		}
		cfgNow = cfg.Get()
	}

	store, err := usage.Open(dataDirPath, cfgNow.Usage.RetentionDays)
	if err != nil {
		return fmt.Errorf("open usage store: %w", err)
	}

	client := &http.Client{Transport: &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		ResponseHeaderTimeout: 60 * time.Second,
	}}
	plugins := []providers.Plugin{{Kind: workbuddy.Kind, New: workbuddy.New}}
	providerIDs := make([]string, 0, len(plugins))
	prov := make(map[string]core.Provider, len(plugins))
	for _, plugin := range plugins {
		id := plugin.Kind.ID
		providerIDs = append(providerIDs, id)
		if plugin.New == nil {
			continue
		}
		p, err := plugin.New(providers.Deps{
			Logger:     slog.Default(),
			HTTPClient: client,
			DataDir:    filepath.Join(dataDirPath, "providers", id),
		}, providerConfigWithoutEnabled(cfgNow.Providers[id]))
		if err != nil {
			slog.Warn("provider unavailable", "provider", id, "err", err)
			continue
		}
		prov[id] = p
	}

	svc := gateway.NewService(cfg, store, prov)
	router := server.NewRouter(cfg, store, svc, providerIDs)
	srv := &http.Server{
		Addr:    addr,
		Handler: router,
		// 不设置 WriteTimeout：数据面 SSE 长连接会被写超时误杀。
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errCh := make(chan error, 1)
	go func() {
		slog.Info("gateway listening", "addr", addr, "headless", *headless, "dataDir", dataDirPath)
		errCh <- srv.Serve(ln)
	}()

	select {
	case err := <-errCh:
		closeProviders(prov)
		if err == nil || errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("http server: %w", err)
	case <-ctx.Done():
	}

	// 关闭宽限读当前配置：PUT /api/config 更新 shutdownGraceMs 后无需重启即可生效。
	graceMs := cfg.Get().Server.ShutdownGraceMs
	if graceMs <= 0 {
		graceMs = 10000
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Duration(graceMs)*time.Millisecond)
	defer cancel()
	shutdownErr := srv.Shutdown(shutdownCtx)
	listenErr := <-errCh
	closeProviders(prov)
	if listenErr != nil && !errors.Is(listenErr, http.ErrServerClosed) {
		return fmt.Errorf("http server: %w", listenErr)
	}
	if shutdownErr != nil {
		return fmt.Errorf("graceful shutdown: %w", shutdownErr)
	}
	return nil
}

// providerConfigWithoutEnabled 按 interfaces.md §6 的约定，只把去掉 enabled 后的 provider 配置块交给插件。
func providerConfigWithoutEnabled(raw json.RawMessage) json.RawMessage {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return raw
	}
	delete(fields, "enabled")
	out, err := json.Marshal(fields)
	if err != nil {
		return raw
	}
	return out
}

func closeProviders(prov map[string]core.Provider) {
	for id, p := range prov {
		if err := p.Close(); err != nil {
			slog.Warn("close provider", "provider", id, "err", err)
		}
	}
}
