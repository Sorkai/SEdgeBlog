package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/config"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"golang.org/x/sys/unix"
)

type stringListFlag []string

func (s *stringListFlag) String() string {
	return strings.Join(*s, ",")
}

func (s *stringListFlag) Set(value string) error {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return errors.New("remove factor cannot be empty")
	}
	*s = append(*s, trimmed)
	return nil
}

func recoverAccountCommand(args []string, stdout io.Writer) error {
	c, err := config.Load()
	if err != nil {
		return err
	}
	flags := flag.NewFlagSet("recover-account", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dbPath := flags.String("db", c.Database, "SQLite database")
	owner := flags.String("owner", "", "effective owner username")
	account := flags.String("account", "", "target account username (defaults to --owner)")
	localAccess := flags.Bool("local-owner-access", false, "confirm local server owner access")
	confirmRestore := flags.Bool("confirm-restore", false, "confirm post-restore login check and unlock login")
	rotateEncryption := flags.Bool("rotate-encryption", false, "re-encrypt stored TOTP secrets under the active keyring key")
	var removes stringListFlag
	flags.Var(&removes, "remove", "authentication factor to remove: totp, passkeys or recovery-codes")
	if err = flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	if !*localAccess {
		return errors.New("recover-account requires --local-owner-access")
	}
	if strings.TrimSpace(*owner) == "" {
		return errors.New("recover-account requires --owner")
	}
	if !*confirmRestore && !*rotateEncryption && len(removes) == 0 {
		return errors.New("recover-account requires at least one of --confirm-restore, --remove or --rotate-encryption")
	}
	if err = c.SetPaths(*dbPath, ""); err != nil {
		return err
	}
	absolute, err := filepath.Abs(*dbPath)
	if err != nil {
		return err
	}
	info, err := os.Lstat(absolute)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("database file must already exist and be a regular file")
	}
	lock, err := instanceLock(absolute + ".core.lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	defer func() { _ = unix.Flock(int(lock.Fd()), unix.LOCK_UN) }()

	db, err := database.Open(absolute, database.Options{
		ReadConnections: c.Resources.Database.ReadConnections,
		CacheKiB:        int(c.Resources.Database.CachePerConnection) / 1024,
		BusyTimeout:     time.Duration(c.Resources.Database.BusyTimeout),
	})
	if err != nil {
		return fmt.Errorf("cannot open database: %w", err)
	}
	defer db.Close()

	sec, err := security.Register(http.NewServeMux(), db, c.HTTP.Security)
	if err != nil {
		return err
	}
	ctx := context.Background()
	out := map[string]any{"owner": *owner}
	if *rotateEncryption {
		rotated, err := sec.RotateEncryptionForOwner(ctx, *owner)
		if err != nil {
			return err
		}
		out["rotatedFactors"] = rotated
	}
	if *confirmRestore || len(removes) > 0 {
		recovered, err := sec.RecoverAccount(ctx, *owner, *account, removes, *confirmRestore)
		if err != nil {
			return err
		}
		for k, v := range recovered {
			out[k] = v
		}
	}
	return json.NewEncoder(stdout).Encode(out)
}
