package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"stratum/pkg/envfile"
	"stratum/pkg/provider"
	"stratum/pkg/secret"
)

// loadCLIEnvFiles discovers and applies .env / .env.local / .env.<profile>[.local]
// and explicit --env-file paths before config.Load or provider execution.
// Variables already set in the process environment (e.g. via mise.local.toml, shell,
// or CI) always take precedence and are never overwritten.
func loadCLIEnvFiles(args []string, redactor *secret.Redactor) (*envfile.Result, func(), error) {
	baseDirs := resolveEnvBaseDirs(args)
	profiles := envfile.ResolveProfiles(flagValue(args, "--env", ""), os.LookupEnv)
	disableAuto := hasFlag(args, "--no-dotenv") || envBoolTrue("STRATUM_NO_DOTENV")

	explicitFiles := flagValues(args, "--env-file", "")
	if len(explicitFiles) == 0 {
		if envFiles := strings.TrimSpace(os.Getenv("STRATUM_ENV_FILE")); envFiles != "" {
			for _, part := range strings.Split(envFiles, ",") {
				if p := strings.TrimSpace(part); p != "" {
					explicitFiles = append(explicitFiles, p)
				}
			}
		}
	}

	return envfile.LoadAndApply(envfile.Options{
		BaseDirs:        baseDirs,
		Profiles:        profiles,
		ExplicitFiles:   explicitFiles,
		DisableAutoLoad: disableAuto,
	}, redactor)
}

func resolveConfigPath(args []string) string {
	cfgPath := strings.TrimSpace(flagValue(args, "--config", "-c"))
	if cfgPath == "" {
		cfgPath = strings.TrimSpace(os.Getenv("STRATUM_CONFIG"))
	}
	return cfgPath
}

func resolveEnvBaseDirs(args []string) []string {
	cwd, err := os.Getwd()
	if err != nil || cwd == "" {
		cwd = "."
	}
	dirs := []string{cwd}
	cfgPath := resolveConfigPath(args)
	if cfgPath != "" {
		p := strings.TrimPrefix(cfgPath, "file://")
		if dir := filepath.Dir(p); dir != "" && dir != "." {
			absCfg, err1 := filepath.Abs(dir)
			absCwd, err2 := filepath.Abs(cwd)
			if err1 != nil || err2 != nil || absCfg != absCwd {
				dirs = append(dirs, dir)
			}
		}
	}
	return dirs
}

func envBoolTrue(key string) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

// checkEnvAtlasCloudScheme ensures atlas:// cloud URIs cannot sneak in via .env or process env.
func checkEnvAtlasCloudScheme() error {
	for _, k := range []string{
		"STRATUM_URL",
		"DATABASE_URL",
		"TURSO_DATABASE_URL",
		"LIBSQL_URL",
		"STRATUM_DEV_URL",
		"STRATUM_DIR",
		"STRATUM_SRC",
		"STRATUM_CONFIG",
	} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" && strings.Contains(strings.ToLower(v), "atlas://") {
			return fmt.Errorf("%w: atlas:// URL scheme in %s is not supported in local-only Stratum", provider.ErrOutOfScopeCloud, k)
		}
	}
	return nil
}

// fallbackTargetURL resolves the default database URL from environment variables
// when neither --url nor atlas.hcl env.url is provided:
//  1. STRATUM_URL
//  2. DATABASE_URL
//  3. TURSO_DATABASE_URL
//  4. LIBSQL_URL
//  5. d1://<CLOUDFLARE_ACCOUNT_ID>/<CLOUDFLARE_D1_DATABASE_ID> (when both are set)
func fallbackTargetURL() string {
	for _, key := range []string{"STRATUM_URL", "DATABASE_URL", "TURSO_DATABASE_URL", "LIBSQL_URL"} {
		if u := strings.TrimSpace(os.Getenv(key)); u != "" {
			return u
		}
	}
	acct := strings.TrimSpace(os.Getenv("CLOUDFLARE_ACCOUNT_ID"))
	dbID := strings.TrimSpace(os.Getenv("CLOUDFLARE_D1_DATABASE_ID"))
	if acct != "" && dbID != "" {
		return fmt.Sprintf("d1://%s/%s", acct, dbID)
	}
	return ""
}

// fallbackDevURL resolves the default dev database URL from STRATUM_DEV_URL.
func fallbackDevURL() string {
	return strings.TrimSpace(os.Getenv("STRATUM_DEV_URL"))
}

// fallbackMigrationDir resolves the default migrations directory from STRATUM_DIR.
// Plain paths without a URI scheme are normalized to file://<path>.
func fallbackMigrationDir() string {
	d := strings.TrimSpace(os.Getenv("STRATUM_DIR"))
	if d == "" {
		return ""
	}
	if !strings.Contains(d, "://") {
		return "file://" + d
	}
	return d
}

// fallbackSchemaSrc resolves the default desired schema source from STRATUM_SRC.
// Plain paths without a URI scheme are normalized to file://<path>.
func fallbackSchemaSrc() string {
	s := strings.TrimSpace(os.Getenv("STRATUM_SRC"))
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		return "file://" + s
	}
	return s
}
