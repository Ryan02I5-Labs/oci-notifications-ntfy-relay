package event

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// A text without a translation is shown in English and nothing reports it, so this test reads
// the texts from the source code. That also covers messages that no other test formats.
func TestTranslationsMatchTheTextsInUse(t *testing.T) {
	var words []string
	for _, each := range levels {
		words = append(words, each.word)
	}
	// The values of the arguments that are not literals, by function and expression.
	used := textsInUse(t, map[string][]string{
		"message: shown.word":      words,
		"alarm: levels[rank].word": words,
		"alarm: resetExplanation":  {resetExplanation},
		// https://docs.oracle.com/en-us/iaas/Content/Monitoring/alarm-message-format.htm
		"alarm: severity": {"CRITICAL", "ERROR", "WARNING", "INFO"},
		"alarmType: kind": {"OK_TO_FIRING", "REPEAT"},
		// https://docs.oracle.com/en-us/iaas/tools/python/latest/api/cloud_guard/models/oci.cloud_guard.models.Problem.html
		`cloudGuard: cmp.Or(risk, "UNKNOWN")`: {"CRITICAL", "HIGH", "MEDIUM", "LOW", "MINOR", "UNKNOWN"},
		"osmh: osmhLabels[kind]":              slices.Collect(maps.Values(osmhLabels)),
		// These functions pass on what their callers give them.
		"count: format":      nil,
		"field: name":        nil,
		"meta: each.name":    nil,
		"details: each.name": nil,
		// The name of a field in the payload is shown as it is.
		"ociEvent: key": nil,
	})
	verb := regexp.MustCompile(`%.`)
	for language, texts := range translations {
		for text := range used {
			if texts[text] == "" {
				t.Errorf("%s: %q has no translation", language, text)
			}
		}
		for text, translation := range texts {
			if !used[text] {
				t.Errorf("%s: no message uses %q", language, text)
			}
			if want, got := verb.FindAllString(text, -1), verb.FindAllString(translation, -1); !slices.Equal(got, want) {
				t.Errorf("%s: the translation of %q has the verbs %q, want %q", language, text, got, want)
			}
		}
	}
}

// textsInUse returns the texts that the package's functions translate. A variable can hold any
// text that its function assigns to it as a literal; other values assigned to it are not
// checked. The values of every other expression must be listed.
func textsInUse(t *testing.T, listed map[string][]string) map[string]bool {
	t.Helper()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	used := map[string]bool{}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok {
				continue
			}
			arguments, assigned := translated(function)
			for _, argument := range arguments {
				expression := types.ExprString(argument)
				values, known := listed[function.Name.Name+": "+expression]
				if text, ok := literal(argument); ok {
					values, known = []string{text}, true
				} else if !known {
					values = assigned[expression]
					known = len(values) > 0
				}
				if !known {
					t.Errorf("%s: list the values of %s in %s", path, expression, function.Name.Name)
				}
				for _, value := range values {
					used[value] = true
				}
			}
		}
	}
	return used
}

// translated returns the expressions that a function translates: the first argument of t, count
// and field, and the name in a field value. It also returns the literals that the function
// assigns, by variable.
func translated(function *ast.FuncDecl) (arguments []ast.Expr, assigned map[string][]string) {
	assigned = map[string][]string{}
	ast.Inspect(function, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CallExpr:
			method, ok := node.Fun.(*ast.SelectorExpr)
			if ok && slices.Contains([]string{"t", "count", "field"}, method.Sel.Name) {
				arguments = append(arguments, node.Args[0])
			}
		case *ast.CompositeLit:
			if kind, ok := node.Type.(*ast.Ident); ok && kind.Name == "field" {
				arguments = append(arguments, node.Elts[0])
			}
		case *ast.AssignStmt:
			for i, variable := range node.Lhs {
				if len(node.Rhs) != len(node.Lhs) {
					break
				}
				if text, ok := literal(node.Rhs[i]); ok {
					name := types.ExprString(variable)
					assigned[name] = append(assigned[name], text)
				}
			}
		}
		return true
	})
	return arguments, assigned
}

func literal(expression ast.Expr) (string, bool) {
	basic, ok := expression.(*ast.BasicLit)
	if !ok || basic.Kind != token.STRING {
		return "", false
	}
	text, err := strconv.Unquote(basic.Value)
	return text, err == nil
}
