package builtin

import (
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"strings"
)

func (t *StructuralEditTool) rewriteGoExpression(src, pattern, replacement string) (string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "source.go", src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return "", err
	}
	p, err := parser.ParseExpr(pattern)
	if err != nil {
		return "", fmt.Errorf("invalid structural pattern: %w", err)
	}
	if name, ok := p.(*ast.Ident); ok && strings.HasPrefix(name.Name, "__") {
		return "", fmt.Errorf("a capture alone is not a structural pattern")
	}
	r, err := parser.ParseExpr(replacement)
	if err != nil {
		return "", fmt.Errorf("invalid structural replacement: %w", err)
	}
	var match ast.Expr
	var captures map[string]ast.Expr
	ambiguous := false
	ast.Inspect(file, func(n ast.Node) bool {
		if ambiguous {
			return false
		}
		expr, ok := n.(ast.Expr)
		if !ok {
			return true
		}
		bindings := map[string]ast.Expr{}
		if matchStructuralExpr(p, expr, bindings) {
			if match != nil {
				ambiguous = true
				return false
			}
			match, captures = expr, bindings
		}
		return true
	})
	if ambiguous {
		return "", fmt.Errorf("ambiguous structural pattern. Use a more specific expression")
	}
	if match == nil {
		return "", fmt.Errorf("structural pattern not found")
	}
	for _, group := range file.Comments {
		if group.Pos() >= match.Pos() && group.Pos() < match.End() {
			return "", fmt.Errorf("rewrite would overlap a source comment")
		}
	}
	start, end := fset.PositionFor(match.Pos(), false).Offset, fset.PositionFor(match.End(), false).Offset
	// Copy captures from the exact source range. Go positions for ParseExpr
	// start at one, even when a replacement starts with whitespace.
	var b strings.Builder
	cursor := 0
	ast.Inspect(r, func(n ast.Node) bool {
		if err != nil {
			return false
		}
		id, ok := n.(*ast.Ident)
		if !ok || !strings.HasPrefix(id.Name, "__") {
			return true
		}
		bound, ok := captures[id.Name]
		if !ok {
			err = fmt.Errorf("unbound capture %s", id.Name)
			return false
		}
		text := src[fset.PositionFor(bound.Pos(), false).Offset:fset.PositionFor(bound.End(), false).Offset]
		switch bound.(type) {
		case *ast.BinaryExpr, *ast.UnaryExpr, *ast.StarExpr:
			text = "(" + text + ")"
		}
		if int64(b.Len()+len(text)) > t.mutationFileLimit() {
			err = mutationBudgetError(t.mutationFileLimit())
			return false
		}
		b.WriteString(replacement[cursor : int(id.Pos())-1])
		b.WriteString(text)
		cursor = int(id.End()) - 1
		return false
	})
	if err != nil {
		return "", err
	}
	b.WriteString(replacement[cursor:])
	next := b.String()
	switch r.(type) {
	case *ast.BinaryExpr, *ast.UnaryExpr, *ast.StarExpr:
		next = "(" + next + ")"
	}
	if err := t.checkReplacementGrowth(len(src), end-start, len(next), 1); err != nil {
		return "", err
	}
	result := src[:start] + next + src[end:]
	if src == result {
		return "", fmt.Errorf("structural rewrite makes no changes")
	}
	if _, err := parser.ParseFile(token.NewFileSet(), "source.go", result, parser.SkipObjectResolution); err != nil {
		return "", fmt.Errorf("invalid structural rewrite: %w", err)
	}
	return result, nil
}

func matchStructuralExpr(pattern, expr ast.Expr, captures map[string]ast.Expr) bool {
	switch p := pattern.(type) {
	case *ast.Ident:
		if strings.HasPrefix(p.Name, "__") {
			if bound, exists := captures[p.Name]; exists {
				return sameStructuralExpr(bound, expr)
			}
			captures[p.Name] = expr
			return true
		}
		e, ok := expr.(*ast.Ident)
		return ok && p.Name == e.Name
	case *ast.CallExpr:
		e, ok := expr.(*ast.CallExpr)
		if !ok || p.Ellipsis.IsValid() != e.Ellipsis.IsValid() || len(p.Args) != len(e.Args) || !matchStructuralExpr(p.Fun, e.Fun, captures) {
			return false
		}
		for i, a := range p.Args {
			if !matchStructuralExpr(a, e.Args[i], captures) {
				return false
			}
		}
		return true
	case *ast.SelectorExpr:
		e, ok := expr.(*ast.SelectorExpr)
		return ok && matchStructuralExpr(p.X, e.X, captures) && matchStructuralExpr(p.Sel, e.Sel, captures)
	case *ast.BinaryExpr:
		e, ok := expr.(*ast.BinaryExpr)
		return ok && p.Op == e.Op && matchStructuralExpr(p.X, e.X, captures) && matchStructuralExpr(p.Y, e.Y, captures)
	case *ast.UnaryExpr:
		e, ok := expr.(*ast.UnaryExpr)
		return ok && p.Op == e.Op && matchStructuralExpr(p.X, e.X, captures)
	case *ast.IndexExpr:
		e, ok := expr.(*ast.IndexExpr)
		return ok && matchStructuralExpr(p.X, e.X, captures) && matchStructuralExpr(p.Index, e.Index, captures)
	case *ast.ParenExpr:
		e, ok := expr.(*ast.ParenExpr)
		return ok && matchStructuralExpr(p.X, e.X, captures)
	case *ast.StarExpr:
		e, ok := expr.(*ast.StarExpr)
		return ok && matchStructuralExpr(p.X, e.X, captures)
	}
	return sameStructuralExpr(pattern, expr)
}

func sameStructuralExpr(left, right ast.Expr) bool {
	if fmt.Sprintf("%T", left) != fmt.Sprintf("%T", right) {
		return false
	}
	var a, b strings.Builder
	fset := token.NewFileSet()
	return format.Node(&a, fset, left) == nil && format.Node(&b, fset, right) == nil && a.String() == b.String()
}
