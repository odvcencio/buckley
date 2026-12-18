package tool

import (
	"context"
	"os"
	"strings"

	"github.com/google/uuid"
	"m31labs.dev/buckley/pkg/graft"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

type coordinationContextKey struct{}

type coordinationRegistration struct {
	registry *Registry
	worker   *graft.Worker
}

// WithRunCoordination begins a per-run graft worker for shared in-process runtimes.
func (r *Registry) WithRunCoordination(ctx context.Context, root, runID, group string) (context.Context, func() error, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	noop := func() error { return nil }
	root = strings.TrimSpace(root)
	runID = strings.TrimSpace(runID)
	group = strings.TrimSpace(group)
	var existingGroup string
	scoped := false
	if r != nil {
		r.mu.RLock()
		existingGroup = r.coordinationGroup
		scoped = r.coordinationScoped
		if root == "" {
			root = r.coordinationRoot
		}
		r.mu.RUnlock()
	}
	if scoped {
		return ctx, noop, nil
	}
	if root == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return nil, nil, err
		}
		root = cwd
	}
	if runID == "" {
		runID = uuid.NewString()
	}
	if existingGroup != "" {
		group = existingGroup
	} else if group == "" {
		group = runID
	}
	w, err := graft.BeginWorker(root, runID, group, nil)
	if err != nil {
		return nil, nil, err
	}
	ctx = context.WithValue(ctx, coordinationContextKey{}, &coordinationRegistration{registry: r, worker: w})
	return ctx, func() error { return w.Close() }, nil
}

func (r *Registry) coordinatedTool(ctx context.Context, t Tool) Tool {
	if r == nil || ctx == nil || t == nil {
		return t
	}
	reg, ok := ctx.Value(coordinationContextKey{}).(*coordinationRegistration)
	if !ok || reg == nil || reg.registry != r || reg.worker == nil {
		return t
	}
	w := reg.worker
	switch tt := t.(type) {
	case *builtin.EditFileTool:
		c := *tt
		c.Guard = w
		return &c
	case *builtin.GraftCoordTool:
		c := *tt
		c.Worker = w
		return &c
	case *builtin.WriteFileTool:
		c := *tt
		c.SetEditGuard(w)
		return &c
	case *builtin.InsertTextTool:
		c := *tt
		c.SetEditGuard(w)
		return &c
	case *builtin.DeleteLinesTool:
		c := *tt
		c.SetEditGuard(w)
		return &c
	case *builtin.StructuralEditTool:
		c := *tt
		c.SetEditGuard(w)
		return &c
	case *builtin.LanguageServerTool:
		c := *tt
		c.SetEditGuard(w)
		return &c
	case *builtin.PatchFileTool:
		c := *tt
		c.SetEditGuard(w)
		return &c
	case *builtin.SearchReplaceTool:
		c := *tt
		c.SetEditGuard(w)
		return &c
	case *builtin.RenameSymbolTool:
		c := *tt
		c.SetEditGuard(w)
		return &c
	case *builtin.ExtractFunctionTool:
		c := *tt
		c.SetEditGuard(w)
		return &c
	case *builtin.EditDeclTool:
		c := *tt
		c.Guard = w
		return &c
	case *builtin.BatchEditDeclsTool:
		c := *tt
		c.Guard = w
		return &c
	case *builtin.GenerateDocstringTool:
		c := *tt
		c.SetEditGuard(w)
		return &c
	default:
		return t
	}
}
