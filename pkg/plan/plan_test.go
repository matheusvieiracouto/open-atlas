package plan

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func samplePlan() *ExecutionPlan {
	p := &ExecutionPlan{
		SchemaVersion: SchemaVersion,
		ToolVersion:   "0.1.0-dev",
		TargetIdentity: TargetIdentity{
			Dialect:       "sqlite",
			Engine:        "sqlite",
			EngineVersion: "3.54.1",
			Transport:     "local-file",
			ClusterID:     "cluster-1",
			DatabaseID:    "dev:123:ino:456",
			Capabilities: Capabilities{
				TransactionalDDL:        true,
				AutoCommitDDL:           false,
				InteractiveTx:           true,
				AtomicBatch:             false,
				LocalFile:               true,
				SupportsSchemas:         false,
				SupportsForeignKeys:     true,
				SupportsStandardIndexes: true,
				PersistentConnection:    true,
				SupportsVacuumInto:      true,
				SupportsLockFile:        true,
				SupportsForeignKeyOff:   true,
				SupportsConcurrentIdx:   false,
				ClusterGlobalObjects:    false,
			},
			Strategy: StrategyProfile{
				Tx:       "interactive-tx",
				Lock:     "begin-immediate",
				Backup:   "vacuum-into-online-api",
				Rebuild:  "sqlite-12-step",
				Recovery: "online-backup-restore",
			},
			Metadata: map[string]string{"journal_mode": "wal"},
		},
		FromStateHash: "sha256:aaa",
		ToStateHash:   "sha256:bbb",
		DesiredStateRef: DesiredStateRef{
			Kind: "hcl",
			URI:  "file://schema.hcl",
			Hash: "sha256:ccc",
		},
		Options: PlanOptions{
			AllowDestructive: true,
			AllowLossyCast:   false,
			NoBackup:         false,
			AllowAttach:      false,
			RequireTx:        true,
		},
		BackupSpec: BackupSpec{
			Required:           true,
			Strategy:           "vacuum-into-online-api",
			MinSpaceMultiplier: 3.5,
			EstimatedLockSecs:  12.5,
		},
		LintReport: LintReport{
			Passed: true,
			Diagnostics: []LintDiagnostic{
				{Code: "DS102", Severity: "warning", Message: "drop table", Target: "users"},
			},
		},
		Groups: []PlanGroup{
			{
				ID:       "g1",
				TxMode:   TxModeAtomicTx,
				Warnings: []string{"w1"},
				Operations: []Operation{
					{
						ID:          "op1",
						Description: "create users",
						SQL:         "CREATE TABLE users (id INTEGER PRIMARY KEY)",
						DisplaySQL:  "CREATE TABLE users (id INTEGER PRIMARY KEY)",
						ReverseSQL:  "DROP TABLE users",
						TypedOp: &TypedOperation{
							Kind:   OpCaptureSetting,
							Target: "foreign_keys",
							Params: map[string]string{"scope": "conn"},
						},
						SecretRefs:  []SecretRef{{Source: "env", Key: "DB_PASS"}},
						Destructive: true,
					},
				},
			},
		},
	}
	return p
}

// TestPlan_HashCoversAllFields proves via reflection that mutating ANY field
// (recursively across ExecutionPlan) changes PlanHash (REQ-PLN-002).
func TestPlan_HashCoversAllFields(t *testing.T) {
	base := samplePlan()
	baseHash, err := ComputeHash(base)
	if err != nil {
		t.Fatalf("ComputeHash(base): %v", err)
	}

	var checkStruct func(path string, v reflect.Value)
	checkedFields := 0

	checkStruct = func(path string, v reflect.Value) {
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				t.Fatalf("nil pointer at %s in samplePlan — all nested structs must be populated for mutation coverage", path)
			}
			v = v.Elem()
		}
		typ := v.Type()
		for i := 0; i < v.NumField(); i++ {
			sf := typ.Field(i)
			if !sf.IsExported() {
				continue
			}
			fpath := path + "." + sf.Name
			if path == "ExecutionPlan" && sf.Name == "PlanHash" {
				continue
			}
			fv := v.Field(i)
			switch fv.Kind() {
			case reflect.Struct:
				checkStruct(fpath, fv)
			case reflect.Pointer:
				checkStruct(fpath, fv)
			case reflect.Slice:
				if fv.Len() == 0 {
					t.Fatalf("empty slice at %s in samplePlan", fpath)
				}
				elem := fv.Index(0)
				if elem.Kind() == reflect.Struct || elem.Kind() == reflect.Pointer {
					checkStruct(fpath+"[0]", elem)
				} else if elem.Kind() == reflect.String {
					checkedFields++
					orig := elem.String()
					elem.SetString(orig + "_mut")
					h, err := ComputeHash(base)
					elem.SetString(orig)
					if err != nil || h == baseHash {
						t.Errorf("mutating %s[0] did NOT change PlanHash", fpath)
					}
				}
			case reflect.Map:
				checkedFields++
				k := reflect.ValueOf("__mut_key")
				val := reflect.ValueOf("__mut_val")
				fv.SetMapIndex(k, val)
				h, err := ComputeHash(base)
				fv.SetMapIndex(k, reflect.Value{})
				if err != nil || h == baseHash {
					t.Errorf("mutating map %s did NOT change PlanHash", fpath)
				}
			case reflect.String:
				checkedFields++
				orig := fv.String()
				fv.SetString(orig + "_mut")
				h, err := ComputeHash(base)
				fv.SetString(orig)
				if err != nil || h == baseHash {
					t.Errorf("mutating %s did NOT change PlanHash", fpath)
				}
			case reflect.Bool:
				checkedFields++
				orig := fv.Bool()
				fv.SetBool(!orig)
				h, err := ComputeHash(base)
				fv.SetBool(orig)
				if err != nil || h == baseHash {
					t.Errorf("mutating %s did NOT change PlanHash", fpath)
				}
			case reflect.Float64:
				checkedFields++
				orig := fv.Float()
				fv.SetFloat(orig + 1.0)
				h, err := ComputeHash(base)
				fv.SetFloat(orig)
				if err != nil || h == baseHash {
					t.Errorf("mutating %s did NOT change PlanHash", fpath)
				}
			default:
				t.Fatalf("unhandled field kind %s at %s", fv.Kind(), fpath)
			}
		}
	}

	checkStruct("ExecutionPlan", reflect.ValueOf(base))
	if checkedFields < 50 {
		t.Fatalf("expected >= 50 leaf fields checked, got %d", checkedFields)
	}
	t.Logf("Verified PlanHash mutation sensitivity across %d leaf fields", checkedFields)
}

func TestPlan_TypedRuntimeOperationsInHash(t *testing.T) {
	p1 := samplePlan()
	p2 := samplePlan()
	p2.Groups[0].Operations[0].TypedOp.Kind = OpRestoreSetting

	h1, err := ComputeHash(p1)
	if err != nil {
		t.Fatal(err)
	}
	h2, err := ComputeHash(p2)
	if err != nil {
		t.Fatal(err)
	}
	if h1 == h2 {
		t.Fatalf("changing TypedOp.Kind must change PlanHash")
	}
}

func TestPlan_ExpectPlanHashMismatchAborts(t *testing.T) {
	p := samplePlan()
	if err := Seal(p); err != nil {
		t.Fatal(err)
	}
	if err := VerifyExpectedHash(p, p.PlanHash); err != nil {
		t.Fatalf("expected valid hash to pass: %v", err)
	}
	if err := VerifyExpectedHash(p, "sha256:0000000000000000000000000000000000000000000000000000000000000000"); !errors.Is(err, ErrHashMismatch) {
		t.Fatalf("expected ErrHashMismatch, got %v", err)
	}
}

func TestPlan_ApprovalRejectsForeignKeyOrGitTracked(t *testing.T) {
	tmp := t.TempDir()
	proj := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	keyA := filepath.Join(tmp, "keysA", "local_approval.key")
	keyB := filepath.Join(tmp, "keysB", "local_approval.key")

	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	storeA := &ApprovalStore{
		ProjectDir: proj,
		KeyPath:    keyA,
		MachineID:  "alice@hostA",
		Now:        func() time.Time { return now },
	}
	p := samplePlan()
	if err := Seal(p); err != nil {
		t.Fatal(err)
	}

	// 1. Valid local approval succeeds
	if _, err := storeA.Approve(p.PlanHash, p.TargetIdentity.DatabaseID, "alice", "reviewed", time.Hour); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if err := storeA.Verify(p.PlanHash, p.TargetIdentity.DatabaseID); err != nil {
		t.Fatalf("Verify on same machine failed: %v", err)
	}

	// 2. Different machine/key (cloned repo scenario) MUST fail
	storeB := &ApprovalStore{
		ProjectDir: proj,
		KeyPath:    keyB,
		MachineID:  "alice@hostA", // even if machine ID spoofed, keyB differs/missing
		Now:        func() time.Time { return now },
	}
	if err := storeB.Verify(p.PlanHash, p.TargetIdentity.DatabaseID); !errors.Is(err, ErrApprovalInvalid) {
		t.Fatalf("expected ErrApprovalInvalid with foreign key, got %v", err)
	}

	// 3. Different DatabaseID MUST fail
	if err := storeA.Verify(p.PlanHash, "dev:999:ino:999"); !errors.Is(err, ErrApprovalInvalid) {
		t.Fatalf("expected ErrApprovalInvalid for wrong DatabaseID, got %v", err)
	}

	// 4. Expired approval MUST fail
	storeA.Now = func() time.Time { return now.Add(2 * time.Hour) }
	if err := storeA.Verify(p.PlanHash, p.TargetIdentity.DatabaseID); !errors.Is(err, ErrApprovalInvalid) {
		t.Fatalf("expected ErrApprovalInvalid for expired approval, got %v", err)
	}
	storeA.Now = func() time.Time { return now }

	// 5. Git-tracked .stratum/approvals.json MUST fail with ErrApprovalGitTracked
	if err := exec.Command("git", "init", proj).Run(); err != nil {
		t.Fatalf("git init: %v", err)
	}
	if err := exec.Command("git", "-C", proj, "add", "-f", ".stratum/approvals.json").Run(); err != nil {
		t.Fatalf("git add: %v", err)
	}
	if err := storeA.Verify(p.PlanHash, p.TargetIdentity.DatabaseID); !errors.Is(err, ErrApprovalGitTracked) {
		t.Fatalf("expected ErrApprovalGitTracked when tracked in git, got %v", err)
	}
}
