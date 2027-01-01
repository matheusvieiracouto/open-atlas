package devdb

import (
	"context"
	"crypto/rand"
	"fmt"
	"hash/fnv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"stratum/pkg/provider"
	"stratum/pkg/provider/postgres"
	"stratum/pkg/schema"
)

func isPGScheme(raw string) bool {
	l := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(l, "postgres://") || strings.HasPrefix(l, "postgresql://")
}

// ValidatePGDevURL enforces PostgreSQL DevDB Guard safety rules:
//   - PG-04: verifies session pinning (rejects PgBouncer transaction/statement pooling).
//   - PG-02: verifies devURL is NOT the same database as any targetURL (by TargetIdentity
//     DatabaseID AND by a transaction-scoped pg_try_advisory_xact_lock probe on target so
//     even restricted pg_control_system() clusters cannot fool it and PgBouncer targets
//     never leak session advisory locks), and verifies IsEmptyForDev(ctx) == true.
//   - PG-03: emits non-blocking warnings when ClusterID is unavailable or when dev and target
//     share the same PostgreSQL cluster (different databases).
//
// It never modifies or wipes devURL.
func ValidatePGDevURL(ctx context.Context, devURL string, targetURLs ...string) (warnings []string, err error) {
	conn, warnings, err := validatePGDevURLKeepConn(ctx, devURL, targetURLs...)
	if conn != nil {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = conn.Close(cleanCtx)
	}
	return warnings, err
}

func validatePGDevURLKeepConn(ctx context.Context, devURL string, targetURLs ...string) (outConn *pgx.Conn, warnings []string, err error) {
	if strings.TrimSpace(devURL) == "" {
		return nil, nil, fmt.Errorf("%w: --dev-url é obrigatório para avaliar arquivos SQL ou migrations em PostgreSQL", ErrInvalidDevURL)
	}
	if IsDockerDevURL(devURL) {
		if _, err := ParseDockerDevURL(devURL); err != nil {
			return nil, nil, err
		}
		if _, err := DetectContainerRuntime(nil); err != nil {
			return nil, nil, err
		}
		return nil, nil, nil
	}
	if !isPGScheme(devURL) {
		scheme := "<none>"
		if idx := strings.Index(devURL, "://"); idx > 0 {
			scheme = devURL[:idx]
		}
		return nil, nil, fmt.Errorf("%w: --dev-url PostgreSQL deve usar esquema postgres:// ou postgresql:// (esquema recebido: %q)", ErrInvalidDevURL, scheme)
	}

	// PG-04: verify session pinning on a raw connection before opening provider session
	probeConn, err := pgx.Connect(ctx, devURL)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: cannot connect to PostgreSQL dev database: %v", ErrInvalidDevURL, err)
	}
	keepConn := false
	defer func() {
		if !keepConn {
			cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = probeConn.Close(cleanCtx)
		}
	}()
	if err := postgres.CheckSessionPinning(ctx, probeConn); err != nil {
		return nil, nil, err
	}

	p := postgres.New()
	devSess, err := p.Open(ctx, devURL, provider.OpenOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, fmt.Errorf("%w: cannot open PostgreSQL dev database: %v", ErrInvalidDevURL, err)
	}
	defer devSess.Close(ctx)

	devID, err := devSess.Identity(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: inspecting PostgreSQL dev identity: %v", ErrInvalidDevURL, err)
	}
	if devID.ClusterID == "" {
		warnings = append(warnings, "PG-03: ClusterID indisponível em --dev-url (pg_control_system() restrito); validação de unicidade usará advisory lock cruzado (PG-02)")
	}

	// PG-02: Acquire a unique probe advisory lock on probeConn (session-pinned dev DB).
	h := fnv.New64a()
	var randBuf [16]byte
	if _, rErr := rand.Read(randBuf[:]); rErr == nil {
		_, _ = h.Write(randBuf[:])
	} else {
		_, _ = fmt.Fprintf(h, "stratum:pg02-probe:%d", time.Now().UnixNano())
	}
	probeKey := int64(h.Sum64())
	var gotProbe bool
	if err := probeConn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", probeKey).Scan(&gotProbe); err != nil || !gotProbe {
		return nil, nil, fmt.Errorf("%w: failed to acquire PG-02 probe advisory lock on dev database: %v", ErrInvalidDevURL, err)
	}
	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = probeConn.Exec(cleanCtx, "SELECT pg_advisory_unlock($1)", probeKey)
	}()

	for _, tURL := range targetURLs {
		if !isPGScheme(tURL) {
			continue
		}
		// Single connection per target URL for both identity and transaction-scoped advisory lock probe.
		tConn, cErr := pgx.Connect(ctx, tURL)
		if cErr != nil {
			if devID.ClusterID == "" {
				return nil, nil, fmt.Errorf("%w: PG-02 fail-closed: ClusterID indisponível e não foi possível conectar ao target para verificação cruzada: %v", ErrInvalidDevURL, cErr)
			}
			continue
		}
		var tClusterID, tDBOID string
		oidErr := tConn.QueryRow(ctx, "SELECT oid::text FROM pg_database WHERE datname = current_database()").Scan(&tDBOID)
		cidErr := tConn.QueryRow(ctx, "SELECT system_identifier::text FROM pg_control_system()").Scan(&tClusterID)

		if devID.ClusterID != "" && cidErr == nil && tClusterID != "" {
			if oidErr == nil && tDBOID != "" {
				tDBID := "pg:" + tClusterID + ":oid:" + tDBOID
				if devID.DatabaseID == tDBID {
					func() {
						c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
						defer cancel()
						_ = tConn.Close(c)
					}()
					return nil, nil, fmt.Errorf("%w: --dev-url e target apontam para o mesmo banco PostgreSQL (%s)", ErrDevSameAsTarget, devID.DatabaseID)
				}
			}
			if devID.ClusterID == tClusterID {
				warnings = append(warnings, fmt.Sprintf("PG-03: --dev-url e target compartilham o mesmo cluster PostgreSQL (cluster_id=%s, bancos distintos)", devID.ClusterID))
			}
		}

		// Use transaction-scoped pg_try_advisory_xact_lock inside a rolled-back read-only tx so
		// even a PgBouncer transaction-pooled target can NEVER leak a session advisory lock.
		tx, txErr := tConn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if txErr != nil {
			func() {
				c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
				_ = tConn.Close(c)
			}()
			if devID.ClusterID == "" || tClusterID == "" {
				return nil, nil, fmt.Errorf("%w: PG-02 fail-closed: falha ao iniciar probe de advisory lock no target: %v", ErrInvalidDevURL, txErr)
			}
			continue
		}
		var canLock bool
		qErr := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock($1)", probeKey).Scan(&canLock)
		func() {
			c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = tx.Rollback(c)
		}()
		func() {
			c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = tConn.Close(c)
		}()
		if qErr != nil {
			if devID.ClusterID == "" || tClusterID == "" {
				return nil, nil, fmt.Errorf("%w: PG-02 fail-closed: falha ao verificar advisory lock cruzado no target: %v", ErrInvalidDevURL, qErr)
			}
			continue
		}
		if !canLock {
			return nil, nil, fmt.Errorf("%w: --dev-url e target compartilham o mesmo banco PostgreSQL (detectado via advisory lock cruzado PG-02)", ErrDevSameAsTarget)
		}
	}

	// PG-02: dev DB MUST be empty
	empty, err := devSess.Inspector().IsEmptyForDev(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: inspecting PostgreSQL dev emptiness: %v", ErrInvalidDevURL, err)
	}
	if !empty {
		return nil, nil, fmt.Errorf("%w: banco PostgreSQL em --dev-url já contém objetos de schema", ErrDevNotEmpty)
	}
	keepConn = true
	return probeConn, warnings, nil
}

// EvalPGSQL validates devURL (PG-02, PG-03, PG-04) and evaluates sqlChunks inside a
// rolled-back PostgreSQL dev transaction.
func EvalPGSQL(ctx context.Context, devURL string, sqlChunks []string, targetURLs ...string) (*schema.Realm, []string, error) {
	stmts := make([]postgres.LabeledStmt, 0, len(sqlChunks))
	for i, chunk := range sqlChunks {
		stmts = append(stmts, postgres.LabeledStmt{Index: i + 1, SQL: chunk})
	}
	return EvalPGLabeledSQL(ctx, devURL, stmts, targetURLs...)
}

// EvalPGLabeledSQL validates devURL (PG-02, PG-03, PG-04) and evaluates labeled SQL statements
// inside a rolled-back PostgreSQL dev transaction.
func EvalPGLabeledSQL(ctx context.Context, devURL string, stmts []postgres.LabeledStmt, targetURLs ...string) (*schema.Realm, []string, error) {
	if IsDockerDevURL(devURL) {
		dsn, cleanup, err := StartDockerDev(ctx, devURL, DockerDevOptions{})
		if err != nil {
			return nil, nil, err
		}
		defer cleanup()
		devURL = dsn
	}
	conn, warnings, err := validatePGDevURLKeepConn(ctx, devURL, targetURLs...)
	if err != nil {
		return nil, warnings, err
	}
	if conn != nil {
		defer func() {
			cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = conn.Close(cleanCtx)
		}()
		realm, err := postgres.EvalSQLStatementsDevOnConn(ctx, conn, devURL, stmts, true)
		if err != nil {
			return nil, warnings, err
		}
		return realm, warnings, nil
	}
	realm, err := postgres.EvalSQLStatementsDev(ctx, devURL, stmts)
	if err != nil {
		return nil, warnings, err
	}
	return realm, warnings, nil
}
