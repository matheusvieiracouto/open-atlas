// Package secret handles SecretRef resolution (env and 0600 files), redaction of
// DisplaySQL/ReverseSQL/logs/errors, and CLI flag hygiene (blocking tokens and DSN passwords in CLI args).
// Note: Go's garbage collector may retain copies of strings in memory; Stratum
// minimizes exposure by never writing secrets to plans, logs, or CLI arguments (REQ-SEC-001..005).
package secret

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"

	"stratum/pkg/plan"
)

const RedactedPlaceholder = "<REDACTED>"

var (
	ErrSecretNotFound      = errors.New("stratum: secret not found")
	ErrInsecureFileMode    = errors.New("stratum: secret file permissions must be 0600 (owner-only)")
	ErrTokenInCLIFlag      = errors.New("stratum: auth token or secret is forbidden in CLI flags; use env var or 0600 file")
	ErrUnsupportedProvider = errors.New("stratum: unsupported secret source")
)

// Redactor tracks resolved secret values and replaces them with <REDACTED> in outputs.
type Redactor struct {
	mu       sync.RWMutex
	seen     map[string]struct{}
	secrets  []string
	replacer *strings.Replacer
	dirty    bool
}

// NewRedactor creates a new thread-safe Redactor.
func NewRedactor() *Redactor {
	return &Redactor{}
}

// Register records a secret value to be redacted from logs, errors, DisplaySQL, and ReverseSQL.
func (r *Redactor) Register(val string) {
	if val == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen == nil {
		r.seen = make(map[string]struct{}, 4)
	}
	if _, exists := r.seen[val]; exists {
		return
	}
	r.seen[val] = struct{}{}
	r.secrets = append(r.secrets, val)
	r.dirty = true
}

func (r *Redactor) getReplacer() *strings.Replacer {
	r.mu.RLock()
	if !r.dirty {
		rep := r.replacer
		r.mu.RUnlock()
		return rep
	}
	r.mu.RUnlock()

	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.dirty {
		return r.replacer
	}
	sort.Slice(r.secrets, func(i, j int) bool { return len(r.secrets[i]) > len(r.secrets[j]) })
	pairs := make([]string, 0, len(r.secrets)*2)
	for _, sec := range r.secrets {
		pairs = append(pairs, sec, RedactedPlaceholder)
	}
	r.replacer = strings.NewReplacer(pairs...)
	r.dirty = false
	return r.replacer
}

// Redact replaces all registered secrets in s with <REDACTED>.
func (r *Redactor) Redact(s string) string {
	if r == nil || s == "" {
		return s
	}
	rep := r.getReplacer()
	if rep == nil {
		return s
	}
	return rep.Replace(s)
}

type redactedError struct {
	msg     string
	wrapped error
}

func (e *redactedError) Error() string    { return e.msg }
func (e *redactedError) GoString() string { return fmt.Sprintf("&secret.redactedError{msg:%q}", e.msg) }

// Is preserves sentinel error matching (e.g. ErrAmbiguousStep, ErrDefiniteDBReject)
// without exposing Unwrap(), so callers cannot recover the unredacted error text.
func (e *redactedError) Is(target error) bool { return errors.Is(e.wrapped, target) }

// RedactError returns a new error with all registered secrets scrubbed from err.Error()
// while preserving errors.Is sentinel matching.
func (r *Redactor) RedactError(err error) error {
	if err == nil || r == nil {
		return err
	}
	msg := err.Error()
	redacted := r.Redact(msg)
	if redacted == msg {
		return err
	}
	return &redactedError{msg: redacted, wrapped: err}
}

// Resolve resolves a plan.SecretRef ("env" or "file") and registers it in the redactor if non-nil.
func Resolve(ref plan.SecretRef, redactor *Redactor) (string, error) {
	switch ref.Source {
	case "env":
		val, ok := os.LookupEnv(ref.Key)
		if !ok || val == "" {
			return "", fmt.Errorf("%w: env %q", ErrSecretNotFound, ref.Key)
		}
		if redactor != nil {
			redactor.Register(val)
		}
		return val, nil
	case "file":
		const maxSecretFileBytes = 8192
		f, err := os.OpenFile(ref.Key, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return "", fmt.Errorf("%w: file %q: %v", ErrSecretNotFound, ref.Key, err)
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return "", fmt.Errorf("%w: file %q: %v", ErrSecretNotFound, ref.Key, err)
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("%w: %s must be a regular file", ErrInsecureFileMode, ref.Key)
		}
		if runtime.GOOS != "windows" {
			if info.Mode().Perm()&0o077 != 0 {
				return "", fmt.Errorf("%w: %s has mode %04o", ErrInsecureFileMode, ref.Key, info.Mode().Perm())
			}
		}
		raw, err := io.ReadAll(io.LimitReader(f, maxSecretFileBytes+1))
		if err != nil {
			return "", err
		}
		if len(raw) > maxSecretFileBytes {
			return "", fmt.Errorf("%w: file %q exceeds %d bytes limit", ErrInsecureFileMode, ref.Key, maxSecretFileBytes)
		}
		val := strings.TrimSpace(string(raw))
		if val == "" {
			return "", fmt.Errorf("%w: file %q is empty", ErrSecretNotFound, ref.Key)
		}
		if redactor != nil {
			redactor.Register(val)
		}
		return val, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrUnsupportedProvider, ref.Source)
	}
}

var forbiddenTokenFlags = []string{
	"--token",
	"--auth-token",
	"--api-token",
	"--cloudflare-api-token",
	"--turso-token",
	"--libsql-token",
	"--password",
}

var dsnFlags = []string{
	"--url",
	"-u",
	"--dev-url",
	"--to",
	"--from",
}

// ValidateCLIFlags rejects remote tokens, query tokens, libpq passwords, or URL userinfo passwords
// in ANY CLI argument (flags or positional URLs — A12 / REQ-SEC-002).
func ValidateCLIFlags(args []string) error {
	return ValidateCLIFlagsWithRedactor(args, nil)
}

// ValidateCLIFlagsWithRedactor checks every CLI argument for secrets and registers any
// discovered secret values in r so downstream errors never print them in plaintext.
func ValidateCLIFlagsWithRedactor(args []string, r *Redactor) error {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		lower := strings.ToLower(arg)
		for _, f := range forbiddenTokenFlags {
			if lower == f {
				if r != nil && i+1 < len(args) {
					r.Register(args[i+1])
				}
				return fmt.Errorf("%w: flag %q", ErrTokenInCLIFlag, f)
			}
			if strings.HasPrefix(lower, f+"=") {
				if r != nil {
					r.Register(arg[len(f)+1:])
				}
				return fmt.Errorf("%w: flag %q", ErrTokenInCLIFlag, f)
			}
		}
		// Inspect every argument value (both --flag=val and positional URLs/DSNs).
		prevFlag := ""
		if i > 0 && strings.HasPrefix(args[i-1], "-") && !strings.Contains(args[i-1], "=") {
			prevFlag = strings.ToLower(args[i-1])
		}
		candidate := arg
		flagLeft := prevFlag
		if strings.HasPrefix(arg, "-") {
			if idx := strings.Index(arg, "="); idx != -1 {
				flagLeft = strings.ToLower(arg[:idx])
				candidate = arg[idx+1:]
			} else {
				continue
			}
		}
		if flagLeft == "--format" && !strings.Contains(candidate, "://") && !(reLibpqSecretParam.MatchString(candidate) && reLibpqConnParam.MatchString(candidate)) {
			continue
		}
		lcand := strings.ToLower(candidate)
		if flagLeft == "--var" {
			if eq := strings.IndexByte(lcand, '='); eq > 0 {
				vk := strings.TrimSpace(lcand[:eq])
				if vk == "token" || vk == "auth_token" || vk == "api_token" || vk == "password" || vk == "passfile" || vk == "secret" || vk == "jwt" {
					if r != nil {
						r.Register(candidate[eq+1:])
					}
					return fmt.Errorf("%w: secret variable %q passed via --var flag (use getenv() in atlas.hcl)", ErrTokenInCLIFlag, vk)
				}
			}
		}
		if strings.Contains(candidate, "://") || reLibpqSecretParam.MatchString(candidate) {
			if err := checkRemoteURLSecret(candidate); err != nil {
				if r != nil {
					r.Register(candidate)
					registerExtractedURLSecrets(r, candidate)
				}
				return err
			}
		}
	}
	return nil
}

var reLibpqSecretParam = regexp.MustCompile(`(?i)(?:^|\s)(password|sslpassword|passfile)\s*=`)
var reLibpqConnParam = regexp.MustCompile(`(?i)(?:^|\s)(host|hostaddr|dbname|user|port|sslmode)\s*=`)

func checkRemoteURLSecret(rawURL string) error {
	if rawURL == "" {
		return nil
	}
	// Detect libpq key=value DSN secrets (e.g. "host=db password=secret" or "password = secret").
	if m := reLibpqSecretParam.FindStringSubmatch(rawURL); len(m) == 2 {
		return fmt.Errorf("%w: libpq secret parameter %q in DSN flag", ErrTokenInCLIFlag, strings.ToLower(m[1]))
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		// Fail closed if URL cannot be parsed cleanly (may contain unescaped secret chars).
		return fmt.Errorf("%w: unparseable DSN/URL in CLI flag (use env var or 0600 file)", ErrTokenInCLIFlag)
	}
	if u.User != nil {
		scheme := strings.ToLower(u.Scheme)
		if _, hasPass := u.User.Password(); hasPass || scheme == "libsql" || scheme == "turso" || scheme == "d1" {
			return fmt.Errorf("%w: credentials in URL userinfo for flag", ErrTokenInCLIFlag)
		}
	}
	q := u.Query()
	for k := range q {
		lk := strings.ToLower(k)
		if lk == "authtoken" || lk == "auth_token" || lk == "token" || lk == "api_token" ||
			lk == "cloudflare_api_token" || lk == "password" || lk == "pass" || lk == "pwd" ||
			lk == "secret" || lk == "sslpassword" || lk == "jwt" {
			return fmt.Errorf("%w: query parameter %q in URL", ErrTokenInCLIFlag, k)
		}
	}
	return nil
}

var reLibpqSecretVal = regexp.MustCompile(`(?i)(?:^|\s)(?:password|sslpassword|passfile)\s*=\s*(?:'([^']*)'|(\S+))`)

func registerExtractedURLSecrets(r *Redactor, raw string) {
	if r == nil || raw == "" {
		return
	}
	for _, m := range reLibpqSecretVal.FindAllStringSubmatch(raw, -1) {
		if m[1] != "" {
			r.Register(m[1])
		} else if m[2] != "" {
			r.Register(m[2])
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u == nil {
		return
	}
	if u.User != nil {
		if pw, ok := u.User.Password(); ok && pw != "" {
			r.Register(pw)
		}
	}
	q := u.Query()
	for k, vals := range q {
		lk := strings.ToLower(k)
		if lk == "authtoken" || lk == "auth_token" || lk == "token" || lk == "api_token" || lk == "password" || lk == "passfile" || lk == "sslpassword" || lk == "secret" || lk == "jwt" {
			for _, v := range vals {
				if v != "" {
					r.Register(v)
				}
			}
		}
	}
}
