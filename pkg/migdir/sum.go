package migdir

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var (
	// ErrChecksumNotFound is returned when atlas.sum is missing in a non-empty migration directory.
	ErrChecksumNotFound = errors.New("migdir: arquivo atlas.sum não encontrado")
	// ErrChecksumMismatch is returned when atlas.sum does not match the directory contents.
	ErrChecksumMismatch = errors.New("migdir: checksum atlas.sum divergente dos arquivos de migration")
	// ErrChecksumFormat is returned when atlas.sum has invalid syntax.
	ErrChecksumFormat = errors.New("migdir: formato inválido em atlas.sum")
	// ErrMergeConflict is returned when atlas.sum contains Git merge conflict markers.
	ErrMergeConflict = errors.New("migdir: marcadores de conflito de merge Git detectados em atlas.sum")
)

// HashEntry represents a single file checksum line in atlas.sum.
type HashEntry struct {
	N string // file name
	H string // base64 SHA-256 chain hash (without "h1:" prefix)
}

// HashFile represents the parsed contents of atlas.sum, matching Atlas CE bit-for-bit.
type HashFile []HashEntry

// NewHashFile computes the Atlas CE-compatible cumulative SHA-256 HashFile for files.
// Exact parity with ariga.io/atlas@ac90f89c sql/migrate/dir.go:662-682:
//   - Writes f.Name() into the running SHA-256 hasher BEFORE checking `atlas:sum ignore`.
//   - If first-line directive is `atlas:sum ignore`, skips f.Bytes() and omits entry from HashFile.
//   - Otherwise writes f.Bytes() (raw bytes, no CRLF normalization) and records base64(h.Sum(nil)).
func NewHashFile(files []*File) (HashFile, error) {
	var (
		hs HashFile
		h  = sha256.New()
	)
	for _, f := range files {
		if _, err := h.Write([]byte(f.Name)); err != nil {
			return nil, err
		}
		if mode, ok := FirstLineDirective(f.Bytes, "sum"); ok && strings.TrimSpace(mode) == "ignore" {
			continue
		}
		if _, err := h.Write(f.Bytes); err != nil {
			return nil, err
		}
		var sumBuf [sha256.Size]byte
		hs = append(hs, HashEntry{
			N: f.Name,
			H: base64.StdEncoding.EncodeToString(h.Sum(sumBuf[:0])),
		})
	}
	return hs, nil
}

// Sum returns the base64-encoded total checksum over all entries (N + H).
func (f HashFile) Sum() string {
	sha := sha256.New()
	for _, e := range f {
		_, _ = sha.Write([]byte(e.N))
		_, _ = sha.Write([]byte(e.H))
	}
	return base64.StdEncoding.EncodeToString(sha.Sum(nil))
}

// MarshalText serializes HashFile into the exact Atlas CE atlas.sum format (LF line endings).
func (f HashFile) MarshalText() ([]byte, error) {
	var buf bytes.Buffer
	for _, e := range f {
		fmt.Fprintf(&buf, "%s h1:%s\n", e.N, e.H)
	}
	return []byte(fmt.Sprintf("h1:%s\n%s", f.Sum(), buf.String())), nil
}

// UnmarshalText parses atlas.sum bytes and verifies the top-line total checksum.
func (f *HashFile) UnmarshalText(b []byte) error {
	if DetectMergeConflict(b) {
		return fmt.Errorf("%w: resolva o conflito e execute 'stratum migrate hash'", ErrMergeConflict)
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	if !sc.Scan() {
		return fmt.Errorf("%w: arquivo vazio", ErrChecksumFormat)
	}
	firstLine := sc.Text()
	if !strings.HasPrefix(firstLine, "h1:") {
		return fmt.Errorf("%w: primeira linha deve começar com 'h1:'", ErrChecksumFormat)
	}
	sum := strings.TrimPrefix(firstLine, "h1:")
	var entries HashFile
	for sc.Scan() {
		line := sc.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		idx := strings.LastIndex(line, " h1:")
		if idx <= 0 {
			return fmt.Errorf("%w: linha inválida %q", ErrChecksumFormat, line)
		}
		entries = append(entries, HashEntry{
			N: strings.TrimSpace(line[:idx]),
			H: line[idx+len(" h1:"):],
		})
	}
	if err := sc.Err(); err != nil {
		return err
	}
	*f = entries
	if sum != f.Sum() {
		return fmt.Errorf("%w: checksum total da primeira linha não confere com as entradas (execute 'stratum migrate hash' se editou manualmente)", ErrChecksumMismatch)
	}
	return nil
}

// ReadSumFile reads and parses atlas.sum from d.Path.
func (d *LocalDir) ReadSumFile() (HashFile, error) {
	p := filepath.Join(d.Path, HashFileName)
	if fi, lerr := os.Lstat(p); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("migdir: symlink não permitido em %q", p)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w em %q (execute 'stratum migrate hash' para gerar)", ErrChecksumNotFound, d.Path)
		}
		return nil, fmt.Errorf("migdir: ler %q: %w", p, err)
	}
	var hf HashFile
	if err := hf.UnmarshalText(data); err != nil {
		return nil, err
	}
	return hf, nil
}

// WriteSumFile writes hf to atlas.sum atomically.
func (d *LocalDir) WriteSumFile(hf HashFile) error {
	b, err := hf.MarshalText()
	if err != nil {
		return err
	}
	return d.WriteFileAtomic(HashFileName, b)
}

// DetectMergeConflict checks whether data contains Git merge conflict markers.
var (
	mergeMarkerOpen = []byte("<<<<<<<")
	mergeMarkerMid  = []byte("=======")
	mergeMarkerEnd  = []byte(">>>>>>>")
)

func DetectMergeConflict(data []byte) bool {
	rem := data
	for len(rem) > 0 {
		var line []byte
		if nl := bytes.IndexByte(rem, '\n'); nl >= 0 {
			line = rem[:nl]
			rem = rem[nl+1:]
		} else {
			line = rem
			rem = nil
		}
		if len(line) >= 7 {
			if bytes.HasPrefix(line, mergeMarkerOpen) || bytes.HasPrefix(line, mergeMarkerMid) || bytes.HasPrefix(line, mergeMarkerEnd) {
				return true
			}
		}
	}
	return false
}

// DetectCRLF checks whether data contains Windows CRLF (\r\n) line endings.
func DetectCRLF(data []byte) bool {
	return bytes.Contains(data, []byte("\r\n"))
}

// ValidateSum verifies that atlas.sum matches the exact raw bytes of all *.sql files in dir.
// If a mismatch is caused solely by CRLF vs LF line endings (REQ-MIG-002), it returns a
// specific diagnostic instructing the user to normalize line endings and configure .gitattributes.
func ValidateSum(dir *LocalDir) error {
	files, err := dir.Files()
	if err != nil {
		return err
	}
	return ValidateSumFiles(dir, files)
}

// ValidateSumFiles verifies atlas.sum against pre-loaded migration files without re-reading disk.
func ValidateSumFiles(dir *LocalDir, files []*File) error {
	if len(files) == 0 {
		// Empty directory: valid even without atlas.sum; if atlas.sum exists, validate it is empty/valid.
		if _, statErr := os.Lstat(filepath.Join(dir.Path, HashFileName)); errors.Is(statErr, os.ErrNotExist) {
			return nil
		}
	}
	recorded, err := dir.ReadSumFile()
	if err != nil {
		return err
	}
	actual, err := NewHashFile(files)
	if err != nil {
		return err
	}
	if hashFilesEqual(recorded, actual) {
		return nil
	}

	// Check if normalizing CRLF -> LF makes the checksum match (REQ-MIG-002).
	hasCRLF := false
	lfFiles := make([]*File, len(files))
	for i, f := range files {
		if DetectCRLF(f.Bytes) {
			hasCRLF = true
			lfFiles[i] = &File{
				Name:    f.Name,
				Version: f.Version,
				Desc:    f.Desc,
				Bytes:   bytes.ReplaceAll(f.Bytes, []byte("\r\n"), []byte("\n")),
			}
		} else {
			lfFiles[i] = f
		}
	}
	if hasCRLF {
		if lfActual, lfErr := NewHashFile(lfFiles); lfErr == nil && hashFilesEqual(recorded, lfActual) {
			return fmt.Errorf("%w: arquivos .sql contêm quebras de linha CRLF (Windows), mas atlas.sum foi gerado com LF; normalize para LF e adicione '*.sql text eol=lf' em .gitattributes (ou execute 'stratum migrate hash')", ErrChecksumMismatch)
		}
	}

	return fmt.Errorf("%w: diretório %q foi modificado fora do Stratum/Atlas; execute 'stratum migrate hash' para recalcular", ErrChecksumMismatch, dir.Path)
}

func hashFilesEqual(a, b HashFile) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].N != b[i].N || a[i].H != b[i].H {
			return false
		}
	}
	return true
}
