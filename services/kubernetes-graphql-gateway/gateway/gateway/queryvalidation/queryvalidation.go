/*
Copyright The Platform Mesh Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package queryvalidation

import (
	"fmt"
	"math"

	"github.com/graphql-go/graphql/language/ast"
	"github.com/graphql-go/graphql/language/parser"
	"github.com/graphql-go/graphql/language/source"
)

// Config holds limits for query validation. Zero values disable the respective check.
type Config struct {
	// MaxDepth is the maximum allowed nesting depth for GraphQL queries.
	// 0 disables the limit.
	MaxDepth int

	// MaxComplexity is the maximum allowed complexity score for GraphQL queries.
	// Each field resolution counts as 1 point of complexity.
	// 0 disables the limit.
	MaxComplexity int

	// MaxBatchSize is the maximum number of queries allowed in a single batched request.
	// 0 disables the limit.
	MaxBatchSize int
}

// Validate parses a GraphQL query string and checks depth/complexity limits.
// Returns a non-nil error if limits are exceeded.
func Validate(query string, cfg Config) error {
	if cfg.MaxDepth <= 0 && cfg.MaxComplexity <= 0 {
		return nil
	}

	src := source.NewSource(&source.Source{Body: []byte(query)})
	doc, err := parser.Parse(parser.ParseParams{Source: src})
	if err != nil {
		return fmt.Errorf("failed to parse query: %w", err)
	}

	w := &walker{
		fragments: make(map[string]*ast.FragmentDefinition),
		memo:      make(map[string]cost),
		visiting:  make(map[string]bool),
	}
	for _, def := range doc.Definitions {
		if frag, ok := def.(*ast.FragmentDefinition); ok {
			w.fragments[frag.Name.Value] = frag
		}
	}

	var maxDepth, totalComplexity int
	for _, def := range doc.Definitions {
		if op, ok := def.(*ast.OperationDefinition); ok && op.SelectionSet != nil {
			c := w.selectionSet(op.SelectionSet)
			if c.depth > maxDepth {
				maxDepth = c.depth
			}
			totalComplexity = satAdd(totalComplexity, c.complexity)
		}
	}

	if cfg.MaxDepth > 0 && maxDepth > cfg.MaxDepth {
		return fmt.Errorf("query depth %d exceeds maximum allowed depth of %d", maxDepth, cfg.MaxDepth)
	}
	if cfg.MaxComplexity > 0 && totalComplexity > cfg.MaxComplexity {
		return fmt.Errorf("query complexity %d exceeds maximum allowed complexity of %d", totalComplexity, cfg.MaxComplexity)
	}

	return nil
}

// cost is the depth (number of field nesting levels, at least 1) and the
// complexity (number of field selections) of a selection set.
type cost struct {
	depth      int
	complexity int
}

// walker computes the cost of a document's selection sets.
//
// The cost of every named fragment is computed once and memoized, so the work
// is linear in the size of the document. Re-expanding fragments on every
// spread would make acyclic fragment DAGs (fragment F0 { ...F1 ...F1 },
// fragment F1 { ...F2 ...F2 }, ...) cost exponential time while still
// counting exponential complexity.
type walker struct {
	fragments map[string]*ast.FragmentDefinition
	memo      map[string]cost
	visiting  map[string]bool // cycle detection for fragment spreads
}

func (w *walker) selectionSet(selSet *ast.SelectionSet) cost {
	res := cost{depth: 1}
	if selSet == nil {
		return res
	}

	for _, sel := range selSet.Selections {
		switch s := sel.(type) {
		case *ast.Field:
			res.complexity = satAdd(res.complexity, 1)
			if s.SelectionSet != nil {
				child := w.selectionSet(s.SelectionSet)
				res.depth = max(res.depth, satAdd(child.depth, 1))
				res.complexity = satAdd(res.complexity, child.complexity)
			}

		case *ast.InlineFragment:
			// Inline fragments don't increase depth — they narrow the type, not the nesting.
			if s.SelectionSet != nil {
				child := w.selectionSet(s.SelectionSet)
				res.depth = max(res.depth, child.depth)
				res.complexity = satAdd(res.complexity, child.complexity)
			}

		case *ast.FragmentSpread:
			child, ok := w.fragment(s.Name.Value)
			if !ok {
				continue
			}
			res.depth = max(res.depth, child.depth)
			res.complexity = satAdd(res.complexity, child.complexity)
		}
	}

	return res
}

// fragment returns the memoized cost of the named fragment. Unknown fragments
// and spreads that would close a cycle are skipped; graphql validation rejects
// both before execution.
func (w *walker) fragment(name string) (cost, bool) {
	if c, ok := w.memo[name]; ok {
		return c, true
	}
	if w.visiting[name] {
		return cost{}, false
	}
	frag, ok := w.fragments[name]
	if !ok || frag.SelectionSet == nil {
		return cost{}, false
	}

	w.visiting[name] = true
	c := w.selectionSet(frag.SelectionSet)
	delete(w.visiting, name)

	w.memo[name] = c
	return c, true
}

// satAdd adds two non-negative ints, saturating at math.MaxInt instead of
// overflowing.
func satAdd(a, b int) int {
	if a > math.MaxInt-b {
		return math.MaxInt
	}
	return a + b
}
