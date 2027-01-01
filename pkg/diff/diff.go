// Package diff is the single owner of schema comparison (Compare) and ExecutionPlan
// generation (GeneratePlan), enforcing fail-closed behavior on UnsupportedObject.
package diff

import (
	"context"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/schema"
)

// Engine is the single owner of structural diffing and ExecutionPlan construction (REQ-DIF-001).
type Engine interface {
	Compare(ctx context.Context, from, to *schema.Realm, hooks provider.DiffHooks, caps plan.Capabilities) ([]plan.Change, error)
	GeneratePlan(ctx context.Context, req plan.PlanRequest, hooks provider.DiffHooks, renderer provider.PlanRenderer) (*plan.ExecutionPlan, error)
}
