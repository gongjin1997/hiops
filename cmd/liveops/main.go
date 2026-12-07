package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "github.com/lib/pq"
	"liveops/internal/downloadstage"
	"liveops/internal/legacyconfigcenter"
	"liveops/internal/platform"
	"liveops/internal/webui"
)

func main() {
	log.SetOutput(platform.NewSensitiveLogWriter(os.Stderr, platform.ParseSensitiveLogWords(os.Getenv("LIVEOPS_SENSITIVE_WORDS"))))
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return errors.New("请设置 DATABASE_URL")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(24)
	db.SetMaxIdleConns(6)
	db.SetConnMaxLifetime(30 * time.Minute)
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "import-delivery", "import-cmdb-log", "import-appdeploy-history":
			return runImport(ctx, db, os.Args[1], os.Args[2:], os.Stdout)
		}
	}
	addr := os.Getenv("LIVEOPS_LISTEN")
	if addr == "" {
		addr = "127.0.0.1:17880"
	}
	mode := "serve"
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}
	if mode != "serve" && mode != "api" && mode != "worker" {
		return errors.New("用法 liveops [serve|api|worker]")
	}
	if os.Getenv("LIVEOPS_DOWNLOAD_STAGE") != "" && os.Getenv("TMPDIR") == "" {
		// Multipart forms and workbook decoders use os.TempDir internally.
		// Keep their working files on this instance's disk, under a process
		// lock so a restart can reclaim the abandoned directory.
		dir, release, err := downloadstage.New()
		if err != nil {
			return err
		}
		defer release()
		if err := os.Setenv("TMPDIR", dir); err != nil {
			return err
		}
		defer os.Unsetenv("TMPDIR")
	}
	startCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	options, runtimeClient, err := configuredPlatform(db, dsn)
	if err != nil {
		return err
	}
	app, err := platform.New(startCtx, db, options)
	if err != nil {
		return err
	}
	defer app.Close()
	if mode == "worker" {
		stopWorkers := startServiceWorkers(ctx, mode, app, runtimeClient)
		defer stopWorkers()
		<-ctx.Done()
		return nil
	}
	server := &http.Server{Addr: addr, Handler: app.Handler(webui.Handler()), ReadHeaderTimeout: 8 * time.Second, ReadTimeout: 2 * time.Minute, WriteTimeout: 2 * time.Minute, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 32 << 10}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	if err = app.RecordRunningInstallation(startCtx); err != nil {
		return fmt.Errorf("登记发行信息: %w", err)
	}
	listeners := []net.Listener{listener}
	if ip := os.Getenv("LIVEOPS_LAN_IP"); ip != "" {
		_, port, err := net.SplitHostPort(listener.Addr().String())
		if err != nil {
			return err
		}
		lan, err := listenLAN(ip, port)
		if err != nil {
			log.Printf("局域网监听未启动：%v；主入口仍监听 %s", err, listener.Addr())
		} else {
			defer lan.Close()
			listeners = append(listeners, lan)
		}
	}
	// Claim work only after the API can bind and record the running installation.
	stopWorkers := startServiceWorkers(ctx, mode, app, runtimeClient)
	defer stopWorkers()
	stopped := make(chan error, len(listeners))
	for _, l := range listeners {
		log.Printf("LiveOps %s listening on %s", strings.ToUpper(mode), l.Addr())
		go func() { stopped <- server.Serve(l) }()
	}
	select {
	case <-ctx.Done():
	case err = <-stopped:
		if !errors.Is(err, http.ErrServerClosed) {
			server.Close()
			return fmt.Errorf("http: %w", err)
		}
	}
	shut, cancelShutdown := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancelShutdown()
	if err := server.Shutdown(shut); err != nil {
		_ = server.Close()
		return err
	}
	return nil
}

// Stop every loop before releasing its database and temporary files.
func startServiceWorkers(parent context.Context, mode string, app *platform.Server, client *legacyconfigcenter.RuntimeClient) func() {
	ctx, cancel := context.WithCancel(parent)
	var workers sync.WaitGroup
	workers.Go(func() { downloadstage.Run(ctx) })
	if mode != "api" {
		workers.Go(func() { app.RunSchedulers(ctx) })
		if client != nil {
			workers.Go(func() { client.Run(ctx) })
		}
	}
	return func() { cancel(); workers.Wait() }
}
