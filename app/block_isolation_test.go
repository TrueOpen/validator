package app

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Which panics block work may survive is decided in internal/blockstep alone. A
// recover elsewhere could hide a failed read of this node's store, and the node
// would go on with a state of its own.
func TestPanicsAreCaughtInOnePlace(t *testing.T) {
	allowed := map[string]bool{
		"app/governance_failure_text.go":              true, // raises every one again
		"app/node_upkeep.go":                          true, // only out of gas
		"internal/blockstep/blockstep.go":             true,
		"x/timelock/keeper/execute.go":                true, // only out of gas
		"x/task/keeper/dispatch_challenge_runtime.go": true, // only out of gas
	}
	for _, root := range []string{"../app", "../internal", "../x"} {
		require.NoError(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return err
			}
			name := strings.TrimPrefix(filepath.ToSlash(path), "../")
			ast.Inspect(file, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					if function, ok := call.Fun.(*ast.Ident); ok && function.Name == "recover" {
						require.True(t, allowed[name], "%s recovers from panics", name)
					}
				}
				return true
			})
			return nil
		}))
	}
}
