package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"stratum/pkg/provider"
	"stratum/pkg/provider/registry"
	"stratum/pkg/provider/sqlite"
)

type restoreReport struct {
	Status      string `json:"status"`
	Target      string `json:"target"`
	Source      string `json:"source"`
	PagesCopied int    `json:"pages_copied"`
}

func runRestore(ctx context.Context, args []string, stdout, _ io.Writer) error {
	_, envObj, err := loadOptionalProjectEnv(args)
	if err != nil {
		return err
	}
	targetURL, dialect, err := resolveLiveTargetURL(args, envObj, "restore")
	if err != nil {
		return err
	}
	if !strings.EqualFold(dialect, "sqlite") {
		return fmt.Errorf("restore: restauração via Online Backup API (NewRestore) é suportada apenas para SQLite local (recebido dialeto %q)", dialect)
	}
	if isSQLiteMemoryURL(targetURL) {
		return fmt.Errorf("restore: não é possível restaurar sobre banco SQLite :memory:")
	}

	fromVals := flagValues(args, "--from", "-f")
	if len(fromVals) == 0 || strings.TrimSpace(fromVals[0]) == "" {
		return fmt.Errorf("restore: flag --from (-f) <caminho-do-backup> é obrigatória")
	}
	if len(fromVals) > 1 {
		return fmt.Errorf("restore: flag --from (-f) não pode ser repetida (%d valores informados)", len(fromVals))
	}
	fromPath := strings.TrimSpace(fromVals[0])
	if strings.Contains(strings.ToLower(fromPath), "atlas://") {
		return fmt.Errorf("%w: atlas:// URL scheme is not supported in local-only Stratum", provider.ErrOutOfScopeCloud)
	}
	if strings.HasPrefix(strings.ToLower(fromPath), "file://") {
		parsed, pErr := url.Parse(fromPath)
		if pErr != nil {
			return fmt.Errorf("restore: URI --from inválida %q: %w", fromPath, pErr)
		}
		p := parsed.Host + parsed.Path
		if strings.HasPrefix(strings.ToLower(fromPath), "file:///") {
			p = parsed.Path
		}
		if unesc, uErr := url.PathUnescape(p); uErr == nil {
			p = unesc
		}
		fromPath = p
	}

	format := strings.TrimSpace(flagValue(args, "--format", ""))
	if format != "" && !strings.EqualFold(format, "text") && !strings.EqualFold(format, "json") {
		return fmt.Errorf("formato não suportado em restore: %q (use text ou json)", format)
	}

	lockTimeout := defaultMigrateLockTimeout
	lt := strings.TrimSpace(flagValue(args, "--lock-timeout", ""))
	if lt != "" {
		d, err := time.ParseDuration(lt)
		if err != nil || d < 0 {
			return fmt.Errorf("restore: --lock-timeout inválido %q", lt)
		}
		lockTimeout = d
	}

	// Track whether target file existed before Open so we never leave an empty orphan DB on pre-restore failure.
	targetFile := extractSQLiteFilePath(targetURL)
	existedBefore := false
	if targetFile != "" {
		if _, sErr := os.Stat(targetFile); sErr == nil {
			existedBefore = true
		}
	}

	p, err := registry.OpenProvider("sqlite")
	if err != nil {
		return err
	}
	sess, err := p.Open(ctx, targetURL, provider.OpenOptions{
		LockTimeout: lockTimeout,
		BusyTimeout: openBusyTimeout(lt, lockTimeout),
	})
	if err != nil {
		return fmt.Errorf("restore: abrir banco de destino: %w", err)
	}
	restored := false
	defer func() {
		_ = sess.Close(context.WithoutCancel(ctx))
		if !restored && !existedBefore && targetFile != "" {
			_ = os.Remove(targetFile)
			_ = os.Remove(targetFile + "-wal")
			_ = os.Remove(targetFile + "-shm")
			_ = os.Remove(targetFile + "-journal")
		}
	}()

	unlock, err := sess.Locker().Acquire(ctx, "stratum_restore", lockTimeout)
	if err != nil {
		return fmt.Errorf("restore: adquirir lock exclusivo: %w", err)
	}
	defer func() { _ = unlock(context.WithoutCancel(ctx)) }()

	res, err := sqlite.RestoreOnlineBackup(ctx, sess, fromPath)
	if err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	restored = true

	if strings.EqualFold(format, "json") {
		b, err := json.MarshalIndent(restoreReport{
			Status:      "restored",
			Target:      res.TargetPath,
			Source:      res.SourcePath,
			PagesCopied: res.PagesCopied,
		}, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, string(b))
		return err
	}
	fmt.Fprintf(stdout, "Restored %s from %s (%d pages copied, integrity verified)\n", res.TargetPath, res.SourcePath, res.PagesCopied)
	return nil
}
