package cli

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"stratum/pkg/migdir"
	"stratum/pkg/provider"
)

type migrateSetReport struct {
	TargetVersion string   `json:"target_version"`
	Removed       []string `json:"removed,omitempty"`
	Recorded      []string `json:"recorded,omitempty"`
	Mode          string   `json:"mode"`
}

func runMigrateSet(ctx context.Context, args []string, rawVersion string, stdout, _ io.Writer) error {
	proj, envObj, err := loadOptionalProjectEnv(args)
	if err != nil {
		return err
	}

	targetURL, dialect, err := resolveLiveTargetURL(args, envObj, "migrate set")
	if err != nil {
		return err
	}

	hasExplicitDir := flagValue(args, "--dir", "") != "" || (envObj != nil && envObj.Migration.Dir != "") || fallbackMigrationDir() != ""
	revSchema := flagValue(args, "--revisions-schema", "")
	if revSchema == "" && envObj != nil {
		revSchema = envObj.Migration.RevisionsSchema
	}
	if err := validateRevisionsSchema(dialect, revSchema); err != nil {
		return fmt.Errorf("migrate set: %w", err)
	}
	format := strings.TrimSpace(flagValue(args, "--format", ""))
	if format != "" && !strings.EqualFold(format, "text") && !strings.EqualFold(format, "json") {
		return fmt.Errorf("migrate set: --format inválido %q (use text ou json)", format)
	}
	lockTimeout := defaultMigrateLockTimeout
	lt := strings.TrimSpace(flagValue(args, "--lock-timeout", ""))
	if lt != "" {
		d, err := time.ParseDuration(lt)
		if err != nil {
			return fmt.Errorf("migrate set: --lock-timeout inválido %q: %w", lt, err)
		}
		if d < 0 {
			return fmt.Errorf("migrate set: --lock-timeout inválido %q: deve ser >= 0", lt)
		}
		lockTimeout = d
	}

	p, err := openCLIProvider(dialect, false)
	if err != nil {
		return err
	}

	targetVersion := strings.TrimSpace(rawVersion)
	var files []*migdir.File
	fileHashes := make(map[string]string)
	if targetVersion != "" {
		if !hasExplicitDir {
			return fmt.Errorf("migrate set: flag --dir é obrigatória ao informar uma versão (%q)", targetVersion)
		}
		dirURI, dirFromConfig, err := resolveMigrationDirURI(args, envObj)
		if err != nil {
			return err
		}
		d, err := migdir.Open(dirURI)
		if err != nil {
			return fmt.Errorf("migrate set: abrir diretório: %w", err)
		}
		if dirFromConfig && !filepath.IsAbs(d.Path) && proj != nil && proj.BaseDir != "" {
			d.Path = filepath.Join(proj.BaseDir, d.Path)
		}
		if err := migdir.ValidateSum(d); err != nil {
			return fmt.Errorf("migrate set: integridade do diretório falhou: %w", err)
		}
		files, err = d.Files()
		if err != nil {
			return fmt.Errorf("migrate set: listar migrations: %w", err)
		}
		hf, herr := migdir.NewHashFile(files)
		if herr != nil {
			return fmt.Errorf("migrate set: calcular hashes do diretório: %w", herr)
		}
		for _, ent := range hf {
			fileHashes[ent.N] = ent.H
		}
		found := false
		for _, f := range files {
			if f.Version == targetVersion {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("migrate set: versão %q não encontrada no diretório %s", targetVersion, d.Path)
		}
	}

	sess, err := p.Open(ctx, targetURL, provider.OpenOptions{
		LockTimeout:     lockTimeout,
		BusyTimeout:     openBusyTimeout(lt, lockTimeout),
		RevisionsSchema: revSchema,
	})
	if err != nil {
		return fmt.Errorf("migrate set: abrir conexão: %w", err)
	}
	defer func() { _ = sess.Close(context.WithoutCancel(ctx)) }()

	unlock, err := sess.Locker().Acquire(ctx, defaultCLILockName, lockTimeout)
	if err != nil {
		return fmt.Errorf("migrate set: adquirir lock exclusivo: %w", err)
	}
	defer func() { _ = unlock(context.WithoutCancel(ctx)) }()

	rs := sess.RevisionStore()
	if err := rs.EnsureTable(ctx, nil); err != nil {
		return fmt.Errorf("migrate set: garantir tabela de revisões: %w", err)
	}

	tx, err := sess.Executor().BeginAtomic(ctx)
	if err != nil {
		return fmt.Errorf("migrate set: iniciar transação: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(context.WithoutCancel(ctx))
		}
	}()

	if err := rs.EnsureTable(ctx, tx); err != nil {
		return fmt.Errorf("migrate set: garantir tabela na transação: %w", err)
	}
	existing, err := rs.ListRevisionsTx(ctx, tx)
	if err != nil {
		return fmt.Errorf("migrate set: listar revisões: %w", err)
	}

	delByVersion := func(ver string) error {
		if strings.EqualFold(dialect, "postgres") {
			sc := resolvePGRevisionsSchemaFromURL(targetURL, revSchema)
			qsc, qerr := quotePGIdentStrict(sc)
			if qerr != nil {
				return fmt.Errorf("migrate set: --revisions-schema inválido: %w", qerr)
			}
			return tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s."atlas_schema_revisions" WHERE "version" = $1`, qsc), ver)
		}
		return tx.Exec(ctx, `DELETE FROM "atlas_schema_revisions" WHERE "version" = ?`, ver)
	}

	rep := migrateSetReport{TargetVersion: targetVersion}
	if targetVersion == "" {
		rep.Mode = "reset"
		for _, r := range existing {
			if err := delByVersion(r.Version); err != nil {
				return fmt.Errorf("migrate set: remover revisão %s: %w", r.Version, err)
			}
			rep.Removed = append(rep.Removed, r.Version)
		}
	} else {
		existingMap := make(map[string]provider.Revision, len(existing))
		keptCount := 0
		for _, r := range existing {
			if r.Version > targetVersion || r.Error != "" {
				if err := delByVersion(r.Version); err != nil {
					return fmt.Errorf("migrate set: remover revisão %s: %w", r.Version, err)
				}
				rep.Removed = append(rep.Removed, r.Version)
				continue
			}
			existingMap[r.Version] = r
			keptCount++
		}

		fileHashFor := func(f *migdir.File) string {
			return strings.TrimPrefix(fileHashes[f.Name], "h1:")
		}

		if keptCount == 0 {
			rep.Mode = "baseline"
			var targetFile *migdir.File
			for _, f := range files {
				if f.Version == targetVersion {
					targetFile = f
					break
				}
			}
			if err := rs.RecordApplied(ctx, tx, provider.Revision{
				Version:         targetFile.Version,
				Description:     targetFile.Desc,
				Type:            provider.RevisionTypeBaseline,
				Applied:         0,
				Total:           0,
				ExecutedAt:      time.Now().UTC(),
				Hash:            fileHashFor(targetFile),
				OperatorVersion: "stratum-" + Version,
			}); err != nil {
				return fmt.Errorf("migrate set: gravar baseline %s: %w", targetVersion, err)
			}
			rep.Recorded = append(rep.Recorded, targetFile.Version)
		} else {
			rep.Mode = "resolved"
			for _, f := range files {
				if f.Version > targetVersion {
					break
				}
				if _, already := existingMap[f.Version]; already {
					continue
				}
				if err := rs.RecordApplied(ctx, tx, provider.Revision{
					Version:         f.Version,
					Description:     f.Desc,
					Type:            provider.RevisionTypeResolved,
					Applied:         0,
					Total:           0,
					ExecutedAt:      time.Now().UTC(),
					Hash:            fileHashFor(f),
					OperatorVersion: "stratum-" + Version,
				}); err != nil {
					return fmt.Errorf("migrate set: gravar revisão resolvida %s: %w", f.Version, err)
				}
				rep.Recorded = append(rep.Recorded, f.Version)
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("migrate set: commit: %w", err)
	}
	committed = true

	if strings.EqualFold(format, "json") {
		return writeJSONOutput(stdout, rep)
	}
	if targetVersion == "" {
		fmt.Fprintf(stdout, "Cleared %d revision(s) from atlas_schema_revisions.\n", len(rep.Removed))
		return nil
	}
	fmt.Fprintf(stdout, "Set migration revision to %s (mode=%s, recorded=%d, removed=%d).\n",
		targetVersion, rep.Mode, len(rep.Recorded), len(rep.Removed))
	return nil
}

func quotePGIdentStrict(ident string) (string, error) {
	if strings.ContainsRune(ident, 0) {
		return "", fmt.Errorf("identificador contém NUL byte")
	}
	if strings.TrimSpace(ident) == "" {
		return "", fmt.Errorf("identificador vazio")
	}
	return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`, nil
}

func resolvePGRevisionsSchemaFromURL(dsn, explicit string) string {
	if strings.TrimSpace(explicit) != "" {
		return strings.TrimSpace(explicit)
	}
	if u, err := url.Parse(dsn); err == nil {
		if sp := strings.TrimSpace(u.Query().Get("search_path")); sp != "" {
			for _, part := range strings.Split(sp, ",") {
				p := strings.Trim(strings.TrimSpace(part), `"`)
				if p != "" && p != "$user" {
					return p
				}
			}
		}
	}
	return "atlas_schema_revisions"
}
