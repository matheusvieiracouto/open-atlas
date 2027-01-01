package config

import (
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/hashicorp/hcl/v2/ext/tryfunc"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
	"github.com/zclconf/go-cty/cty/function/stdlib"
)

func buildConfigFunctions(baseDir string, lookupEnv func(string) (string, bool)) map[string]function.Function {
	return map[string]function.Function{
		"getenv": function.New(&function.Spec{
			Params:   []function.Parameter{{Name: "key", Type: cty.String}},
			VarParam: &function.Parameter{Name: "default", Type: cty.String},
			Type:     function.StaticReturnType(cty.String),
			Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
				k := args[0].AsString()
				if v, ok := lookupEnv(k); ok {
					return cty.StringVal(v), nil
				}
				if len(args) > 1 {
					return args[1], nil
				}
				return cty.StringVal(""), nil
			},
		}),
		"file": function.New(&function.Spec{
			Params: []function.Parameter{{Name: "path", Type: cty.String}},
			Type:   function.StaticReturnType(cty.String),
			Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
				p := args[0].AsString()
				if !filepath.IsAbs(p) {
					p = filepath.Join(baseDir, p)
				}
				b, err := os.ReadFile(p)
				if err != nil {
					return cty.NilVal, fmt.Errorf("file(%q): %w", p, err)
				}
				return cty.StringVal(string(b)), nil
			},
		}),
		"fileset": function.New(&function.Spec{
			Params: []function.Parameter{
				{Name: "path", Type: cty.String},
				{Name: "pattern", Type: cty.String},
			},
			Type: function.StaticReturnType(cty.List(cty.String)),
			Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
				root := args[0].AsString()
				pattern := args[1].AsString()
				if !filepath.IsAbs(root) {
					root = filepath.Join(baseDir, root)
				}
				var matches []string
				err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
					if err != nil {
						return err
					}
					if d.IsDir() {
						return nil
					}
					rel, err := filepath.Rel(root, p)
					if err != nil {
						return err
					}
					relSlash := filepath.ToSlash(rel)
					ok, mErr := matchDoublestar(filepath.ToSlash(pattern), relSlash)
					if mErr != nil {
						return mErr
					}
					if ok {
						matches = append(matches, relSlash)
					}
					return nil
				})
				if err != nil {
					return cty.NilVal, fmt.Errorf("fileset(%q, %q): %w", args[0].AsString(), pattern, err)
				}
				sort.Strings(matches)
				if len(matches) == 0 {
					return cty.ListValEmpty(cty.String), nil
				}
				vals := make([]cty.Value, 0, len(matches))
				for _, m := range matches {
					vals = append(vals, cty.StringVal(m))
				}
				return cty.ListVal(vals), nil
			},
		}),
		"urlescape": function.New(&function.Spec{
			Params: []function.Parameter{{Name: "str", Type: cty.String}},
			Type:   function.StaticReturnType(cty.String),
			Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
				return cty.StringVal(url.QueryEscape(args[0].AsString())), nil
			},
		}),
		"urlsetpath": function.New(&function.Spec{
			Params: []function.Parameter{
				{Name: "url", Type: cty.String},
				{Name: "path", Type: cty.String},
			},
			Type: function.StaticReturnType(cty.String),
			Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
				u, err := url.Parse(args[0].AsString())
				if err != nil {
					return cty.NilVal, fmt.Errorf("urlsetpath: %w", err)
				}
				np := args[1].AsString()
				if np != "" && !strings.HasPrefix(np, "/") {
					np = "/" + np
				}
				u.Path = np
				u.RawPath = ""
				return cty.StringVal(u.String()), nil
			},
		}),
		"toset": function.New(&function.Spec{
			Params: []function.Parameter{{Name: "list", Type: cty.DynamicPseudoType}},
			Type:   function.StaticReturnType(cty.Set(cty.String)),
			Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
				items, err := expectStringList(args[0], "toset")
				if err != nil {
					return cty.NilVal, err
				}
				if len(items) == 0 {
					return cty.SetValEmpty(cty.String), nil
				}
				vals := make([]cty.Value, 0, len(items))
				for _, it := range items {
					vals = append(vals, cty.StringVal(it))
				}
				return cty.SetVal(vals), nil
			},
		}),
		"jsondecode": stdlib.JSONDecodeFunc,
		"yamldecode": func() function.Function {
			var (
				mu      sync.Mutex
				lastIn  string
				lastVal cty.Value
				lastErr error
				hasLast bool
			)
			decodeCached := func(s string) (cty.Value, error) {
				mu.Lock()
				if hasLast && lastIn == s {
					v, err := lastVal, lastErr
					mu.Unlock()
					return v, err
				}
				mu.Unlock()
				v, err := decodeYAMLToCty(s)
				mu.Lock()
				lastIn, lastVal, lastErr, hasLast = s, v, err, true
				mu.Unlock()
				return v, err
			}
			return function.New(&function.Spec{
				Params: []function.Parameter{{Name: "str", Type: cty.String}},
				Type: func(args []cty.Value) (cty.Type, error) {
					if !args[0].IsKnown() || args[0].IsNull() {
						return cty.DynamicPseudoType, nil
					}
					v, err := decodeCached(args[0].AsString())
					if err != nil {
						return cty.NilType, err
					}
					return v.Type(), nil
				},
				Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
					return decodeCached(args[0].AsString())
				},
			})
		}(),
		"merge":  stdlib.MergeFunc,
		"concat": stdlib.ConcatFunc,
		"split":  stdlib.SplitFunc,
		"join":   stdlib.JoinFunc,
		"format": stdlib.FormatFunc,
		"coalesce": function.New(&function.Spec{
			VarParam: &function.Parameter{
				Name:             "vals",
				Type:             cty.DynamicPseudoType,
				AllowNull:        true,
				AllowDynamicType: true,
			},
			Type: func(args []cty.Value) (cty.Type, error) {
				for _, a := range args {
					if a.IsNull() {
						continue
					}
					if a.Type() == cty.String && a.AsString() == "" {
						continue
					}
					return a.Type(), nil
				}
				return cty.DynamicPseudoType, fmt.Errorf("coalesce: no non-null, non-empty arguments")
			},
			Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
				for _, a := range args {
					if a.IsNull() {
						continue
					}
					if a.Type() == cty.String && a.AsString() == "" {
						continue
					}
					return a, nil
				}
				return cty.NilVal, fmt.Errorf("coalesce: no non-null, non-empty arguments")
			},
		}),
		"try": tryfunc.TryFunc,
	}
}

// matchDoublestar matches slash-separated paths against glob patterns supporting "**"
// (zero or more directory segments), while delegating single-segment matching to path.Match.
func matchDoublestar(pattern, name string) (bool, error) {
	patSegs := strings.Split(pattern, "/")
	nameSegs := strings.Split(name, "/")
	return matchSegs(patSegs, nameSegs)
}

func matchSegs(pat, name []string) (bool, error) {
	for len(pat) > 0 {
		if pat[0] == "**" {
			// Skip consecutive "**" segments.
			for len(pat) > 1 && pat[1] == "**" {
				pat = pat[1:]
			}
			if len(pat) == 1 {
				return true, nil
			}
			// Match zero or more segments against "**".
			for i := 0; i <= len(name); i++ {
				ok, err := matchSegs(pat[1:], name[i:])
				if err != nil {
					return false, err
				}
				if ok {
					return true, nil
				}
			}
			return false, nil
		}
		if len(name) == 0 {
			return false, nil
		}
		ok, err := path.Match(pat[0], name[0])
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
		pat = pat[1:]
		name = name[1:]
	}
	return len(name) == 0, nil
}
