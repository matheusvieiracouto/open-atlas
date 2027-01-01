package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"stratum/pkg/devdb"
	"stratum/pkg/diff"
	"stratum/pkg/migdir"
	"stratum/pkg/provider"
	"stratum/pkg/provider/registry"
	"stratum/pkg/schema"
)

type driftChangeSummary struct {
	Kind       string `json:"kind"`
	Schema     string `json:"schema,omitempty"`
	ObjectName string `json:"object"`
	ParentName string `json:"parent,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

type migrateDriftReport struct {
	Status           string               `json:"status"` // "in_sync" | "drifted"
	AppliedRevisions int                  `json:"applied_revisions"`
	Changes          []driftChangeSummary `json:"changes"`
}

func runMigrateDrift(ctx context.Context, args []string, stdout, _ io.Writer) error {
	proj, envObj, err := loadOptionalProjectEnv(args)
	if err != nil {
		return err
	}
	targetURL, dialect, err := resolveLiveTargetURL(args, envObj, "migrate drift")
	if err != nil {
		return err
	}
	devURL := strings.TrimSpace(flagValue(args, "--dev-url", ""))
	if devURL == "" && envObj != nil {
		devURL = strings.TrimSpace(envObj.Dev)
	}
	if strings.HasPrefix(strings.ToLower(devURL), "env://") {
		resolved, rErr := resolveEnvURIs([]string{devURL}, envObj)
		if rErr != nil {
			return fmt.Errorf("migrate drift: resolver --dev-url: %w", rErr)
		}
		if len(resolved) > 0 {
			devURL = resolved[0]
		}
	}
	if strings.Contains(strings.ToLower(devURL), "atlas://") {
		return fmt.Errorf("%w: atlas:// URL scheme is not supported in local-only Stratum", provider.ErrOutOfScopeCloud)
	}
	revSchema := strings.TrimSpace(flagValue(args, "--revisions-schema", ""))
	if revSchema == "" && envObj != nil {
		revSchema = envObj.Migration.RevisionsSchema
	}
	if err := validateRevisionsSchema(dialect, revSchema); err != nil {
		return err
	}
	format := strings.TrimSpace(flagValue(args, "--format", ""))
	if format != "" && !strings.EqualFold(format, "text") && !strings.EqualFold(format, "json") {
		return fmt.Errorf("formato não suportado em migrate drift: %q (use text ou json)", format)
	}

	_, files, _, err := openValidatedMigDir(args, proj, envObj, dialect)
	if err != nil {
		return err
	}

	p, err := registry.OpenProvider(dialect)
	if err != nil {
		return err
	}
	sess, err := p.Open(ctx, targetURL, provider.OpenOptions{
		ReadOnly:        true,
		RevisionsSchema: revSchema,
	})
	if err != nil {
		return fmt.Errorf("migrate drift: abrir conexão com banco alvo: %w", err)
	}
	defer func() { _ = sess.Close(context.WithoutCancel(ctx)) }()

	revs, err := readRevisionsReadOnly(ctx, sess.RevisionStore())
	if err != nil {
		return fmt.Errorf("migrate drift: ler revisões aplicadas: %w", err)
	}

	// Reject dirty/partially-applied revisions fail-closed instead of masking them.
	appliedSet := make(map[string]bool, len(revs))
	for _, r := range revs {
		if r.Error != "" || r.Applied < r.Total {
			return fmt.Errorf("migrate drift: revisão %s está em estado parcial/com erro (applied=%d/%d, error=%q); resolva antes de checar drift", r.Version, r.Applied, r.Total, r.Error)
		}
		appliedSet[r.Version] = true
	}

	filesByVersion := make(map[string]*migdir.File, len(files))
	var appliedFiles []*migdir.File
	for _, f := range files {
		filesByVersion[f.Version] = f
		if appliedSet[f.Version] {
			appliedFiles = append(appliedFiles, f)
		}
	}

	// Fail closed if any applied revision in the database is missing from the migration directory.
	var missingVers []string
	for v := range appliedSet {
		if _, ok := filesByVersion[v]; !ok {
			missingVers = append(missingVers, v)
		}
	}
	if len(missingVers) > 0 {
		sort.Strings(missingVers)
		return fmt.Errorf("migrate drift: revisão(ões) aplicada(s) no banco ausente(s) no diretório --dir: %s", strings.Join(missingVers, ", "))
	}

	liveRealm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
	if err != nil {
		return fmt.Errorf("migrate drift: inspecionar banco alvo: %w", err)
	}
	targetID, err := sess.Identity(ctx)
	if err != nil {
		return fmt.Errorf("migrate drift: obter identidade do banco alvo: %w", err)
	}

	// Replay only the applied migrations on an isolated dev database to obtain expectedRealm.
	expectedRealm, err := replayMigrationsToRealm(ctx, p.Dialect(), devURL, targetURL, appliedFiles)
	if err != nil {
		return fmt.Errorf("migrate drift: reproduzir histórico de migrations: %w", err)
	}

	eng := diff.NewEngine()
	changes, err := eng.Compare(ctx, expectedRealm, liveRealm, p.DiffHooks(), targetID.Capabilities)
	if err != nil {
		return fmt.Errorf("migrate drift: comparar schemas: %w", err)
	}

	summaries := make([]driftChangeSummary, 0, len(changes))
	for _, ch := range changes {
		summaries = append(summaries, driftChangeSummary{
			Kind:       string(ch.Kind),
			Schema:     ch.Schema,
			ObjectName: ch.ObjectName,
			ParentName: ch.ParentName,
			Reason:     ch.Reason,
		})
	}

	status := "in_sync"
	if len(summaries) > 0 {
		status = "drifted"
	}

	if strings.EqualFold(format, "json") {
		b, err := json.MarshalIndent(migrateDriftReport{
			Status:           status,
			AppliedRevisions: len(appliedFiles),
			Changes:          summaries,
		}, "", "  ")
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintln(stdout, string(b)); err != nil {
			return err
		}
	} else if len(summaries) == 0 {
		fmt.Fprintf(stdout, "No drift detected (%d applied revision(s) match live schema)\n", len(appliedFiles))
	} else {
		fmt.Fprintf(stdout, "Drift detected (%d unexpected change(s) vs %d applied revision(s)):\n", len(summaries), len(appliedFiles))
		for _, ch := range summaries {
			target := ch.ObjectName
			if ch.ParentName != "" {
				target = ch.ParentName + "." + ch.ObjectName
			}
			if ch.Reason != "" {
				fmt.Fprintf(stdout, "  - [%s] %s (%s)\n", ch.Kind, target, ch.Reason)
			} else {
				fmt.Fprintf(stdout, "  - [%s] %s\n", ch.Kind, target)
			}
		}
	}

	if len(summaries) > 0 {
		return fmt.Errorf("%w: %d unexpected schema change(s) found", ErrDriftDetected, len(summaries))
	}
	return nil
}

func replayMigrationsToRealm(
	ctx context.Context,
	dialect, devURL, targetURL string,
	files []*migdir.File,
) (*schema.Realm, error) {
	files = migdir.EffectiveReplayFiles(files)
	var allStmts []string
	for _, f := range files {
		stmts, err := migdir.SplitStatements(f, dialect)
		if err != nil {
			return nil, fmt.Errorf("arquivo %s: %w", f.Name, err)
		}
		for _, st := range stmts {
			allStmts = append(allStmts, st.Text)
		}
	}

	if strings.EqualFold(dialect, "sqlite") {
		if devURL == "" {
			devURL = "sqlite://:memory:"
		}
		return devdb.EvalSQL(ctx, devURL, allStmts, targetURL)
	}
	if devURL == "" {
		return nil, fmt.Errorf("--dev-url é obrigatório para reproduzir migrations no dialeto %q", dialect)
	}
	realm, _, err := devdb.EvalPGSQL(ctx, devURL, allStmts, targetURL)
	return realm, err
}
