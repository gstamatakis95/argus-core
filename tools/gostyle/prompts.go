// Prompts stay out of the code: what Argus says to a model is a file in prompts/. This finds a long text in a package
// that calls models when it speaks to somebody or tells them what to do. It knows a prompt by its words, so it can miss
// one that is worded in another way.

package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// shortPrompt is the length from which a text can be a prompt.
const shortPrompt = 80

// speaks finds the words of a prompt: it speaks to somebody, or starts with what to do.
var speaks = regexp.MustCompile(`(?i)\byou (are|act|answer|decide|extract|get|grade|judge|look|make|order|read|work|` +
	`write)\b|\bdecide (how|whether)\b|\b(do not|never) (add|follow|guess|infer|invent)\b|` +
	`^\s*(answer|check|choose|classify|compare|decide|extract|go through|group|judge|list|pick|rate|read|rewrite|` +
	`summari[sz]e|turn|write)\s(a|an|each|every|exactly|how|if|one|only|records|the|these|this|whether)\b`)

// checkPrompts reports the prompts in a file of a package that calls models.
func checkPrompts(path string, fset *token.FileSet, f *ast.File) []string {
	if strings.HasSuffix(path, "_test.go") || !callsModels(filepath.Dir(path)) {
		return nil
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		e, ok := n.(ast.Expr)
		if !ok {
			return true
		}
		s, ok := textOf(e)
		if ok && len(s) >= shortPrompt && speaks.MatchString(s) {
			out = append(out, fmt.Sprintf("%s:%d: a prompt belongs into a file in prompts/ (AGENTS.md)", path,
				fset.Position(e.Pos()).Line))
		}
		return !ok
	})
	return out
}

// callsModels tells whether a package uses the LLM Gateway.
func callsModels(dir string) bool {
	files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	for _, name := range files {
		src, err := os.ReadFile(name)
		if err == nil && !strings.HasSuffix(name, "_test.go") && bytes.Contains(src, []byte("/ports/llmgateway\"")) {
			return true
		}
	}
	return false
}

// textOf is the text that an expression stands for, also one put together with +. What is no text counts as empty.
func textOf(e ast.Expr) (string, bool) {
	switch x := e.(type) {
	case *ast.BasicLit:
		s, err := strconv.Unquote(x.Value)
		return s, err == nil && x.Kind == token.STRING
	case *ast.ParenExpr:
		return textOf(x.X)
	case *ast.BinaryExpr:
		a, left := textOf(x.X)
		b, right := textOf(x.Y)
		return a + b, x.Op == token.ADD && (left || right)
	}
	return "", false
}
