// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/terramate-io/hcl/v2"
	"github.com/terramate-io/hcl/v2/hclsyntax"
	"github.com/terramate-io/terramate/errors"
)

// file is a parsed configuration file. It is not changed after it is parsed.
type file struct {
	path string
	body *hclsyntax.Body

	locals       map[string]*hclsyntax.Attribute
	includes     []*hclsyntax.Block
	terraform    []*hclsyntax.Block
	dependency   []*hclsyntax.Block
	dependencies []*hclsyntax.Block
	features     []*hclsyntax.Block

	// reads are the calls to the functions that read or locate files.
	reads []readCall

	// globReads are the calls to mark_glob_as_read, wherever they are,
	// except in the attribute inputs, where Terramate ignores them.
	globReads []*hclsyntax.FunctionCallExpr

	// calls are the names of all functions that the file calls.
	calls map[string]struct{}

	// notTemplates has the errors of the strings that are not templates, by
	// the expression that stands for each string. Only a file in the JSON
	// syntax has them: in the HCL syntax they are syntax errors.
	notTemplates map[hclsyntax.Expression]hcl.Diagnostics
}

// readCall is a call to a function that reads or locates a file.
type readCall struct {
	call *hclsyntax.FunctionCallExpr

	// scoped is set when the path of the call depends on a variable that
	// only exists inside of an expression, like the variable of a for
	// expression. Such a call cannot be evaluated on its own.
	scoped bool

	// root is the expression to evaluate for a scoped call: the for
	// expression that the call is in, or else the expression of its
	// attribute.
	root hclsyntax.Expression

	// tries are the calls of try and can that the call is in, the
	// outermost first.
	tries []tryArg

	// loads is set when Terragrunt evaluates the call to load the
	// configuration, and not only to run the unit.
	loads bool
}

// tryArg is a call of try or can, and the argument of it that holds a call
// to a reading function.
type tryArg struct {
	call *hclsyntax.FunctionCallExpr
	arg  int

	// fors are the for expressions around the call of try.
	fors []*hclsyntax.ForExpr
}

// isTry tells if the call is one of try or can, which catch the errors of
// their arguments.
func isTry(call *hclsyntax.FunctionCallExpr) bool {
	switch strings.TrimPrefix(call.Name, corePrefix) {
	case funcTry, funcCan:
		return true
	}
	return false
}

// fileEntry is the cached result of parsing a file.
type fileEntry struct {
	mu      sync.Mutex
	parsed  bool
	modTime time.Time
	size    int64
	file    *file
	err     error
}

// parse returns the parsed configuration file at path.
func (x *Extractor) parse(path string) (*file, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, errors.E(err, "reading Terragrunt configuration")
	}
	v, _ := x.files.LoadOrStore(path, &fileEntry{})
	entry := v.(*fileEntry)

	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.parsed && entry.modTime.Equal(st.ModTime()) && entry.size == st.Size() {
		return entry.file, entry.err
	}
	entry.file, entry.err = parseFile(path)
	entry.parsed, entry.modTime, entry.size = true, st.ModTime(), st.Size()
	return entry.file, entry.err
}

func parseFile(path string) (*file, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.E(err, "reading Terragrunt configuration")
	}

	var (
		body         *hclsyntax.Body
		notTemplates map[hclsyntax.Expression]hcl.Diagnostics
	)
	if strings.HasSuffix(path, ".json") {
		body, notTemplates, err = parseJSON(src, path)
		if err != nil {
			return nil, err
		}
	} else {
		parsed, diags := hclsyntax.ParseConfig(src, path, hcl.InitialPos)
		if diags.HasErrors() {
			return nil, errors.E(diags)
		}
		body = parsed.Body.(*hclsyntax.Body)
	}

	f := &file{
		path:         path,
		body:         body,
		locals:       map[string]*hclsyntax.Attribute{},
		calls:        map[string]struct{}{},
		notTemplates: notTemplates,
	}
	for _, block := range body.Blocks {
		switch block.Type {
		case "locals":
			for name, attr := range block.Body.Attributes {
				f.locals[name] = attr
			}
		case "include":
			f.includes = append(f.includes, block)
		case "terraform":
			f.terraform = append(f.terraform, block)
		case "dependency":
			f.dependency = append(f.dependency, block)
		case "dependencies":
			f.dependencies = append(f.dependencies, block)
		case "feature":
			f.features = append(f.features, block)
		}
	}

	for _, attr := range body.Attributes {
		f.collectAttrReads(attr, evaluatedToLoad(attr.Name), attr.Name == attrInputs)
	}
	for _, block := range body.Blocks {
		f.collectReads(block.Body, evaluatedToLoad(block.Type))
	}
	sort.SliceStable(f.reads, func(i, j int) bool {
		return f.reads[i].call.Range().Start.Byte < f.reads[j].call.Range().Start.Byte
	})
	return f, nil
}

// collectReads finds the calls to the functions that read or locate files in
// body, which is the one of a block, and in the blocks in it. loads tells if
// Terragrunt evaluates the block to load the configuration.
func (f *file) collectReads(body *hclsyntax.Body, loads bool) {
	for _, attr := range body.Attributes {
		f.collectAttrReads(attr, loads, false)
	}
	for _, block := range body.Blocks {
		f.collectReads(block.Body, loads)
	}
}

// collectAttrReads does what collectReads does for an attribute. inInputs
// tells that the attribute is inputs: its calls to mark_glob_as_read are
// not collected.
func (f *file) collectAttrReads(attr *hclsyntax.Attribute, loads, inInputs bool) {
	_ = hclsyntax.Walk(attr.Expr, &readCollector{file: f, attr: attr.Expr, loads: loads, inInputs: inInputs})
}

// attrInputs is the attribute of a configuration with the inputs of the
// module, which Terragrunt passes to OpenTofu and Terraform when it runs.
const attrInputs = "inputs"

// readCollector collects the function calls of the expression of an
// attribute.
type readCollector struct {
	file  *file
	attr  hclsyntax.Expression
	loads bool

	// inInputs is set when the expression is the one of the attribute
	// inputs.
	inInputs bool

	// fors are the for expressions around the node that is visited.
	fors []*hclsyntax.ForExpr

	// tries are the calls of try and can around the node that is visited.
	tries []*hclsyntax.FunctionCallExpr

	// tryFors are the for expressions around each call of try and can.
	tryFors map[*hclsyntax.FunctionCallExpr][]*hclsyntax.ForExpr
}

// Enter implements hclsyntax.Walker.
func (c *readCollector) Enter(node hclsyntax.Node) hcl.Diagnostics {
	switch node := node.(type) {
	case *hclsyntax.ForExpr:
		c.fors = append(c.fors, node)
	case *hclsyntax.FunctionCallExpr:
		c.file.calls[node.Name] = struct{}{}
		if node.Name == funcMarkGlobAsRead && !c.inInputs {
			c.file.globReads = append(c.file.globReads, node)
		}
		if isTry(node) {
			c.tries = append(c.tries, node)
			if c.tryFors == nil {
				c.tryFors = map[*hclsyntax.FunctionCallExpr][]*hclsyntax.ForExpr{}
			}
			c.tryFors[node] = slices.Clone(c.fors)
			break
		}
		if !isTrackedFunc(node.Name) && !rendersTemplate(node.Name) {
			break
		}
		read := readCall{
			call:   node,
			root:   c.attr,
			scoped: usesScopedVariable(node, c.fors),
			tries:  c.tryArgs(node),
			loads:  c.loads,
		}
		if read.scoped && len(c.fors) > 0 {
			// The variable is most likely the one of a for expression.
			read.root = c.fors[0]
		}
		c.file.reads = append(c.file.reads, read)
	}
	return nil
}

// Exit implements hclsyntax.Walker.
func (c *readCollector) Exit(node hclsyntax.Node) hcl.Diagnostics {
	switch node := node.(type) {
	case *hclsyntax.ForExpr:
		c.fors = c.fors[:len(c.fors)-1]
	case *hclsyntax.FunctionCallExpr:
		if isTry(node) {
			c.tries = c.tries[:len(c.tries)-1]
		}
	}
	return nil
}

// tryArgs returns the arguments of the calls of try and can around the node
// that is visited that hold the call.
func (c *readCollector) tryArgs(call *hclsyntax.FunctionCallExpr) []tryArg {
	var args []tryArg
	for _, try := range c.tries {
		for i, arg := range try.Args {
			if arg.Range().ContainsOffset(call.NameRange.Start.Byte) {
				args = append(args, tryArg{call: try, arg: i, fors: c.tryFors[try]})
				break
			}
		}
	}
	return args
}

// usesScopedVariable tells if the path of the call depends on a variable that
// is not one of the variables of a configuration. A variable of one of the
// for expressions around the call is scoped, even if it has the name of a
// variable of the configuration. The collection of a for expression is not in
// the scope of its variables.
func usesScopedVariable(call *hclsyntax.FunctionCallExpr, fors []*hclsyntax.ForExpr) bool {
	numArgs := pathArgs(call.Name)
	if rendersTemplate(call.Name) {
		// The variables of the template can give the paths that it reads.
		numArgs = len(call.Args)
	}
	for i := 0; i < len(call.Args) && i < numArgs; i++ {
		if isScoped(call.Args[i], call, fors) {
			return true
		}
	}
	return false
}

// isScoped tells if the argument expr of the call refers to a variable that
// is not one of the variables of a configuration, or to a variable of one of
// the for expressions around the call. Such an argument cannot be evaluated
// on its own. The collection of a for expression is not in the scope of its
// variables.
func isScoped(expr hclsyntax.Expression, call *hclsyntax.FunctionCallExpr, fors []*hclsyntax.ForExpr) bool {
	for _, traversal := range expr.Variables() {
		root := traversal.RootName()
		if _, ok := knownRoots[root]; !ok {
			return true
		}
		for _, forExpr := range fors {
			if forExpr.CollExpr.Range().ContainsOffset(call.NameRange.Start.Byte) {
				continue
			}
			if root == forExpr.KeyVar || root == forExpr.ValVar {
				return true
			}
		}
	}
	return false
}

// attr returns the attribute of the block with the given name, or nil.
func attr(block *hclsyntax.Block, name string) *hclsyntax.Attribute {
	return block.Body.Attributes[name]
}

// sortedAttrs returns the attributes of body in the order of the file.
func sortedAttrs(body *hclsyntax.Body) []*hclsyntax.Attribute {
	attrs := make([]*hclsyntax.Attribute, 0, len(body.Attributes))
	for _, attr := range body.Attributes {
		attrs = append(attrs, attr)
	}
	sort.Slice(attrs, func(i, j int) bool {
		return attrs[i].SrcRange.Start.Byte < attrs[j].SrcRange.Start.Byte
	})
	return attrs
}
