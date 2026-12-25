package risk

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
)

// CheckGo parses a Go file and reports problems that sit on added lines.
//
// These checks use syntax only, with no type information, so they can miss
// problems and occasionally flag safe code. Each one is a hint, not a verdict.
func CheckGo(name string, src []byte, added map[int]string) ([]Signal, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("parsing %s: %w", name, err)
	}

	var signals []Signal
	report := func(pos token.Pos, check string, points float64, detail string) {
		line := fset.Position(pos).Line
		if _, ok := added[line]; ok {
			signals = append(signals, Signal{Source: "go", Name: check, File: name, Line: line, Points: points, Detail: detail})
		}
	}

	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
			checkLocks(fn.Body, report)
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			checkCancel(n, report)
		case *ast.GoStmt:
			checkGoroutine(n, report)
		case *ast.KeyValueExpr:
			if isIdent(n.Key, "InsecureSkipVerify") && isIdent(n.Value, "true") {
				report(n.Pos(), "tls-verify-off", 20, "TLS certificate verification is turned off")
			}
		case *ast.CallExpr:
			switch types.ExprString(n.Fun) {
			case "grpc.WithInsecure", "insecure.NewCredentials":
				report(n.Pos(), "insecure-grpc", 10, "gRPC connection has no transport security")
			}
		}
		return true
	})
	return signals, nil
}

type reporter func(pos token.Pos, check string, points float64, detail string)

// checkLocks flags a Lock with no matching Unlock anywhere in the function.
func checkLocks(body *ast.BlockStmt, report reporter) {
	type call struct {
		recv string
		pos  token.Pos
	}
	locks := map[string][]call{}
	unlocked := map[string]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr) // also catches unlock := mu.Unlock
		if !ok {
			return true
		}
		recv := types.ExprString(sel.X)
		switch sel.Sel.Name {
		case "Lock":
			locks["Unlock"] = append(locks["Unlock"], call{recv, sel.Pos()})
		case "RLock":
			locks["RUnlock"] = append(locks["RUnlock"], call{recv, sel.Pos()})
		case "Unlock", "RUnlock":
			unlocked[recv+"."+sel.Sel.Name] = true
		}
		return true
	})
	for _, want := range []string{"Unlock", "RUnlock"} {
		for _, l := range locks[want] {
			if !unlocked[l.recv+"."+want] {
				report(l.pos, "lock-not-released", 15, fmt.Sprintf("%s is locked but %s is never called in this function", l.recv, want))
			}
		}
	}
}

// checkCancel flags ctx, _ := context.WithCancel(...) and its relatives.
func checkCancel(n *ast.AssignStmt, report reporter) {
	if len(n.Lhs) != 2 || len(n.Rhs) != 1 || !isIdent(n.Lhs[1], "_") {
		return
	}
	call, ok := n.Rhs[0].(*ast.CallExpr)
	if !ok {
		return
	}
	switch fn := types.ExprString(call.Fun); fn {
	case "context.WithCancel", "context.WithTimeout", "context.WithDeadline":
		report(n.Pos(), "context-leak", 12, "the cancel function from "+fn+" is discarded")
	}
}

// checkGoroutine flags go func() { for { ... } }() when the loop has no way out.
func checkGoroutine(n *ast.GoStmt, report reporter) {
	fn, ok := n.Call.Fun.(*ast.FuncLit)
	if !ok {
		return
	}
	for _, stmt := range fn.Body.List {
		loop, ok := stmt.(*ast.ForStmt)
		if !ok || loop.Cond != nil {
			continue
		}
		exits := false
		ast.Inspect(loop.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncLit:
				return false // a return in a nested function doesn't end this loop
			case *ast.ReturnStmt:
				exits = true
			case *ast.BranchStmt:
				// A bare break may only leave a select. Accepting it avoids
				// false alarms at the cost of missing that bug.
				if n.Tok == token.BREAK || n.Tok == token.GOTO {
					exits = true
				}
			}
			return !exits
		})
		if !exits {
			report(n.Pos(), "goroutine-leak", 12, "goroutine loops forever with no return or break")
		}
	}
}

func isIdent(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}
