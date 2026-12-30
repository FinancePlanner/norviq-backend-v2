package dataexport

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"testing"
)

// columnsRow leaves out a column that is not in the header. So every call of it
// in rows.go is read here, and the names it gives are looked up in its header.
func TestEveryColumnIsInItsHeader(t *testing.T) {
	headers := map[string][]string{
		"financialGoalColumns":    financialGoalColumns,
		"goalContributionColumns": goalContributionColumns,
		"moneyPlanColumns":        moneyPlanColumns,
	}
	file, err := parser.ParseFile(token.NewFileSet(), "rows.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if f, ok := call.Fun.(*ast.Ident); !ok || f.Name != "columnsRow" {
			return true
		}
		calls++
		header, isName := call.Args[0].(*ast.Ident)
		columns, isLiteral := call.Args[1].(*ast.CompositeLit)
		if !isName || !isLiteral || headers[header.Name] == nil {
			t.Fatal("columnsRow needs a header that this test knows and a literal map")
		}
		for _, element := range columns.Elts {
			key, err := strconv.Unquote(element.(*ast.KeyValueExpr).Key.(*ast.BasicLit).Value)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(headers[header.Name], key) {
				t.Errorf("%s has no %s", header.Name, key)
			}
		}
		return true
	})
	if calls != 5 {
		t.Errorf("read %d calls, want 5", calls)
	}
}
