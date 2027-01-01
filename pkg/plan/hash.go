package plan

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"unicode/utf8"
)

// ErrHashMismatch is returned when an expected --expect-plan-hash does not match the computed PlanHash.
var ErrHashMismatch = errors.New("stratum: plan hash mismatch")

// ErrInvalidUTF8 is returned when a plan contains invalid UTF-8 bytes that json.Marshal would silently replace.
var ErrInvalidUTF8 = errors.New("stratum: plan contains invalid UTF-8")

func validateUTF8Deep(v reflect.Value, path string) error {
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return nil
		}
		v = v.Elem()
	}
	switch v.Kind() {
	case reflect.String:
		if !utf8.ValidString(v.String()) {
			return fmt.Errorf("%w in %s", ErrInvalidUTF8, path)
		}
	case reflect.Struct:
		t := v.Type()
		for i := 0; i < v.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			if err := validateUTF8Deep(v.Field(i), path+"."+f.Name); err != nil {
				return err
			}
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			if err := validateUTF8Deep(v.Index(i), fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	case reflect.Map:
		iter := v.MapRange()
		for iter.Next() {
			if err := validateUTF8Deep(iter.Key(), path+".<key>"); err != nil {
				return err
			}
			if err := validateUTF8Deep(iter.Value(), fmt.Sprintf("%s[%v]", path, iter.Key())); err != nil {
				return err
			}
		}
	}
	return nil
}

func validatePlanUTF8(p *ExecutionPlan) error {
	return validateUTF8Deep(reflect.ValueOf(p), "ExecutionPlan")
}

// ComputeHash returns the canonical "sha256:<hex>" digest covering every field
// of ExecutionPlan except PlanHash itself (REQ-PLN-002).
// Rejects invalid UTF-8 so distinct byte sequences can never silently collide under JSON replacement.
func ComputeHash(p *ExecutionPlan) (string, error) {
	if p == nil {
		return "", fmt.Errorf("plan: cannot compute hash of nil ExecutionPlan")
	}
	if err := validatePlanUTF8(p); err != nil {
		return "", err
	}
	clone := *p
	clone.PlanHash = ""
	raw, err := json.Marshal(clone)
	if err != nil {
		return "", fmt.Errorf("plan: canonical marshal failed: %w", err)
	}
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// Seal computes and assigns PlanHash on the ExecutionPlan.
func Seal(p *ExecutionPlan) error {
	h, err := ComputeHash(p)
	if err != nil {
		return err
	}
	p.PlanHash = h
	return nil
}

// VerifyExpectedHash checks a plan against --expect-plan-hash (accepting with or without "sha256:" prefix).
func VerifyExpectedHash(p *ExecutionPlan, expected string) error {
	computed, err := ComputeHash(p)
	if err != nil {
		return err
	}
	normExpected := strings.TrimSpace(expected)
	if normExpected == "" {
		return fmt.Errorf("%w: expected hash is empty", ErrHashMismatch)
	}
	if !strings.HasPrefix(normExpected, "sha256:") {
		normExpected = "sha256:" + normExpected
	}
	if computed != normExpected {
		return fmt.Errorf("%w: computed=%s expected=%s", ErrHashMismatch, computed, normExpected)
	}
	if p.PlanHash != "" && p.PlanHash != computed {
		return fmt.Errorf("%w: embedded=%s computed=%s", ErrHashMismatch, p.PlanHash, computed)
	}
	return nil
}

// HashState computes a deterministic SHA-256 digest of any serializable schema state (e.g. *schema.Realm).
func HashState(v any) (string, error) {
	if v != nil {
		if err := validateUTF8Deep(reflect.ValueOf(v), "State"); err != nil {
			return "", err
		}
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("plan: state marshal failed: %w", err)
	}
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}
