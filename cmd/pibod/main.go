// Command pibod serves the PiBod NAS dashboard. `pibod passwd` sets the admin password.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/alexedwards/argon2id"
	"golang.org/x/term"

	"pibod/internal/api"
	"pibod/internal/compose"
	"pibod/internal/config"
	"pibod/internal/disks"
	"pibod/internal/docker"
	"pibod/internal/files"
	"pibod/web"
)

func main() {
	cfgPath := flag.String("config", config.DefaultPath, "config file")
	flag.Parse()
	var err error
	switch flag.Arg(0) {
	case "", "serve":
		err = serve(*cfgPath)
	case "passwd":
		err = passwd(*cfgPath)
	case "helper":
		// Root side of privileged operations, reached only via sudo + /usr/local/lib/pibod/pibod-helper.
		if os.Geteuid() != 0 {
			err = errors.New("helper must run as root")
		} else {
			err = disks.RunHelper(flag.Args()[1:])
		}
	case "version":
		fmt.Println(api.Version)
	default:
		err = fmt.Errorf("unknown command %q (use: serve, passwd, version)", flag.Arg(0))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "pibod:", err)
		os.Exit(1)
	}
}

func serve(cfgPath string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	// Re-read the hash on each login so `pibod passwd` takes effect without a restart.
	hash := func() string {
		if c, err := config.Load(cfgPath); err == nil {
			return c.PasswordHash
		}
		return cfg.PasswordHash
	}
	static, err := fs.Sub(web.Dist, "dist")
	if err != nil {
		return err
	}
	dk, err := docker.New()
	if err != nil {
		return err
	}
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           api.New(api.NewAuth(hash), api.Deps{Static: static, Docker: dk, Stacks: &compose.Stacks{Dir: filepath.Join(cfg.DataRoot(), "stacks"), DockerConfig: filepath.Join(cfg.DataRoot(), "pibod", "docker-config")}, Files: &files.FS{Roots: cfg.DataRoots}}),
		ReadHeaderTimeout: 10 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdownCtx)
	}()
	slog.Info("pibod listening", "addr", cfg.Listen, "version", api.Version)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func passwd(cfgPath string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	var pw string
	if fd := int(os.Stdin.Fd()); term.IsTerminal(fd) {
		fmt.Fprint(os.Stderr, "New admin password: ")
		a, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return err
		}
		fmt.Fprint(os.Stderr, "Repeat: ")
		b, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return err
		}
		if string(a) != string(b) {
			return errors.New("passwords do not match")
		}
		pw = string(a)
	} else {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && line == "" {
			return err
		}
		pw = strings.TrimRight(line, "\r\n")
	}
	if len(pw) < 8 {
		return errors.New("password must be at least 8 characters")
	}
	start := time.Now()
	cfg.PasswordHash, err = argon2id.CreateHash(pw, api.HashParams)
	if err != nil {
		return err
	}
	if err := cfg.Save(cfgPath); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "password set (hash took %s)\n", time.Since(start).Round(time.Millisecond))
	return nil
}
