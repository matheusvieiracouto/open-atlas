// Package cli implements the Stratum CLI entry point, exit code mapping,
// secret CLI flag hygiene, unknown flag rejection, explicit rejection of
// out-of-scope Atlas Cloud commands/URLs, and G2.1 SQLite schema inspect/diff (B4).
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"stratum/pkg/clispec"
	"stratum/pkg/config"
	"stratum/pkg/devdb"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/secret"
)

// Version is set at build time via ldflags.
var Version = "1.0.0"

// Detailed exit codes (opt-in via --detailed-exit-codes; default is 0/1 Atlas parity — REQ-CLI-002).
// Spec order: 0=ok, 1=error, 2=lint error, 3=drift detected, 4=safety block.
const (
	ExitOK          = 0
	ExitError       = 1
	ExitLintError   = 2
	ExitDrift       = 3
	ExitSafetyBlock = 4
)

// Sentinel errors for drift and lint mapping.
var (
	ErrDriftDetected = errors.New("stratum: schema drift detected")
	ErrLintFailed    = errors.New("stratum: lint check failed")
)

// MapExitCode converts an error into an OS exit code honoring --detailed-exit-codes.
func MapExitCode(err error, detailed bool) int {
	if err == nil {
		return ExitOK
	}
	if !detailed {
		return ExitError
	}
	switch {
	case errors.Is(err, ErrLintFailed):
		return ExitLintError
	case errors.Is(err, ErrDriftDetected):
		return ExitDrift
	case errors.Is(err, provider.ErrDevGuardBlocked),
		errors.Is(err, devdb.ErrDevSameAsTarget),
		errors.Is(err, devdb.ErrDevNotEmpty),
		errors.Is(err, provider.ErrRebuildBlockedByCascade),
		errors.Is(err, provider.ErrUnsupportedObject),
		errors.Is(err, provider.ErrDestructiveBlocked),
		errors.Is(err, provider.ErrLossyCastBlocked),
		errors.Is(err, provider.ErrPlanHashMismatch),
		errors.Is(err, plan.ErrHashMismatch),
		errors.Is(err, provider.ErrManualTxForbidden),
		errors.Is(err, provider.ErrApprovalInvalid),
		errors.Is(err, plan.ErrApprovalInvalid),
		errors.Is(err, provider.ErrApprovalGitTracked),
		errors.Is(err, plan.ErrApprovalGitTracked),
		errors.Is(err, provider.ErrSecretInCLIFlag),
		errors.Is(err, secret.ErrTokenInCLIFlag):
		return ExitSafetyBlock
	default:
		return ExitError
	}
}

// ValidateConfigText rejects out-of-scope cloud blocks such as data "remote_dir" (CLI-93B).
func ValidateConfigText(hcl string) error {
	if strings.Contains(hcl, `data "remote_dir"`) || strings.Contains(hcl, `data 'remote_dir'`) {
		return fmt.Errorf("%w: data \"remote_dir\" is an Atlas Cloud feature and is not supported in local-only Stratum", provider.ErrOutOfScopeCloud)
	}
	return nil
}

// Run executes the CLI with the given arguments and writes output to stdout/stderr.
func Run(args []string, stdout, stderr io.Writer) int {
	detailed := getBoolFlag(args, "--detailed-exit-codes")
	redactor := secret.NewRedactor()
	err := runErr(args, stdout, stderr, redactor)
	if err != nil && !errors.Is(err, ErrDriftDetected) {
		fmt.Fprintf(stderr, "Error: %v\n", redactor.RedactError(err))
	}
	return MapExitCode(err, detailed)
}

func runErr(args []string, stdout, stderr io.Writer, redactor *secret.Redactor) error {
	spec := clispec.DefaultSpec()

	// 1. Always enforce secret hygiene on CLI flags first (REQ-SEC-002).
	if err := secret.ValidateCLIFlagsWithRedactor(args, redactor); err != nil {
		return err
	}

	// 2. Handle --version / -v early before config loading.
	if len(args) == 1 && (args[0] == "--version" || args[0] == "-v") {
		fmt.Fprintf(stdout, "stratum version %s\n", Version)
		return nil
	}

	// 3. Validate flags and extract positional command words.
	var cmds []string
	var rawCmds []string
	seenFlags := make(map[string]bool)
	endOfFlags := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !endOfFlags && a == "--" {
			endOfFlags = true
			continue
		}
		if !endOfFlags && strings.HasPrefix(a, "-") && a != "-" {
			flagName := a
			if idx := strings.Index(a, "="); idx != -1 {
				flagName = a[:idx]
			}
			// Check if it is an explicitly known-but-unimplemented Atlas CE flag (B4)
			if pf, ok := spec.FindPlannedFlag(flagName); ok {
				return fmt.Errorf("flag %q ainda não suportada (prevista para %s; origem Atlas CE: %s)", flagName, pf.PlannedGate, pf.AtlasOrigin)
			}
			if !isKnownFlag(flagName) {
				return fmt.Errorf("unknown flag %q", flagName)
			}
			canon := canonicalFlagName(flagName)
			if seenFlags[canon] && !isRepeatableFlag(canon) {
				return fmt.Errorf("duplicate flag %q", flagName)
			}
			seenFlags[canon] = true
			if !strings.Contains(a, "=") && flagTakesValue(flagName) {
				if i+1 >= len(args) {
					return fmt.Errorf("flag %q requires a value", flagName)
				}
				i++
			}
			continue
		}
		cmds = append(cmds, strings.ToLower(a))
		rawCmds = append(rawCmds, a)
	}

	// 4. Handle --help before config.Load and URI checks so broken config or non-URI args do not block help.
	if hasFlag(args, "--help") || hasFlag(args, "-h") {
		cmdPath := strings.Join(cmds, " ")
		fmt.Fprint(stdout, spec.RenderHelp(Version, cmdPath))
		return nil
	}
	if hasFlag(args, "--version") || hasFlag(args, "-v") {
		fmt.Fprintf(stdout, "stratum version %s\n", Version)
		return nil
	}

	// 4b. Reject atlas:// URL scheme on URI flags and positional arguments (CLI-92).
	for _, uriFlag := range [][2]string{{"--url", "-u"}, {"--from", "-f"}, {"--to", ""}, {"--dev-url", ""}, {"--dir", ""}, {"--config", "-c"}} {
		for _, v := range flagValues(args, uriFlag[0], uriFlag[1]) {
			if strings.Contains(strings.ToLower(v), "atlas://") {
				return fmt.Errorf("%w: atlas:// URL scheme is not supported in local-only Stratum", provider.ErrOutOfScopeCloud)
			}
		}
	}
	for _, rc := range rawCmds {
		if strings.Contains(strings.ToLower(rc), "atlas://") {
			return fmt.Errorf("%w: atlas:// URL scheme is not supported in local-only Stratum", provider.ErrOutOfScopeCloud)
		}
	}

	// 4c. Skip .env auto-loading for pure informational commands (help, version) so a broken .env in cwd never blocks them.
	isInfoCmd := len(cmds) > 0 && (cmds[0] == "help" || cmds[0] == "version")
	if !isInfoCmd {
		_, restoreEnv, err := loadCLIEnvFiles(args, redactor)
		if err != nil {
			return err
		}
		defer restoreEnv()
		if err := checkEnvAtlasCloudScheme(); err != nil {
			return err
		}
	}

	// Optional --config (or STRATUM_CONFIG) full validation MUST run even when no positional command is given.
	if cfgPath := resolveConfigPath(args); cfgPath != "" {
		vars, err := parseVars(flagValues(args, "--var", ""))
		if err != nil {
			return err
		}
		if _, err := config.Load(config.LoadOptions{
			ConfigPath: cfgPath,
			Vars:       vars,
		}); err != nil {
			if errors.Is(err, config.ErrCloudUnsupported) {
				return fmt.Errorf("%w: %v", provider.ErrOutOfScopeCloud, err)
			}
			return err
		}
	}

	if len(cmds) == 0 {
		fmt.Fprint(stdout, spec.RenderHelp(Version, ""))
		return nil
	}

	// 5. Explicit rejection of Atlas Cloud commands (REQ-CLI-003).
	switch cmds[0] {
	case "login", "logout", "whoami", "registry":
		return fmt.Errorf("%w: command %q requires Atlas Cloud and is intentionally unsupported in local-only Stratum", provider.ErrOutOfScopeCloud, cmds[0])
	case "schema", "migrate":
		if len(cmds) >= 2 && cmds[1] == "push" {
			return fmt.Errorf("%w: command %q requires Atlas Cloud Registry and is intentionally unsupported in local-only Stratum", provider.ErrOutOfScopeCloud, cmds[0]+" "+cmds[1])
		}
	case "version":
		if err := validateCommandFlags("version", seenFlags, map[string]bool{
			"--help": true, "--detailed-exit-codes": true,
		}); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "stratum version %s\n", Version)
		return nil
	}

	// 6. Dispatch G2.1 SQLite read/plan commands (B4).
	cmdPath := strings.Join(cmds, " ")
	ctx := context.Background()
	switch cmdPath {
	case "schema inspect":
		if err := validateCommandFlags(cmdPath, seenFlags, map[string]bool{
			"--help": true, "--detailed-exit-codes": true,
			"--url": true, "--config": true, "--env": true, "--var": true,
			"--dev-url": true, "--format": true, "--schema": true,
			"--exclude": true, "--include": true,
		}); err != nil {
			return err
		}
		return runSchemaInspect(ctx, args, stdout, stderr)
	case "schema diff":
		if err := validateCommandFlags(cmdPath, seenFlags, map[string]bool{
			"--help": true, "--detailed-exit-codes": true,
			"--from": true, "--to": true, "--config": true, "--env": true, "--var": true,
			"--dev-url": true, "--format": true, "--schema": true,
			"--exclude": true, "--include": true,
		}); err != nil {
			return err
		}
		return runSchemaDiff(ctx, args, stdout, stderr)
	case "schema apply":
		if err := validateCommandFlags(cmdPath, seenFlags, map[string]bool{
			"--help": true, "--detailed-exit-codes": true,
			"--url": true, "--to": true, "--dev-url": true,
			"--dry-run": true, "--auto-approve": true,
			"--allow-destructive": true, "--allow-lossy-cast": true,
			"--no-backup": true, "--allow-attach": true,
			"--expect-plan-hash": true, "--lock-timeout": true,
			"--format": true, "--schema": true, "--exclude": true, "--include": true,
			"--config": true, "--env": true, "--var": true,
		}); err != nil {
			return err
		}
		return runSchemaApply(ctx, args, stdout, stderr)
	case "schema plan":
		if err := validateCommandFlags(cmdPath, seenFlags, map[string]bool{
			"--help": true, "--detailed-exit-codes": true,
			"--from": true, "--url": true, "--to": true, "--dev-url": true,
			"--plan": true, "--out": true, "--format": true,
			"--allow-destructive": true, "--allow-lossy-cast": true,
			"--no-backup": true, "--allow-attach": true,
			"--schema": true, "--exclude": true, "--include": true,
			"--config": true, "--env": true, "--var": true,
		}); err != nil {
			return err
		}
		return runSchemaPlan(ctx, args, stdout, stderr)
	case "migrate import":
		if err := validateCommandFlags(cmdPath, seenFlags, map[string]bool{
			"--help": true, "--detailed-exit-codes": true,
			"--from": true, "--dir": true, "--dir-format": true, "--format": true,
			"--config": true, "--env": true, "--var": true,
		}); err != nil {
			return err
		}
		return runMigrateImport(ctx, args, stdout, stderr)
	case "schema clean":
		if err := validateCommandFlags(cmdPath, seenFlags, map[string]bool{
			"--help": true, "--detailed-exit-codes": true,
			"--url": true, "--auto-approve": true, "--dry-run": true, "--no-backup": true,
			"--schema": true, "--lock-timeout": true, "--format": true,
			"--config": true, "--env": true, "--var": true,
		}); err != nil {
			return err
		}
		return runSchemaClean(ctx, args, stdout, stderr)
	case "migrate hash":
		if err := validateCommandFlags(cmdPath, seenFlags, map[string]bool{
			"--help": true, "--detailed-exit-codes": true,
			"--dir": true, "--config": true, "--env": true, "--var": true,
		}); err != nil {
			return err
		}
		return runMigrateHash(ctx, args, stdout, stderr)
	case "migrate validate":
		if err := validateCommandFlags(cmdPath, seenFlags, map[string]bool{
			"--help": true, "--detailed-exit-codes": true,
			"--dir": true, "--dev-url": true, "--config": true, "--env": true, "--var": true,
		}); err != nil {
			return err
		}
		return runMigrateValidate(ctx, args, stdout, stderr)
	case "migrate status":
		if err := validateCommandFlags(cmdPath, seenFlags, map[string]bool{
			"--help": true, "--detailed-exit-codes": true,
			"--url": true, "--dir": true, "--revisions-schema": true, "--format": true,
			"--config": true, "--env": true, "--var": true,
		}); err != nil {
			return err
		}
		return runMigrateStatus(ctx, args, stdout, stderr)
	case "migrate lint":
		if err := validateCommandFlags(cmdPath, seenFlags, map[string]bool{
			"--help": true, "--detailed-exit-codes": true,
			"--dir": true, "--dev-url": true, "--latest": true,
			"--git-dir": true, "--git-base": true, "--format": true,
			"--config": true, "--env": true, "--var": true,
		}); err != nil {
			return err
		}
		return runMigrateLint(ctx, args, stdout, stderr)
	}

	if len(cmds) >= 2 && cmds[0] == "schema" && cmds[1] == "fmt" {
		if err := validateCommandFlags("schema fmt", seenFlags, map[string]bool{
			"--help": true, "--detailed-exit-codes": true, "--check": true,
		}); err != nil {
			return err
		}
		return runSchemaFmt(rawCmds[2:], getBoolFlag(args, "--check"), stdout)
	}

	if len(cmds) >= 2 && cmds[0] == "schema" && cmds[1] == "test" {
		if err := validateCommandFlags("schema test", seenFlags, map[string]bool{
			"--help": true, "--detailed-exit-codes": true,
			"--url": true, "--to": true, "--dev-url": true,
			"--run": true, "--format": true,
			"--config": true, "--env": true, "--var": true,
		}); err != nil {
			return err
		}
		return runSchemaTest(ctx, args, rawCmds[2:], stdout, stderr)
	}

	if len(cmds) >= 2 && cmds[0] == "migrate" && cmds[1] == "diff" {
		if len(cmds) > 3 {
			return fmt.Errorf("migrate diff aceita no máximo 1 argumento posicional [name] (recebidos %d)", len(cmds)-2)
		}
		if err := validateCommandFlags("migrate diff", seenFlags, map[string]bool{
			"--help": true, "--detailed-exit-codes": true,
			"--dir": true, "--to": true, "--dev-url": true,
			"--dry-run": true, "--qualifier": true, "--format": true,
			"--schema": true, "--exclude": true, "--include": true,
			"--config": true, "--env": true, "--var": true,
			"--export-wrangler": true, "--wrangler-dir": true,
		}); err != nil {
			return err
		}
		rawName := ""
		if len(rawCmds) == 3 {
			rawName = rawCmds[2]
		}
		return runMigrateDiff(ctx, args, rawName, stdout, stderr)
	}

	if len(cmds) >= 2 && cmds[0] == "migrate" && cmds[1] == "new" {
		if len(cmds) > 3 {
			return fmt.Errorf("migrate new aceita no máximo 1 argumento posicional [name] (recebidos %d)", len(cmds)-2)
		}
		if err := validateCommandFlags("migrate new", seenFlags, map[string]bool{
			"--help": true, "--detailed-exit-codes": true,
			"--dir": true, "--config": true, "--env": true, "--var": true,
		}); err != nil {
			return err
		}
		rawName := ""
		if len(rawCmds) == 3 {
			rawName = rawCmds[2]
		}
		return runMigrateNew(ctx, args, rawName, stdout, stderr)
	}

	if len(cmds) >= 2 && cmds[0] == "migrate" && cmds[1] == "apply" {
		if len(cmds) > 3 {
			return fmt.Errorf("migrate apply aceita no máximo 1 argumento posicional [count] (recebidos %d)", len(cmds)-2)
		}
		if err := validateCommandFlags("migrate apply", seenFlags, map[string]bool{
			"--help": true, "--detailed-exit-codes": true,
			"--url": true, "--dir": true, "--dry-run": true, "--format": true,
			"--allow-dirty": true, "--baseline": true, "--tx-mode": true,
			"--exec-order": true, "--revisions-schema": true, "--lock-timeout": true,
			"--expect-plan-hash": true, "--allow-attach": true, "--no-backup": true,
			"--config": true, "--env": true, "--var": true,
		}); err != nil {
			return err
		}
		rawCount := ""
		if len(rawCmds) == 3 {
			rawCount = rawCmds[2]
		}
		return runMigrateApply(ctx, args, rawCount, stdout, stderr)
	}

	if len(cmds) == 2 && cmds[0] == "migrate" && cmds[1] == "drift" {
		if err := validateCommandFlags("migrate drift", seenFlags, map[string]bool{
			"--help": true, "--detailed-exit-codes": true,
			"--url": true, "--dir": true, "--dev-url": true,
			"--revisions-schema": true, "--format": true,
			"--config": true, "--env": true, "--var": true,
		}); err != nil {
			return err
		}
		return runMigrateDrift(ctx, args, stdout, stderr)
	}

	if len(cmds) == 2 && cmds[0] == "migrate" && cmds[1] == "test" {
		if err := validateCommandFlags("migrate test", seenFlags, map[string]bool{
			"--help": true, "--detailed-exit-codes": true,
			"--dir": true, "--dev-url": true, "--run": true, "--format": true,
			"--config": true, "--env": true, "--var": true,
		}); err != nil {
			return err
		}
		return runMigrateTest(ctx, args, stdout, stderr)
	}

	if len(cmds) >= 2 && cmds[0] == "migrate" && cmds[1] == "down" {
		if len(cmds) > 3 {
			return fmt.Errorf("migrate down aceita no máximo 1 argumento posicional [count] (recebidos %d)", len(cmds)-2)
		}
		if err := validateCommandFlags("migrate down", seenFlags, map[string]bool{
			"--help": true, "--detailed-exit-codes": true,
			"--url": true, "--dir": true, "--dev-url": true, "--to-version": true,
			"--auto-approve": true, "--dry-run": true, "--no-backup": true,
			"--revisions-schema": true, "--lock-timeout": true, "--format": true,
			"--config": true, "--env": true, "--var": true,
		}); err != nil {
			return err
		}
		rawCount := ""
		if len(rawCmds) == 3 {
			rawCount = rawCmds[2]
		}
		return runMigrateDown(ctx, args, rawCount, stdout, stderr)
	}

	if len(cmds) == 2 && cmds[0] == "migrate" && cmds[1] == "checkpoint" {
		if err := validateCommandFlags("migrate checkpoint", seenFlags, map[string]bool{
			"--help": true, "--detailed-exit-codes": true,
			"--dir": true, "--dev-url": true, "--tag": true, "--format": true,
			"--config": true, "--env": true, "--var": true,
		}); err != nil {
			return err
		}
		return runMigrateCheckpoint(ctx, args, stdout, stderr)
	}

	if len(cmds) >= 2 && cmds[0] == "migrate" && cmds[1] == "rebase" {
		if err := validateCommandFlags("migrate rebase", seenFlags, map[string]bool{
			"--help": true, "--detailed-exit-codes": true,
			"--dir": true, "--format": true,
			"--config": true, "--env": true, "--var": true,
		}); err != nil {
			return err
		}
		return runMigrateRebase(ctx, args, rawCmds[2:], stdout, stderr)
	}

	if len(cmds) >= 2 && cmds[0] == "migrate" && cmds[1] == "edit" {
		if len(cmds) > 3 {
			return fmt.Errorf("migrate edit aceita no máximo 1 argumento posicional [version] (recebidos %d)", len(cmds)-2)
		}
		if err := validateCommandFlags("migrate edit", seenFlags, map[string]bool{
			"--help": true, "--detailed-exit-codes": true,
			"--dir": true, "--format": true,
			"--config": true, "--env": true, "--var": true,
		}); err != nil {
			return err
		}
		rawVer := ""
		if len(rawCmds) == 3 {
			rawVer = rawCmds[2]
		}
		return runMigrateEdit(ctx, args, rawVer, stdout, stderr)
	}

	if len(cmds) >= 2 && cmds[0] == "migrate" && cmds[1] == "rm" {
		if err := validateCommandFlags("migrate rm", seenFlags, map[string]bool{
			"--help": true, "--detailed-exit-codes": true,
			"--dir": true, "--url": true, "--revisions-schema": true, "--format": true,
			"--config": true, "--env": true, "--var": true,
		}); err != nil {
			return err
		}
		return runMigrateRm(ctx, args, rawCmds[2:], stdout, stderr)
	}

	if len(cmds) >= 2 && cmds[0] == "migrate" && cmds[1] == "set" {
		if len(cmds) > 3 {
			return fmt.Errorf("migrate set aceita no máximo 1 argumento posicional [version] (recebidos %d)", len(cmds)-2)
		}
		if err := validateCommandFlags("migrate set", seenFlags, map[string]bool{
			"--help": true, "--detailed-exit-codes": true,
			"--url": true, "--dir": true, "--revisions-schema": true,
			"--lock-timeout": true, "--format": true,
			"--config": true, "--env": true, "--var": true,
		}); err != nil {
			return err
		}
		rawVer := ""
		if len(rawCmds) == 3 {
			rawVer = rawCmds[2]
		}
		return runMigrateSet(ctx, args, rawVer, stdout, stderr)
	}

	if len(cmds) == 1 && cmds[0] == "restore" {
		if err := validateCommandFlags("restore", seenFlags, map[string]bool{
			"--help": true, "--detailed-exit-codes": true,
			"--url": true, "--from": true, "--format": true, "--lock-timeout": true,
			"--config": true, "--env": true, "--var": true,
		}); err != nil {
			return err
		}
		return runRestore(ctx, args, stdout, stderr)
	}

	for n := len(cmds); n >= 1; n-- {
		prefix := strings.Join(cmds[:n], " ")
		if pc, ok := spec.FindPlannedCommand(prefix); ok {
			return fmt.Errorf("comando %q ainda não suportado (previsto para %s; origem Atlas CE: %s)", prefix, pc.PlannedGate, pc.AtlasOrigin)
		}
	}

	return fmt.Errorf("unknown command %q", cmdPath)
}

func validateCommandFlags(cmdPath string, seen map[string]bool, allowed map[string]bool) error {
	for f := range seen {
		if (f == "--env-file" || f == "--no-dotenv") && cmdPath != "version" && cmdPath != "help" {
			continue
		}
		if !allowed[f] {
			return fmt.Errorf("flag %q não é válida para o comando %q", f, cmdPath)
		}
	}
	return nil
}

func hasFlag(args []string, name string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if a == name || strings.HasPrefix(a, name+"=") {
			return true
		}
		if strings.HasPrefix(a, "-") && a != "-" && !strings.Contains(a, "=") && flagTakesValue(a) {
			i++
		}
	}
	return false
}

func isKnownFlag(f string) bool {
	switch f {
	case "--help", "-h", "--version", "-v", "--detailed-exit-codes",
		"--url", "-u", "--config", "-c", "--env", "--env-file", "--no-dotenv", "--var", "--dev-url",
		"--format", "--to", "--from", "-f",
		"--dir", "--dry-run", "--qualifier",
		"--schema", "-s", "--exclude", "--include",
		"--allow-dirty", "--baseline", "--tx-mode", "--exec-order",
		"--revisions-schema", "--lock-timeout",
		"--expect-plan-hash", "--no-backup", "--allow-attach", "--plan", "--latest", "--git-dir", "--git-base", "--run",
		"--auto-approve", "--allow-destructive", "--allow-lossy-cast", "--to-version", "--tag", "--out", "--dir-format", "--export-wrangler", "--wrangler-dir", "--check":
		return true
	}
	return false
}

func isRepeatableFlag(canon string) bool {
	switch canon {
	case "--var", "--env-file", "--schema", "--exclude", "--include", "--from", "--to":
		return true
	}
	return false
}

func flagTakesValue(f string) bool {
	switch f {
	case "--url", "-u", "--config", "-c", "--env", "--env-file", "--var", "--dev-url",
		"--format", "--expect-plan-hash", "--to", "--from", "-f", "--latest", "--git-dir", "--git-base", "--run",
		"--dir", "--qualifier",
		"--baseline", "--tx-mode", "--exec-order", "--revisions-schema", "--lock-timeout", "--to-version", "--tag", "--plan", "--out", "--dir-format", "--wrangler-dir",
		"--schema", "-s", "--exclude", "--include":
		return true
	}
	return false
}

func flagValue(args []string, long, short string) string {
	vals := flagValues(args, long, short)
	if len(vals) == 0 {
		return ""
	}
	return vals[len(vals)-1]
}

func flagValues(args []string, long, short string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if a == long || (short != "" && a == short) {
			if i+1 < len(args) {
				out = append(out, args[i+1])
				i++
			}
			continue
		}
		if strings.HasPrefix(a, long+"=") {
			out = append(out, strings.TrimPrefix(a, long+"="))
			continue
		}
		if short != "" && strings.HasPrefix(a, short+"=") {
			out = append(out, strings.TrimPrefix(a, short+"="))
			continue
		}
		if strings.HasPrefix(a, "-") && a != "-" && !strings.Contains(a, "=") && flagTakesValue(a) {
			i++
		}
	}
	return out
}

func canonicalFlagName(f string) string {
	switch f {
	case "-c":
		return "--config"
	case "-u":
		return "--url"
	case "-h":
		return "--help"
	case "-f":
		return "--from"
	case "-s":
		return "--schema"
	case "-v":
		return "--version"
	default:
		return f
	}
}

func getBoolFlag(args []string, name string) bool {
	prefix := name + "="
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if a == name {
			return true
		}
		if strings.HasPrefix(a, prefix) {
			v := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(a, prefix)))
			return v == "true" || v == "1" || v == "yes"
		}
		if strings.HasPrefix(a, "-") && a != "-" && !strings.Contains(a, "=") && flagTakesValue(a) {
			i++
		}
	}
	return false
}

func rejectAtlasCloudURIs(uris ...string) error {
	for _, u := range uris {
		if strings.Contains(strings.ToLower(u), "atlas://") {
			return fmt.Errorf("%w: atlas:// URL scheme is not supported in local-only Stratum", provider.ErrOutOfScopeCloud)
		}
	}
	return nil
}

func writeJSONOutput(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
