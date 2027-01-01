package postgres

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"stratum/pkg/plan"
	"stratum/pkg/schema"
	"stratum/pkg/sqlcheck"
)

const (
	// DefaultSCRAMIterations matches PostgreSQL's SCRAM_DEFAULT_ITERATIONS (4096).
	DefaultSCRAMIterations = 4096
	// DefaultSCRAMSaltLen matches PostgreSQL's SCRAM_DEFAULT_SALT_LEN (16 bytes).
	DefaultSCRAMSaltLen = 16
	// MaxSCRAMIterations caps PBKDF2 work to prevent accidental or hostile CPU DoS.
	MaxSCRAMIterations = 1000000
)

// BuildSCRAMSHA256Verifier computes a PostgreSQL-compatible SCRAM-SHA-256 password
// verifier (RFC 5803 / RFC 7677) using a cryptographically random 16-byte salt and
// 4096 PBKDF2-HMAC-SHA256 iterations. Plaintext passwords are never sent over the
// wire or recorded in PostgreSQL log_statement (PG-11 / REQ-SEC-004).
func BuildSCRAMSHA256Verifier(password string) (string, error) {
	salt := make([]byte, DefaultSCRAMSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("postgres scram: generate salt: %w", err)
	}
	return BuildSCRAMSHA256VerifierWithSalt(password, salt, DefaultSCRAMIterations)
}

// BuildSCRAMSHA256VerifierWithSalt computes a PostgreSQL SCRAM-SHA-256 verifier with
// caller-supplied salt and iteration count (minimum 4096).
func BuildSCRAMSHA256VerifierWithSalt(password string, salt []byte, iterations int) (string, error) {
	if password == "" {
		return "", fmt.Errorf("postgres scram: password must not be empty")
	}
	if strings.ContainsRune(password, 0) {
		return "", fmt.Errorf("%w: password contains NUL byte", sqlcheck.ErrUnsafeSQLFragment)
	}
	// RFC 4013 / RFC 7677: printable ASCII is invariant under SASLprep; reject control
	// or non-ASCII characters rather than silently diverging from PostgreSQL's SASLprep.
	for i := 0; i < len(password); i++ {
		if password[i] < 0x20 || password[i] > 0x7e {
			return "", fmt.Errorf("postgres scram: password must contain printable ASCII characters (0x20..0x7E) for RFC 4013 SASLprep parity")
		}
	}
	if len(salt) < 8 {
		return "", fmt.Errorf("postgres scram: salt length %d too short (minimum 8 bytes)", len(salt))
	}
	if iterations < DefaultSCRAMIterations || iterations > MaxSCRAMIterations {
		return "", fmt.Errorf("postgres scram: iterations %d out of allowed range [%d..%d]", iterations, DefaultSCRAMIterations, MaxSCRAMIterations)
	}

	salted := pbkdf2HMACSHA256([]byte(password), salt, iterations)
	defer clear(salted)
	clientKey := hmacSHA256(salted, []byte("Client Key"))
	defer clear(clientKey)
	storedKey := sha256.Sum256(clientKey)
	defer clear(storedKey[:])
	serverKey := hmacSHA256(salted, []byte("Server Key"))
	defer clear(serverKey)

	return fmt.Sprintf("SCRAM-SHA-256$%d:%s$%s:%s",
		iterations,
		base64.StdEncoding.EncodeToString(salt),
		base64.StdEncoding.EncodeToString(storedKey[:]),
		base64.StdEncoding.EncodeToString(serverKey),
	), nil
}

// IsSCRAMSHA256Verifier reports whether s is a structurally valid PostgreSQL
// SCRAM-SHA-256 verifier string (SCRAM-SHA-256$<iter>:<b64salt>$<b64stored>:<b64server>).
func IsSCRAMSHA256Verifier(s string) bool {
	if !strings.HasPrefix(s, "SCRAM-SHA-256$") || strings.ContainsAny(s, "\r\n\x00") {
		return false
	}
	parts := strings.Split(s, "$")
	if len(parts) != 3 {
		return false
	}
	iterSalt := strings.Split(parts[1], ":")
	if len(iterSalt) != 2 {
		return false
	}
	iters, err := strconv.Atoi(iterSalt[0])
	if err != nil || iters < DefaultSCRAMIterations || iters > MaxSCRAMIterations {
		return false
	}
	strictB64 := base64.StdEncoding.Strict()
	if salt, err := strictB64.DecodeString(iterSalt[1]); err != nil || len(salt) < 8 {
		return false
	}
	keys := strings.Split(parts[2], ":")
	if len(keys) != 2 {
		return false
	}
	if sk, err := strictB64.DecodeString(keys[0]); err != nil || len(sk) != sha256.Size {
		return false
	}
	if svk, err := strictB64.DecodeString(keys[1]); err != nil || len(svk) != sha256.Size {
		return false
	}
	return true
}

// ResolveSecretRefToSCRAM resolves a plan.SecretRef ("env" or "file") and returns
// a PostgreSQL SCRAM-SHA-256 verifier. If the secret is already a valid verifier,
// it is returned as-is; otherwise it is hashed locally via BuildSCRAMSHA256Verifier.
func ResolveSecretRefToSCRAM(ref plan.SecretRef) (string, error) {
	var raw string
	switch strings.ToLower(strings.TrimSpace(ref.Source)) {
	case "env":
		val, ok := os.LookupEnv(ref.Key)
		if !ok || val == "" {
			return "", fmt.Errorf("postgres scram: environment secret %q is unset or empty", ref.Key)
		}
		raw = val
	case "file":
		const maxSecretFileBytes = 4096
		f, err := os.Open(ref.Key)
		if err != nil {
			return "", fmt.Errorf("postgres scram: read secret file %q: %w", ref.Key, err)
		}
		b, err := io.ReadAll(io.LimitReader(f, maxSecretFileBytes+1))
		_ = f.Close()
		if err != nil {
			return "", fmt.Errorf("postgres scram: read secret file %q: %w", ref.Key, err)
		}
		if len(b) > maxSecretFileBytes {
			clear(b)
			return "", fmt.Errorf("postgres scram: secret file %q exceeds maximum allowed size (%d bytes)", ref.Key, maxSecretFileBytes)
		}
		raw = strings.TrimRight(string(b), "\r\n")
		clear(b)
		if raw == "" {
			return "", fmt.Errorf("postgres scram: secret file %q is empty", ref.Key)
		}
	default:
		return "", fmt.Errorf("postgres scram: unsupported secret source %q (allowed: env, file)", ref.Source)
	}
	if IsSCRAMSHA256Verifier(raw) {
		return raw, nil
	}
	return BuildSCRAMSHA256Verifier(raw)
}

func formatRoleAttributes(r *schema.Role) string {
	attrs := make([]string, 0, 5)
	if r.Login {
		attrs = append(attrs, "LOGIN")
	} else {
		attrs = append(attrs, "NOLOGIN")
	}
	if r.Superuser {
		attrs = append(attrs, "SUPERUSER")
	} else {
		attrs = append(attrs, "NOSUPERUSER")
	}
	if r.CreateDB {
		attrs = append(attrs, "CREATEDB")
	} else {
		attrs = append(attrs, "NOCREATEDB")
	}
	if r.CreateRole {
		attrs = append(attrs, "CREATEROLE")
	} else {
		attrs = append(attrs, "NOCREATEROLE")
	}
	if r.Inherit {
		attrs = append(attrs, "INHERIT")
	} else {
		attrs = append(attrs, "NOINHERIT")
	}
	return strings.Join(attrs, " ")
}

// BuildCreateRoleWithSCRAM builds a CREATE ROLE plan.Operation whose SQL carries
// only a locally computed RFC 5803 SCRAM-SHA-256 verifier (never plaintext) and
// whose DisplaySQL redacts the verifier hash.
func BuildCreateRoleWithSCRAM(r *schema.Role, passwordOrVerifier string, secretRefs ...plan.SecretRef) (plan.Operation, error) {
	if r == nil || strings.TrimSpace(r.Name) == "" {
		return plan.Operation{}, fmt.Errorf("postgres: role name is required")
	}
	if err := validateNoNul("role", r.Name); err != nil {
		return plan.Operation{}, err
	}
	attrs := formatRoleAttributes(r)
	if passwordOrVerifier == "" {
		stmt := fmt.Sprintf("CREATE ROLE %s WITH %s;", quoteIdent(r.Name), attrs)
		return plan.Operation{
			ID:          fmt.Sprintf("op_addrole_%s", r.Name),
			Description: fmt.Sprintf("CREATE ROLE %s", r.Name),
			SQL:         stmt,
			DisplaySQL:  stmt,
			ReverseSQL:  fmt.Sprintf("DROP ROLE IF EXISTS %s;", quoteIdent(r.Name)),
			SecretRefs:  secretRefs,
		}, nil
	}
	verifier := passwordOrVerifier
	if !IsSCRAMSHA256Verifier(verifier) {
		var err error
		verifier, err = BuildSCRAMSHA256Verifier(passwordOrVerifier)
		if err != nil {
			return plan.Operation{}, err
		}
	}
	stmt := fmt.Sprintf("CREATE ROLE %s WITH %s PASSWORD %s;", quoteIdent(r.Name), attrs, quotePGString(verifier))
	display := fmt.Sprintf("CREATE ROLE %s WITH %s PASSWORD '<SCRAM-SHA-256-REDACTED>';", quoteIdent(r.Name), attrs)
	return plan.Operation{
		ID:          fmt.Sprintf("op_addrole_%s", r.Name),
		Description: fmt.Sprintf("CREATE ROLE %s (SCRAM-SHA-256)", r.Name),
		SQL:         stmt,
		DisplaySQL:  display,
		ReverseSQL:  fmt.Sprintf("DROP ROLE IF EXISTS %s;", quoteIdent(r.Name)),
		SecretRefs:  secretRefs,
	}, nil
}

// BuildAlterRolePasswordWithSCRAM builds an ALTER ROLE ... PASSWORD '<SCRAM-SHA-256>'
// operation without ever transmitting or displaying a plaintext password.
func BuildAlterRolePasswordWithSCRAM(roleName, passwordOrVerifier string, secretRefs ...plan.SecretRef) (plan.Operation, error) {
	if strings.TrimSpace(roleName) == "" {
		return plan.Operation{}, fmt.Errorf("postgres: role name is required")
	}
	if err := validateNoNul("alter role password", roleName); err != nil {
		return plan.Operation{}, err
	}
	verifier := passwordOrVerifier
	if !IsSCRAMSHA256Verifier(verifier) {
		var err error
		verifier, err = BuildSCRAMSHA256Verifier(passwordOrVerifier)
		if err != nil {
			return plan.Operation{}, err
		}
	}
	stmt := fmt.Sprintf("ALTER ROLE %s WITH PASSWORD %s;", quoteIdent(roleName), quotePGString(verifier))
	display := fmt.Sprintf("ALTER ROLE %s WITH PASSWORD '<SCRAM-SHA-256-REDACTED>';", quoteIdent(roleName))
	return plan.Operation{
		ID:          fmt.Sprintf("op_alterrole_pw_%s", roleName),
		Description: fmt.Sprintf("ALTER ROLE %s PASSWORD (SCRAM-SHA-256)", roleName),
		SQL:         stmt,
		DisplaySQL:  display,
		SecretRefs:  secretRefs,
	}, nil
}

func hmacSHA256(key, data []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return mac.Sum(nil)
}

// pbkdf2HMACSHA256 computes a 32-byte (single SHA-256 block) RFC 2898 PBKDF2-HMAC-SHA256 key.
func pbkdf2HMACSHA256(password, salt []byte, iterations int) []byte {
	buf := make([]byte, len(salt)+4)
	defer clear(buf)
	copy(buf, salt)
	buf[len(salt)+3] = 1 // big-endian block index 1

	u := hmacSHA256(password, buf)
	dk := make([]byte, len(u))
	copy(dk, u)
	for i := 1; i < iterations; i++ {
		next := hmacSHA256(password, u)
		clear(u)
		u = next
		for j := range dk {
			dk[j] ^= u[j]
		}
	}
	clear(u)
	return dk
}
