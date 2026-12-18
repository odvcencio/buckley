package builtin

import (
	"go/ast"
	"go/parser"
	"testing"
)

func TestSameStructuralExprFormattingAcrossPositions(t *testing.T) {
	left, err := parser.ParseExpr("x + 1")
	if err != nil {
		t.Fatal(err)
	}
	right, err := parser.ParseExpr("x + 1")
	if err != nil {
		t.Fatal(err)
	}
	if !sameStructuralExpr(left, right, "") {
		t.Fatal("equivalent expressions at distinct source positions did not match")
	}
	ident, err := parser.ParseExpr("x")
	if err != nil {
		t.Fatal(err)
	}
	if sameStructuralExpr(left, ident, "") {
		t.Fatal("expressions with different AST node types matched")
	}
}

func TestRepeatedStructuralCaptureReusesFormattedValue(t *testing.T) {
	pattern, err := parser.ParseExpr("__x + __x")
	if err != nil {
		t.Fatal(err)
	}
	expr, err := parser.ParseExpr("value + value")
	if err != nil {
		t.Fatal(err)
	}
	captures := make(map[string]ast.Expr)
	formatted := make(map[string]string)
	if !matchStructuralExpr(pattern, expr, captures, formatted) {
		t.Fatal("same repeated capture should match")
	}
	if formatted["__x"] == "" {
		t.Fatal("first capture was not formatted and cached")
	}
}

func TestStructuralCaptureComparisonRejectsDifferentCandidates(t *testing.T) {
	pattern, err := parser.ParseExpr("__x + __x")
	if err != nil {
		t.Fatal(err)
	}
	expr, err := parser.ParseExpr("first + second")
	if err != nil {
		t.Fatal(err)
	}
	if matchStructuralExpr(pattern, expr, make(map[string]ast.Expr), make(map[string]string)) {
		t.Fatal("different repeated capture candidates matched")
	}
}
