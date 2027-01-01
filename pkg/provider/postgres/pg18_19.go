package postgres

import (
	"context"
	"fmt"
	"strings"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
)

// SCRAMPassthroughStatus reports a foreign server's PG 18+ use_scram_passthrough configuration (PG-12C).
type SCRAMPassthroughStatus struct {
	ServerName                string `json:"server_name"`
	FDWName                   string `json:"fdw_name"`
	HasSCRAMPassthroughOption bool   `json:"has_scram_passthrough_option"`
	UseSCRAMPassthrough       bool   `json:"use_scram_passthrough"`
	Supported                 bool   `json:"supported"`
	PasswordEncryption        string `json:"password_encryption"`
}

// InspectSCRAMPassthrough inspects pg_foreign_server options and PG 18+ SCRAM passthrough readiness (PG-12C).
func (s *session) InspectSCRAMPassthrough(ctx context.Context) ([]SCRAMPassthroughStatus, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	s.auxMu.Lock()
	defer s.auxMu.Unlock()
	if s.closed || s.auxConn == nil {
		return nil, provider.ErrSessionClosed
	}
	var pwEnc string
	if err := s.auxConn.QueryRow(ctx, "SHOW password_encryption").Scan(&pwEnc); err != nil {
		return nil, fmt.Errorf("postgres: query password_encryption: %w", err)
	}
	supported := s.serverMajor >= 18

	rows, err := s.auxConn.Query(ctx, `
		SELECT
			srv.srvname,
			fdw.fdwname,
			COALESCE(srv.srvoptions, ARRAY[]::text[])
		FROM pg_catalog.pg_foreign_server srv
		JOIN pg_catalog.pg_foreign_data_wrapper fdw ON fdw.oid = srv.srvfdw
		ORDER BY srv.srvname`)
	if err != nil {
		return nil, fmt.Errorf("postgres: inspect foreign servers for scram passthrough: %w", err)
	}
	defer rows.Close()

	var out []SCRAMPassthroughStatus
	for rows.Next() {
		var srvName, fdwName string
		var opts []string
		if err := rows.Scan(&srvName, &fdwName, &opts); err != nil {
			return nil, err
		}
		hasOpt := false
		enabled := false
		for _, opt := range opts {
			k, v, ok := strings.Cut(opt, "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "use_scram_passthrough") {
				hasOpt = true
				lv := strings.ToLower(strings.TrimSpace(v))
				enabled = (lv == "true" || lv == "on" || lv == "1")
			}
		}
		out = append(out, SCRAMPassthroughStatus{
			ServerName:                srvName,
			FDWName:                   fdwName,
			HasSCRAMPassthroughOption: hasOpt,
			UseSCRAMPassthrough:       enabled,
			Supported:                 supported,
			PasswordEncryption:        pwEnc,
		})
	}
	return out, rows.Err()
}

// BuildForeignServerSCRAMPassthroughSQL builds an ALTER SERVER statement to enable or disable
// PG 18+ use_scram_passthrough on a foreign server (PG-12C).
// When optionExists is false, emits OPTIONS (ADD use_scram_passthrough ...); when true, emits SET.
func BuildForeignServerSCRAMPassthroughSQL(serverName string, enable bool, optionExists bool, pgMajor int) (string, error) {
	if pgMajor > 0 && pgMajor < 18 {
		return "", fmt.Errorf("%w: use_scram_passthrough requires PostgreSQL 18+ (target is %d)", provider.ErrUnsupportedObject, pgMajor)
	}
	serverName = strings.TrimSpace(serverName)
	if serverName == "" {
		return "", fmt.Errorf("postgres: foreign server name is required")
	}
	if err := validateNoNul("foreign server", serverName); err != nil {
		return "", err
	}
	val := "false"
	if enable {
		val = "true"
	}
	action := "ADD"
	if optionExists {
		action = "SET"
	}
	return fmt.Sprintf("ALTER SERVER %s OPTIONS (%s use_scram_passthrough '%s');", quoteIdent(serverName), action, val), nil
}

// RepackOptions configures a PostgreSQL 19 REPACK [CONCURRENTLY] operation (PG-13A).
type RepackOptions struct {
	Schema       string
	Table        string
	UsingIndex   string
	Concurrently bool
}

// BuildRepackOperation builds a PostgreSQL 19 REPACK (CONCURRENTLY) operation (PG-13A).
// Always returns plan.TxModeNone because REPACK cannot run inside a transaction block.
func BuildRepackOperation(opts RepackOptions, pgMajor int) (plan.Operation, plan.TxMode, error) {
	if pgMajor > 0 && pgMajor < 19 {
		return plan.Operation{}, "", fmt.Errorf("%w: REPACK requires PostgreSQL 19+ (target is %d)", provider.ErrUnsupportedObject, pgMajor)
	}
	sc := strings.TrimSpace(opts.Schema)
	if sc == "" {
		sc = "public"
	}
	tbl := strings.TrimSpace(opts.Table)
	if tbl == "" {
		return plan.Operation{}, "", fmt.Errorf("postgres: REPACK requires a non-empty table name")
	}
	idx := strings.TrimSpace(opts.UsingIndex)
	if err := validateNoNul("repack", sc, tbl, idx); err != nil {
		return plan.Operation{}, "", err
	}

	var b strings.Builder
	b.WriteString("REPACK ")
	if opts.Concurrently {
		b.WriteString("(CONCURRENTLY) ")
	}
	fmt.Fprintf(&b, "%s.%s", quoteIdent(sc), quoteIdent(tbl))
	if idx != "" {
		fmt.Fprintf(&b, " USING INDEX %s", quoteIdent(idx))
	}
	b.WriteByte(';')
	stmt := b.String()

	desc := fmt.Sprintf("REPACK %s.%s", sc, tbl)
	if opts.Concurrently {
		desc = fmt.Sprintf("REPACK (CONCURRENTLY) %s.%s", sc, tbl)
	}
	return plan.Operation{
		ID:          fmt.Sprintf("op_repack_%s_%s", sc, tbl),
		Description: desc,
		SQL:         stmt,
		DisplaySQL:  stmt,
	}, plan.TxModeNone, nil
}

// BuildRepackPlanGroup wraps a PG 19 REPACK operation in a TxModeNone PlanGroup with
// explicit statement_timeout disable/restore guards (matching PG-05 CONCURRENTLY safety).
func BuildRepackPlanGroup(opts RepackOptions, pgMajor int) (plan.PlanGroup, error) {
	op, txMode, err := BuildRepackOperation(opts, pgMajor)
	if err != nil {
		return plan.PlanGroup{}, err
	}
	sc := strings.TrimSpace(opts.Schema)
	if sc == "" {
		sc = "public"
	}
	return plan.PlanGroup{
		ID:     fmt.Sprintf("pg-repack-%s-%s", sc, strings.TrimSpace(opts.Table)),
		TxMode: txMode,
		Warnings: []string{
			"PG-13A: REPACK (CONCURRENTLY) exige execução fora de transação (-- atlas:txmode none); SET statement_timeout = 0 e RESET statement_timeout restauram o valor padrão da sessão (não overrides customizados) — executores TxModeNone devem garantir restauração via defer em caso de erro",
		},
		Operations: []plan.Operation{
			{
				ID:          fmt.Sprintf("op_pg13a_timeout_off_%s", strings.TrimSpace(opts.Table)),
				Description: "PG-13A: disable statement_timeout for REPACK",
				SQL:         "SET statement_timeout = 0;",
				DisplaySQL:  "SET statement_timeout = 0;",
			},
			op,
			{
				ID:          fmt.Sprintf("op_pg13a_timeout_reset_%s", strings.TrimSpace(opts.Table)),
				Description: "PG-13A: restore statement_timeout after REPACK",
				SQL:         "RESET statement_timeout;",
				DisplaySQL:  "RESET statement_timeout;",
			},
		},
	}, nil
}
