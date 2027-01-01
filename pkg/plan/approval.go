package plan

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

var (
	// ErrApprovalInvalid indicates a missing, expired, tampered, or foreign-machine approval.
	ErrApprovalInvalid = errors.New("stratum: local approval invalid or expired")
	// ErrApprovalGitTracked indicates .stratum/approvals.json is tracked in Git (REQ-PLN-006).
	ErrApprovalGitTracked = errors.New("stratum: .stratum/approvals.json is tracked by git; remove it with 'git rm --cached'")
)

// ApprovalStore manages locally signed plan approvals in .stratum/approvals.json,
// bound to an external local HMAC key outside the repository (REQ-PLN-006).
type ApprovalStore struct {
	ProjectDir string
	KeyPath    string
	MachineID  string
	Now        func() time.Time
}

// NewApprovalStore creates an ApprovalStore using os.UserConfigDir()/stratum/local_approval.key by default.
func NewApprovalStore(projectDir string) (*ApprovalStore, error) {
	cfgDir, err := os.UserConfigDir()
	if err != nil {
		return nil, fmt.Errorf("plan: cannot determine user config dir: %w", err)
	}
	host, _ := os.Hostname()
	u, _ := user.Current()
	uname := "unknown"
	if u != nil && u.Username != "" {
		uname = u.Username
	}
	return &ApprovalStore{
		ProjectDir: projectDir,
		KeyPath:    filepath.Join(cfgDir, "stratum", "local_approval.key"),
		MachineID:  fmt.Sprintf("%s@%s", uname, host),
		Now:        time.Now,
	}, nil
}

func (s *ApprovalStore) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// ApprovalsPath returns <ProjectDir>/.stratum/approvals.json.
func (s *ApprovalStore) ApprovalsPath() string {
	return filepath.Join(s.ProjectDir, ".stratum", "approvals.json")
}

// EnsureNotGitTracked refuses approval read/write if .stratum/approvals.json is tracked by Git,
// including when ProjectDir is a subdirectory of a Git repository. Fails closed on git errors.
func (s *ApprovalStore) EnsureNotGitTracked() error {
	// Detect if we are inside any git worktree (handles subdirs and worktrees).
	topCmd := exec.Command("git", "-C", s.ProjectDir, "rev-parse", "--show-toplevel")
	topOut, err := topCmd.Output()
	if err != nil {
		cur, absErr := filepath.Abs(s.ProjectDir)
		if absErr == nil {
			for {
				if _, statErr := os.Stat(filepath.Join(cur, ".git")); statErr == nil {
					return fmt.Errorf("%w: unable to verify git tracking status inside git repository: %v", ErrApprovalInvalid, err)
				}
				parent := filepath.Dir(cur)
				if parent == cur {
					break
				}
				cur = parent
			}
		}
		return nil // not inside a git repo
	}
	topDir := strings.TrimSpace(string(topOut))
	rel, err := filepath.Rel(topDir, s.ApprovalsPath())
	if err != nil {
		return fmt.Errorf("%w: cannot compute relative path to git root: %v", ErrApprovalInvalid, err)
	}
	lsCmd := exec.Command("git", "-C", topDir, "ls-files", "--error-unmatch", rel)
	if err := lsCmd.Run(); err == nil {
		return ErrApprovalGitTracked
	}
	return nil
}

func (s *ApprovalStore) checkKeyMode(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%w: local approval key %s has insecure mode %04o (expected 0600)", ErrApprovalInvalid, path, info.Mode().Perm())
	}
	return nil
}

func (s *ApprovalStore) loadOrCreateKey() ([]byte, error) {
	if err := s.checkKeyMode(s.KeyPath); err == nil {
		data, rerr := os.ReadFile(s.KeyPath)
		if rerr != nil {
			return nil, rerr
		}
		if len(data) < 32 {
			return nil, fmt.Errorf("%w: invalid local approval key length at %s", ErrApprovalInvalid, s.KeyPath)
		}
		return data, nil
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	if err := os.MkdirAll(filepath.Dir(s.KeyPath), 0o700); err != nil {
		return nil, fmt.Errorf("plan: create key dir: %w", err)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("plan: generate local key: %w", err)
	}
	f, err := os.OpenFile(s.KeyPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("plan: create local key: %w", err)
	}
	if _, err := f.Write(key); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("plan: write local key: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	return key, nil
}

// computeApprovalSignature binds EVERY field of ApprovalRecord using canonical JSON (no ambiguous delimiter).
func computeApprovalSignature(key []byte, rec ApprovalRecord) (string, error) {
	type sigPayload struct {
		PlanHash   string `json:"plan_hash"`
		DatabaseID string `json:"database_id"`
		MachineID  string `json:"machine_id"`
		ApprovedBy string `json:"approved_by"`
		ApprovedAt string `json:"approved_at"`
		ExpiresAt  string `json:"expires_at"`
		Note       string `json:"note"`
	}
	b, err := json.Marshal(sigPayload{
		PlanHash:   rec.PlanHash,
		DatabaseID: rec.DatabaseID,
		MachineID:  rec.MachineID,
		ApprovedBy: rec.ApprovedBy,
		ApprovedAt: rec.ApprovedAt.UTC().Format(time.RFC3339Nano),
		ExpiresAt:  rec.ExpiresAt.UTC().Format(time.RFC3339Nano),
		Note:       rec.Note,
	})
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(b)
	return "hmac-sha256:" + hex.EncodeToString(mac.Sum(nil)), nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".stratum-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, path)
}

// Approve records a signed local approval for the given planHash and databaseID.
func checkVerifiedDatabaseID(databaseID string) error {
	if databaseID == "" || strings.Contains(databaseID, "unverified-cluster") {
		return fmt.Errorf("%w: database identity %q is unverified (cannot verify cluster ID); use --expect-plan-hash instead", ErrApprovalInvalid, databaseID)
	}
	return nil
}

func (s *ApprovalStore) Approve(planHash, databaseID, approvedBy, note string, ttl time.Duration) (ApprovalRecord, error) {
	if err := checkVerifiedDatabaseID(databaseID); err != nil {
		return ApprovalRecord{}, err
	}
	if ttl <= 0 {
		return ApprovalRecord{}, fmt.Errorf("%w: ttl must be positive (got %v)", ErrApprovalInvalid, ttl)
	}
	if err := s.EnsureNotGitTracked(); err != nil {
		return ApprovalRecord{}, err
	}
	key, err := s.loadOrCreateKey()
	if err != nil {
		return ApprovalRecord{}, err
	}
	now := s.now()
	rec := ApprovalRecord{
		PlanHash:   planHash,
		DatabaseID: databaseID,
		MachineID:  s.MachineID,
		ApprovedBy: approvedBy,
		ApprovedAt: now,
		ExpiresAt:  now.Add(ttl),
		Note:       note,
	}
	sig, err := computeApprovalSignature(key, rec)
	if err != nil {
		return ApprovalRecord{}, err
	}
	rec.Signature = sig

	var file ApprovalFile
	if raw, err := os.ReadFile(s.ApprovalsPath()); err == nil {
		if err := json.Unmarshal(raw, &file); err != nil {
			return ApprovalRecord{}, fmt.Errorf("%w: refusing to overwrite corrupt approvals file: %v", ErrApprovalInvalid, err)
		}
	} else if !os.IsNotExist(err) {
		return ApprovalRecord{}, err
	}
	file.SchemaVersion = SchemaVersion
	file.Approvals = append(file.Approvals, rec)

	if err := os.MkdirAll(filepath.Dir(s.ApprovalsPath()), 0o700); err != nil {
		return ApprovalRecord{}, err
	}
	out, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return ApprovalRecord{}, err
	}
	if err := writeFileAtomic(s.ApprovalsPath(), out, 0o600); err != nil {
		return ApprovalRecord{}, err
	}
	return rec, nil
}

// Verify checks whether a valid, unexpired, locally signed approval exists for (planHash, databaseID).
func (s *ApprovalStore) Verify(planHash, databaseID string) error {
	if err := checkVerifiedDatabaseID(databaseID); err != nil {
		return err
	}
	if err := s.EnsureNotGitTracked(); err != nil {
		return err
	}
	if err := s.checkKeyMode(s.KeyPath); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: local approval key not found (cloned repo cannot carry valid approval)", ErrApprovalInvalid)
		}
		return err
	}
	key, err := os.ReadFile(s.KeyPath)
	if err != nil {
		return fmt.Errorf("%w: local approval key unreadable: %v", ErrApprovalInvalid, err)
	}
	if len(key) < 32 {
		return fmt.Errorf("%w: local approval key length too short (%d bytes)", ErrApprovalInvalid, len(key))
	}
	raw, err := os.ReadFile(s.ApprovalsPath())
	if err != nil {
		return fmt.Errorf("%w: approvals file not found", ErrApprovalInvalid)
	}
	var file ApprovalFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return fmt.Errorf("%w: corrupt approvals file", ErrApprovalInvalid)
	}
	now := s.now()
	for _, rec := range file.Approvals {
		if rec.PlanHash != planHash || rec.DatabaseID != databaseID || rec.MachineID != s.MachineID {
			continue
		}
		if now.After(rec.ExpiresAt.UTC()) {
			continue
		}
		expectedSig, err := computeApprovalSignature(key, rec)
		if err != nil {
			continue
		}
		if hmac.Equal([]byte(rec.Signature), []byte(expectedSig)) {
			return nil
		}
	}
	return fmt.Errorf("%w: no valid approval for plan=%s db=%s", ErrApprovalInvalid, planHash, databaseID)
}
