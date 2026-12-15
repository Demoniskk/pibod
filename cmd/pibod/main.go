// Command pibod serves the PiBod NAS dashboard. `pibod passwd` sets the admin password.
package main

import (
	"bufio"
	"context"
	"encoding/json"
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
	"pibod/internal/backup"
	"pibod/internal/compose"
	"pibod/internal/config"
	"pibod/internal/disks"
	"pibod/internal/docker"
	"pibod/internal/files"
	"pibod/internal/smb"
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
		err = helper(*cfgPath, flag.Args()[1:])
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
	data := cfg.DataRoot()
	runner := &backup.Runner{
		DataRoots:   cfg.DataRoots,
		DockerRoot:  filepath.Join(data, "docker"),
		DumpDir:     filepath.Join(data, "pibod", "dumps"),
		CacheDir:    filepath.Join(data, "pibod", "restic-cache"),
		RestoreDir:  filepath.Join(data, "restore"),
		HistoryFile: filepath.Join(data, "pibod", "backup-history.json"),
		Restic:      "/usr/bin/restic",
	}
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           api.New(api.NewAuth(hash), api.Deps{Static: static, Docker: dk, Stacks: &compose.Stacks{Dir: filepath.Join(data, "stacks"), DockerConfig: filepath.Join(data, "pibod", "docker-config")}, Files: &files.FS{Roots: cfg.DataRoots}, CfgPath: cfgPath, Runner: runner, SystemDir: filepath.Join(data, "backups", "system")}),
		ReadHeaderTimeout: 10 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	runner.Start(ctx)
	go runner.Schedule(ctx, func() []config.BackupJob {
		if c, err := config.Load(cfgPath); err == nil {
			return c.BackupJobs
		}
		return nil
	}, api.SystemBackup)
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
	hash, err := argon2id.CreateHash(pw, api.HashParams)
	if err != nil {
		return err
	}
	if _, err := config.Update(cfgPath, func(c *config.Config) error { c.PasswordHash = hash; return nil }); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "password set (hash took %s)\n", time.Since(start).Round(time.Millisecond))
	return nil
}

// helper is the root side of privileged operations, reached only via sudo and
// /usr/local/lib/pibod/pibod-helper. It reads the root-owned config itself.
func helper(cfgPath string, args []string) error {
	if os.Geteuid() != 0 {
		return errors.New("helper must run as root")
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	if len(args) > 0 && strings.HasPrefix(args[0], "smb-") {
		return smb.RunHelper(cfg.DataRoots, args, os.Stdin)
	}
	if len(args) > 0 && strings.HasPrefix(args[0], "system-") {
		uuids := map[string]string{}
		if devs, err := disks.List(context.Background()); err == nil {
			var walk func([]disks.Device)
			walk = func(ds []disks.Device) {
				for _, d := range ds {
					if d.UUID != "" {
						uuids[d.UUID] = d.Mountpoint
					}
					walk(d.Children)
				}
			}
			walk(devs)
		}
		data := cfg.DataRoot()
		if err := backup.RunHelper(backup.Paths{SystemDir: filepath.Join(data, "backups", "system"), StacksDir: filepath.Join(data, "stacks")}, api.Version, uuids, args); err != nil {
			return err
		}
		if args[0] == "system-restore" {
			// On a fresh SD card the Linux side of SMB users is missing; passdb.tdb already has their passwords.
			if restored, err := config.Load(cfgPath); err == nil {
				for _, u := range restored.SMB.Users {
					if err := smb.RunHelper(restored.DataRoots, []string{"smb-useradd", u.Name}, nil); err != nil {
						fmt.Println("could not recreate SMB user", u.Name+":", err)
					}
				}
			}
		}
		return nil
	}
	if len(args) == 2 && args[0] == "container-ports" {
		ports, err := docker.HostPorts(args[1])
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(ports)
	}
	return disks.RunHelper(args)
}
