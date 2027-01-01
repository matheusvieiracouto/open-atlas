package main

import (
	"fmt"
	"os"
	"path/filepath"

	"stratum/pkg/clispec"
)

func findRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("could not locate go.mod from working directory")
		}
		dir = parent
	}
}

func main() {
	root, err := findRepoRoot()
	if err != nil {
		fmt.Fprintf(os.Stderr, "gen-docs: %v\n", err)
		os.Exit(1)
	}
	spec := clispec.DefaultSpec()
	refJSON, err := spec.RenderReferenceJSON()
	if err != nil {
		fmt.Fprintf(os.Stderr, "gen-docs: %v\n", err)
		os.Exit(1)
	}
	outputs := map[string][]byte{
		"docs/reference/cli.md":         []byte(spec.RenderReferenceMarkdown()),
		"docs/reference/reference.json": refJSON,
		"llms.txt":                      []byte(spec.RenderLLMsTxt()),
		"skills/stratum/SKILL.md":       []byte(spec.RenderSkillMD()),
		"docs/compat/compat-matrix.md":  []byte(spec.RenderCompatMatrixMD()),
	}
	for rel, content := range outputs {
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "gen-docs: mkdir %s: %v\n", rel, err)
			os.Exit(1)
		}
		if err := os.WriteFile(full, content, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "gen-docs: write %s: %v\n", rel, err)
			os.Exit(1)
		}
	}
	fmt.Printf("gen-docs: updated %d generated artifacts from pkg/clispec\n", len(outputs))
}
