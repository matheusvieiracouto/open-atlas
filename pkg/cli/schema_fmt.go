package cli

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
)

func runSchemaFmt(paths []string, checkOnly bool, stdout io.Writer) error {
	if len(paths) == 0 {
		paths = []string{"."}
	}

	var files []string
	seen := make(map[string]bool)
	for _, raw := range paths {
		p := strings.TrimPrefix(raw, "file://")
		info, err := os.Stat(p)
		if err != nil {
			return fmt.Errorf("schema fmt: %w", err)
		}
		if !info.IsDir() {
			if !seen[p] {
				seen[p] = true
				files = append(files, p)
			}
			continue
		}
		err = filepath.WalkDir(p, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				name := d.Name()
				if name != "." && (strings.HasPrefix(name, ".") || name == "vendor" || name == "node_modules") {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(strings.ToLower(d.Name()), ".hcl") {
				if !seen[path] {
					seen[path] = true
					files = append(files, path)
				}
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("schema fmt: %w", err)
		}
	}
	sort.Strings(files)
	var unformatted []string

	for _, f := range files {
		info, err := os.Stat(f)
		if err != nil {
			return fmt.Errorf("schema fmt %s: %w", f, err)
		}
		src, err := os.ReadFile(f)
		if err != nil {
			return fmt.Errorf("schema fmt %s: %w", f, err)
		}
		// Validate HCL syntax strictly before formatting so broken files are never corrupted.
		if _, diags := hclsyntax.ParseConfig(src, f, hcl.Pos{Line: 1, Column: 1}); diags.HasErrors() {
			return fmt.Errorf("schema fmt %s: %s", f, diags.Error())
		}
		formatted := hclwrite.Format(src)
		if bytes.Equal(src, formatted) {
			continue
		}
		if checkOnly {
			fmt.Fprintln(stdout, f)
			unformatted = append(unformatted, f)
			continue
		}
		if err := writeFileAtomicMode(f, formatted, info.Mode().Perm()); err != nil {
			return fmt.Errorf("schema fmt %s: %w", f, err)
		}
		fmt.Fprintln(stdout, f)
	}
	if checkOnly && len(unformatted) > 0 {
		return fmt.Errorf("schema fmt --check: %d arquivo(s) fora da formatação canônica HCL", len(unformatted))
	}
	return nil
}

func writeFileAtomicMode(path string, data []byte, perm fs.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".stratum-fmt-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if perm != 0 {
		_ = os.Chmod(tmpName, perm)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
