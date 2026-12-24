package workflows

import (
	"fmt"
	"sort"
	"strings"
)

// DispatchInputError reports required workflow_dispatch inputs that were not
// supplied and have no declared default.
type DispatchInputError struct {
	Inputs []string
}

func (e *DispatchInputError) Error() string {
	if len(e.Inputs) == 1 {
		return fmt.Sprintf("required workflow_dispatch input %q was not supplied", e.Inputs[0])
	}
	return fmt.Sprintf("required workflow_dispatch inputs %s were not supplied",
		strings.Join(quoteAll(e.Inputs), ", "))
}

func quoteAll(names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = fmt.Sprintf("%q", n)
	}
	return out
}

// ResolveDispatchInputs copies supplied and fills any omitted declared
// on.workflow_dispatch.inputs.<name> with its default. Required inputs without
// a default produce a DispatchInputError.
func ResolveDispatchInputs(triggers map[string]any, supplied map[string]any) (map[string]any, error) {
	out := make(map[string]any, len(supplied))
	for k, v := range supplied {
		out[k] = v
	}
	dispatch, _ := triggers["workflow_dispatch"].(map[string]any)
	decls, _ := dispatch["inputs"].(map[string]any)
	if len(decls) == 0 {
		return out, nil
	}
	names := make([]string, 0, len(decls))
	for name := range decls {
		names = append(names, name)
	}
	sort.Strings(names)
	var missing []string
	for _, name := range names {
		if v, ok := out[name]; ok && v != nil {
			continue
		}
		decl, _ := decls[name].(map[string]any)
		if decl == nil {
			continue
		}
		if def, ok := decl["default"]; ok && def != nil {
			out[name] = def
			continue
		}
		if required, _ := decl["required"].(bool); required {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return nil, &DispatchInputError{Inputs: missing}
	}
	return out, nil
}
