package main

import (
	"context"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/asancheza/gitlane/internal/gitlane"
	"github.com/asancheza/gitlane/web"
)

func main() {
	if err := run(); err != nil {
		slog.Error("gitlane stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	listen := flag.String("listen", "127.0.0.1:8080", "HTTP listen address; use TLS at the ingress for remote access")
	configPath := flag.String("config", "config/projects.json", "Operator-owned project configuration")
	data := flag.String("data", "data", "Persistent run history directory")
	tokenFile := flag.String("token-file", "", "File containing at least 32 characters; alternatively GITLANE_TOKEN")
	allowDeploy := flag.Bool("allow-deploy", false, "Permit explicitly confirmed deployment and configured autoSync")
	demo := flag.Bool("demo", false, "Serve the offline console without Git or Kubernetes")
	flag.Parse()
	assets, err := fs.Sub(web.Assets, ".")
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var handler http.Handler
	var engine *gitlane.Engine
	if *demo {
		host, _, err := net.SplitHostPort(*listen)
		if err != nil || (host != "127.0.0.1" && host != "::1" && host != "localhost") {
			return fmt.Errorf("demo must listen on loopback")
		}
		files := http.FileServer(http.FS(assets))
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/" && r.URL.Query().Get("demo") != "1" {
				http.Redirect(w, r, "/?demo=1", http.StatusTemporaryRedirect)
				return
			}
			files.ServeHTTP(w, r)
		})
	} else {
		token := strings.TrimSpace(os.Getenv("GITLANE_TOKEN"))
		if *tokenFile != "" {
			content, err := os.ReadFile(*tokenFile)
			if err != nil {
				return err
			}
			token = strings.TrimSpace(string(content))
		}
		if token != "" && (len(token) < 32 || strings.ContainsAny(token, " \t\r\n")) {
			return fmt.Errorf("provide an administrative token with at least 32 non-whitespace characters")
		}
		config, err := gitlane.LoadConfig(*configPath)
		if err != nil {
			return err
		}
		store, err := gitlane.OpenStore(*data)
		if err != nil {
			return err
		}
		defer store.Close()
		engine = &gitlane.Engine{Config: config, Store: store, Runner: gitlane.ExecRunner{}, AllowDeploy: *allowDeploy}
		handler, err = gitlane.Handler(ctx, engine, token, assets)
		if err != nil {
			return err
		}
		go engine.Poll(ctx)
	}
	server := &http.Server{Addr: *listen, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second}
	result := make(chan error, 1)
	go func() { result <- server.ListenAndServe() }()
	slog.Info("Gitlane listening", "address", *listen, "demo", *demo, "allowDeploy", !*demo && *allowDeploy)
	select {
	case err := <-result:
		stop()
		if engine != nil {
			engine.Wait()
		}
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := server.Shutdown(shutdown)
		if engine != nil {
			engine.Wait()
		}
		return err
	}
}
