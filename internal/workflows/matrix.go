package workflows

import (
	"fmt"
	"sort"
)

// expandMatrix expands strategy.matrix into concrete combinations. It supports
// include/exclude with GitHub's merge semantics and returns [nil] for non-matrix jobs.
func expandMatrix(job *Job) ([]map[string]any, error) {
	if job.Strategy == nil || len(job.Strategy.Matrix) == 0 {
		return []map[string]any{nil}, nil
	}

	dims := map[string][]any{}
	var includes, excludes []map[string]any
	for key, values := range job.Strategy.Matrix {
		switch key {
		case "include":
			for _, raw := range values {
				m, ok := raw.(map[string]any)
				if !ok {
					return nil, fmt.Errorf("matrix.include must be a list of mappings")
				}
				includes = append(includes, m)
			}
		case "exclude":
			for _, raw := range values {
				m, ok := raw.(map[string]any)
				if !ok {
					return nil, fmt.Errorf("matrix.exclude must be a list of mappings")
				}
				excludes = append(excludes, m)
			}
		default:
			// Sort scalar axis values for deterministic job ordering.
			vals := append([]any{}, values...)
			sort.SliceStable(vals, func(i, j int) bool { return asString(vals[i]) < asString(vals[j]) })
			dims[key] = vals
		}
	}
	return expandMatrixParts(dims, includes, excludes)
}

// expandMatrixParts expands axes plus include/exclude mappings into concrete
// combinations, enforcing maxMatrixJobs before allocating any Cartesian product.
func expandMatrixParts(dims map[string][]any, includes, excludes []map[string]any) ([]map[string]any, error) {
	dimKeys := sortedKeys(dims)
	total := int64(1)
	for _, key := range dimKeys {
		n := len(dims[key])
		if n == 0 {
			return nil, fmt.Errorf("matrix expands to zero jobs")
		}
		if total > int64(maxMatrixJobs)/int64(n) {
			return nil, fmt.Errorf("matrix expands to more than %d jobs", maxMatrixJobs)
		}
		total *= int64(n)
	}

	var combos []map[string]any
	if len(dimKeys) > 0 {
		combos = []map[string]any{{}}
		for _, key := range dimKeys {
			vals := dims[key]
			next := make([]map[string]any, 0, len(combos)*len(vals))
			for _, combo := range combos {
				for _, val := range vals {
					clone := make(map[string]any, len(combo)+1)
					for k, v := range combo {
						clone[k] = v
					}
					clone[key] = val
					next = append(next, clone)
				}
			}
			combos = next
		}
	}

	// Apply excludes: a combination is dropped when every key in the exclude matches.
	if len(excludes) > 0 {
		filtered := combos[:0]
		for _, combo := range combos {
			excluded := false
			for _, ex := range excludes {
				if matchesSubset(combo, ex) {
					excluded = true
					break
				}
			}
			if !excluded {
				filtered = append(filtered, combo)
			}
		}
		combos = filtered
	}

	// Apply includes like GitHub: an entry merges into every combination whose
	// dimension values match, adding any extra keys; if nothing matches it becomes
	// an additional combination.
	dimSet := map[string]bool{}
	for _, k := range dimKeys {
		dimSet[k] = true
	}
	for _, inc := range includes {
		matched := false
		for _, combo := range combos {
			if matchesDimensions(combo, inc, dimSet) {
				for k, v := range inc {
					combo[k] = v
				}
				matched = true
			}
		}
		if !matched {
			if len(combos) >= maxMatrixJobs {
				return nil, fmt.Errorf("matrix expands to more than %d jobs", maxMatrixJobs)
			}
			extra := make(map[string]any, len(inc))
			for k, v := range inc {
				extra[k] = v
			}
			combos = append(combos, extra)
		}
	}

	if len(combos) == 0 {
		return nil, fmt.Errorf("matrix expands to zero jobs")
	}
	if len(combos) > maxMatrixJobs {
		return nil, fmt.Errorf("matrix expands to %d jobs; the limit is %d", len(combos), maxMatrixJobs)
	}
	return combos, nil
}

// matchesSubset reports whether every key/value in subset exists in combo.
func matchesSubset(combo, subset map[string]any) bool {
	if len(subset) == 0 {
		return false
	}
	for k, v := range subset {
		cv, ok := combo[k]
		if !ok || asString(cv) != asString(v) {
			return false
		}
	}
	return true
}

// matchesDimensions reports whether the include entry agrees with combo on every
// key that is a real matrix dimension. Empty dims (include-only matrix) never match.
func matchesDimensions(combo, inc map[string]any, dims map[string]bool) bool {
	if len(dims) == 0 {
		return false
	}
	for k, v := range inc {
		if !dims[k] {
			continue
		}
		cv, ok := combo[k]
		if !ok || asString(cv) != asString(v) {
			return false
		}
	}
	return true
}
