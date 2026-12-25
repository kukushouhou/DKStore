// DKStore：家庭 Docker 应用更新中心。
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/kukushouhou/DKStore/internal/api"
	"github.com/kukushouhou/DKStore/internal/auth"
	"github.com/kukushouhou/DKStore/internal/checker"
	"github.com/kukushouhou/DKStore/internal/config"
	"github.com/kukushouhou/DKStore/internal/host"
	"github.com/kukushouhou/DKStore/internal/hostauth"
	"github.com/kukushouhou/DKStore/internal/ignore"
	"github.com/kukushouhou/DKStore/internal/inventory"
	"github.com/kukushouhou/DKStore/internal/notify"
	"github.com/kukushouhou/DKStore/internal/platform"
	"github.com/kukushouhou/DKStore/internal/registry"
	"github.com/kukushouhou/DKStore/internal/secret"
	"github.com/kukushouhou/DKStore/internal/selfupdate"
	"github.com/kukushouhou/DKStore/internal/store"
	"github.com/kukushouhou/DKStore/internal/updater"
	"github.com/kukushouhou/DKStore/internal/version"
	"github.com/kukushouhou/DKStore/web"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "dkstore:", err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) >= 2 {
		switch os.Args[1] {
		case "--rpcd", "-rpcd":
			return runRPCD(os.Args[2:])
		case "--print-version", "--version", "-version", "-v":
			fmt.Println(version.Version)
			return nil
		}
	}
	cfg, err := config.Load(os.Args[1:])
	if err != nil {
		return err
	}
	platform.SetLocalSelfDataDir(cfg.DataDir)
	log := newLogger(cfg.LogLevel)
	selfupdate.MaybeBootstrap(cfg.DataDir, log)
	log.Info("DKStore 启动", "version", version.Version, "commit", version.Commit, "data", cfg.DataDir)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, cfg.DataDir)
	if err != nil {
		return err
	}
	defer st.Close()

	box, err := secret.LoadOrCreate(cfg.DataDir)
	if err != nil {
		return err
	}

	authSvc := auth.New(st, nil) // nil：按运行环境自动判定安装方式并构建宿主登录态核验器
	hostReg := host.NewRegistry(st, box)
	defer hostReg.Close()
	_ = hostReg.EnsureLocalHost(ctx)
	hostReg.EnableBackgroundCollector(ctx)

	invSvc := inventory.New(st, hostReg)
	regCli := registry.New(st, box)
	ignSvc := ignore.New(st)
	ntfSvc := notify.New(st)
	ntfSvc.SetCipher(box)
	ntfSvc.EnsureMigrated(ctx)
	chkSvc := checker.New(log, st, hostReg, invSvc, regCli, ignSvc, ntfSvc)
	upSvc := updater.New(log, st, hostReg, invSvc, regCli)
	invSvc.SetBusyChecker(upSvc.HasActiveJobsForHost)
	upSvc.SetCipher(box)
	upSvc.EnsureMigrated(ctx)
	if repairedKeys := upSvc.RepairedServiceKeys(); len(repairedKeys) > 0 {
		chkSvc.ReevaluateLocalServices(ctx, repairedKeys)
	}
	reloadCh := make(chan string, 1)
	selfUpdSvc := selfupdate.New(log, st, cfg.DataDir, func(execTarget string) {
		select {
		case reloadCh <- execTarget:
		default:
		}
	})
	selfUpdSvc.SetAutoUpdateDeps(ntfSvc, func() bool {
		return upSvc.HasActiveJobs() || chkSvc.CurrentProgress().Running
	})

	chkSvc.StartScheduler(ctx)
	selfUpdSvc.StartScheduler(ctx)
	// 启动时若从未检查过且存在主机，自动后台触发一次初始检查
	go func() {
		time.Sleep(1 * time.Second)
		hosts, _ := hostReg.List(ctx)
		if len(hosts) > 0 {
			var count int
			if err := st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM check_run`).Scan(&count); err == nil && count == 0 {
				chkSvc.Trigger("startup", "", false)
			}
		}
	}()

	assets, ok := web.Assets()
	if cfg.DevMode || !ok {
		assets = nil
		log.Warn("未使用内嵌前端（开发模式或前端未构建）")
	}

	handler := api.New(api.Deps{
		Log:        log,
		Store:      st,
		Auth:       authSvc,
		Hosts:      hostReg,
		Reg:        regCli,
		Ignore:     ignSvc,
		Notify:     ntfSvc,
		Checker:    chkSvc,
		Updater:    upSvc,
		SelfUpdate: selfUpdSvc,
		Assets:     assets,
	}).Handler()

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(_ net.Listener) context.Context { return ctx },
	}

	var unixSrv *http.Server
	if cfg.UnixSocket != "" {
		_ = os.Remove(cfg.UnixSocket)
		if err := os.MkdirAll(filepath.Dir(cfg.UnixSocket), 0o755); err != nil {
			return fmt.Errorf("创建 Unix Socket 目录失败: %w", err)
		}
		unixLn, err := net.Listen("unix", cfg.UnixSocket)
		if err != nil {
			return fmt.Errorf("监听 Unix Socket (%s) 失败: %w", cfg.UnixSocket, err)
		}
		installMode := hostauth.DetectInstallMode(hostauth.OSFS())
		sockPerm := os.FileMode(0o666)
		if installMode == hostauth.ModeOpenWrt {
			sockPerm = 0o600
		}
		_ = os.Chmod(cfg.UnixSocket, sockPerm)
		unixSrv = &http.Server{
			Handler:           handler,
			ReadHeaderTimeout: 10 * time.Second,
			BaseContext:       func(_ net.Listener) context.Context { return ctx },
			ConnContext: func(c context.Context, conn net.Conn) context.Context {
				if trusted, isRoot := hostauth.VerifyUnixGatewayPeer(conn); trusted {
					// 仅 OpenWrt 本机 rpcd 通道授予 root 网关票据签发身份，避免 fnOS 桌面网关以 UID 0 转发浏览器流量时绕过 X-Trim-Isadmin
					return hostauth.WithTrustedGatewayPeer(c, isRoot && installMode == hostauth.ModeOpenWrt)
				}
				return c
			},
		}
		go func() {
			log.Info("Unix Socket 网关监听", "socket", cfg.UnixSocket)
			if err := unixSrv.Serve(unixLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("Unix Socket 服务异常退出", "err", err)
			}
		}()
	}

	errCh := make(chan error, 1)
	if cfg.Listen != "" {
		go func() {
			log.Info("HTTP 服务监听", "addr", cfg.Listen)
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				// 仅飞牛 fnOS 桌面网关完整通过 Unix Socket 转发前后端流量时允许降级；OpenWrt LuCI 等直接跳转到 TCP 端口的模式必须报错退出。
				if unixSrv != nil && hostauth.DetectInstallMode(hostauth.OSFS()) == hostauth.ModeFnOS {
					log.Warn("辅助 TCP 端口监听不可用，继续通过 Unix Socket 网关提供服务", "addr", cfg.Listen, "err", err)
					return
				}
				errCh <- err
				close(errCh)
			}
		}()
	}

	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
		selfupdate.MarkBootHealthy(cfg.DataDir)
		wCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		invSvc.ReconcileAllHosts(wCtx)
		_, _ = hostReg.ListRuntimeContainers(wCtx, "", false)
	}()

	var (
		reloadBin string
		listenErr error
	)
	select {
	case err, ok := <-errCh:
		if ok && err != nil {
			listenErr = err
		}
	case reloadBin = <-reloadCh:
		log.Info("收到自更新热切换信号，正在优雅释放端口与数据库后切换新版本…", "target", reloadBin)
	case <-ctx.Done():
	}

	log.Info("正在停止…")
	stop()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var (
		srvErr error
		sdWg   sync.WaitGroup
	)
	if unixSrv != nil {
		sdWg.Add(1)
		go func() {
			defer sdWg.Done()
			_ = unixSrv.Shutdown(shutdownCtx)
			_ = os.Remove(cfg.UnixSocket)
		}()
	}
	if cfg.Listen != "" && listenErr == nil {
		sdWg.Add(1)
		go func() {
			defer sdWg.Done()
			srvErr = srv.Shutdown(shutdownCtx)
		}()
	}
	sdWg.Wait()
	if listenErr != nil {
		return listenErr
	}
	if reloadBin != "" {
		hostReg.Close()
		_ = st.Close()
		if err := selfupdate.ExecReload(reloadBin, cfg.DataDir); err != nil {
			return fmt.Errorf("切换新版进程失败: %w", err)
		}
		return nil
	}
	return srvErr
}

func newLogger(level string) *slog.Logger {
	var lv slog.Level
	switch level {
	case "debug":
		lv = slog.LevelDebug
	case "warn":
		lv = slog.LevelWarn
	case "error":
		lv = slog.LevelError
	default:
		lv = slog.LevelInfo
	}
	return slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: lv}))
}
