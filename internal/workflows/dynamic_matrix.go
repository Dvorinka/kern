package workflows

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/dvorinka/kern/internal/expressions"
)

// DynamicMatrixSpec is the serialized template stored on a placeholder job row
// when strategy.matrix cannot be expanded at compile time (a whole
// ${{ fromJSON(needs.*.outputs.*) }} expression or a dynamic axis value).
// AdvanceRun evaluates it once its needs are terminal and replaces the
// placeholder with the compiled child jobs.
type DynamicMatrixSpec struct {
	JobID               string            `json:"job_id"`
	MatrixRaw           any               `json:"matrix_raw,omitempty"`
	MatrixExpr          string            `json:"matrix_expr,omitempty"`
	Job                 *Job              `json:"job"`
	WorkflowEnv         map[string]any    `json:"workflow_env,omitempty"`
	WorkflowDefaults    Defaults          `json:"workflow_defaults,omitempty"`
	WorkflowPermissions Permissions       `json:"workflow_permissions,omitempty"`
	DefaultImage        string            `json:"default_image,omitempty"`
	LabelImages         map[string]string `json:"label_images,omitempty"`
	// JobIDPrefix and KeyPrefix preserve caller prefixes when a reusable
	// workflow call wraps a dynamic-matrix job.
	JobIDPrefix string `json:"job_id_prefix,omitempty"`
	KeyPrefix   string `json:"key_prefix,omitempty"`
}

// Expression returns the raw matrix expression for diagnostics and metadata.
func (s *DynamicMatrixSpec) Expression() string {
	if s == nil {
		return ""
	}
	if s.MatrixExpr != "" {
		return s.MatrixExpr
	}
	if raw, ok := s.MatrixRaw.(string); ok {
		return strings.TrimSpace(raw)
	}
	b, err := json.Marshal(s.MatrixRaw)
	if err != nil {
		return ""
	}
	return string(b)
}

// ExpandDynamicMatrix decodes a stored spec and expands it against ctx.
func ExpandDynamicMatrix(raw []byte, ctx map[string]any) ([]JobPlan, error) {
	var spec DynamicMatrixSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return nil, fmt.Errorf("decode dynamic matrix spec: %w", err)
	}
	return spec.Expand(ctx)
}

// Expand evaluates the dynamic matrix against ctx (the job expression context
// including needs.*, github.*, inputs.* and vars.*) and returns one compiled
// JobPlan per combination.
func (s *DynamicMatrixSpec) Expand(ctx map[string]any) ([]JobPlan, error) {
	if s == nil || s.Job == nil {
		return nil, fmt.Errorf("dynamic matrix template is missing")
	}
	matrixVal, err := s.evaluatedMatrix(ctx)
	if err != nil {
		return nil, err
	}
	combos, err := expandEvaluatedMatrix(matrixVal)
	if err != nil {
		return nil, err
	}
	if len(combos) == 0 {
		return nil, fmt.Errorf("matrix expands to zero jobs")
	}

	wf := Workflow{
		Env:         s.WorkflowEnv,
		Defaults:    s.WorkflowDefaults,
		Permissions: s.WorkflowPermissions,
	}
	c := Compiler{DefaultImage: s.DefaultImage, LabelImages: s.LabelImages}
	out := make([]JobPlan, 0, len(combos))
	for _, combo := range combos {
		jp, err := compileJob(wf, s.JobID, s.Job, combo, c)
		if err != nil {
			return nil, err
		}
		if len(s.Job.Services) > 0 {
			services, err := compileRuntimeServices(s.Job.Services)
			if err != nil {
				return nil, err
			}
			jp.Services = services
		}
		if s.JobIDPrefix != "" {
			jp.JobID = s.JobIDPrefix + jp.JobID
		}
		if s.KeyPrefix != "" {
			jp.Key = s.KeyPrefix + jp.Key
			jp.Name = s.KeyPrefix + jp.Name
		}
		out = append(out, jp)
	}
	return out, nil
}

func (s *DynamicMatrixSpec) evaluatedMatrix(ctx map[string]any) (any, error) {
	if s.MatrixExpr != "" {
		v, ok, err := expressions.EvaluateWhole(s.MatrixExpr, ctx)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("strategy.matrix expression must be a single ${{ ... }} expression")
		}
		return v, nil
	}
	if s.MatrixRaw == nil {
		return nil, fmt.Errorf("dynamic matrix has no matrix value")
	}
	return evalMatrixValue(s.MatrixRaw, ctx)
}

func evalMatrixValue(v any, ctx map[string]any) (any, error) {
	switch t := v.(type) {
	case string:
		if !strings.Contains(t, "${{") {
			return t, nil
		}
		if ev, ok, err := expressions.EvaluateWhole(t, ctx); ok {
			if err != nil {
				return nil, err
			}
			return ev, nil
		}
		return expressions.Interpolate(t, ctx)
	case []any:
		out := make([]any, len(t))
		for i, el := range t {
			ev, err := evalMatrixValue(el, ctx)
			if err != nil {
				return nil, err
			}
			out[i] = ev
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, el := range t {
			ev, err := evalMatrixValue(el, ctx)
			if err != nil {
				return nil, err
			}
			out[k] = ev
		}
		return out, nil
	default:
		return v, nil
	}
}

func expandEvaluatedMatrix(v any) ([]map[string]any, error) {
	switch m := v.(type) {
	case map[string]any:
		return expandEvaluatedMatrixMap(m)
	case []any:
		if len(m) == 0 {
			return nil, fmt.Errorf("matrix expands to zero jobs")
		}
		if len(m) > maxMatrixJobs {
			return nil, fmt.Errorf("matrix expands to more than %d jobs", maxMatrixJobs)
		}
		allMaps, allScalars := true, true
		for _, el := range m {
			switch el.(type) {
			case map[string]any:
				allScalars = false
			case string, bool, float64, int, int64, nil:
				allMaps = false
			default:
				allMaps, allScalars = false, false
			}
		}
		if allMaps {
			combos := make([]map[string]any, 0, len(m))
			for _, el := range m {
				row := el.(map[string]any)
				clone := make(map[string]any, len(row))
				for k, val := range row {
					clone[k] = val
				}
				combos = append(combos, clone)
			}
			return combos, nil
		}
		if allScalars {
			// A bare JSON array of scalars becomes a single "value" axis so
			// dynamic matrix arrays remain usable without an object wrapper.
			dims := map[string][]any{"value": append([]any{}, m...)}
			return expandMatrixParts(dims, nil, nil)
		}
		return nil, fmt.Errorf("dynamic matrix array entries must be mappings or scalars")
	case nil:
		return nil, fmt.Errorf("dynamic matrix evaluated to null")
	default:
		return nil, fmt.Errorf("dynamic matrix must evaluate to a mapping or array, got %T", v)
	}
}

func expandEvaluatedMatrixMap(raw map[string]any) ([]map[string]any, error) {
	dims := map[string][]any{}
	var includes, excludes []map[string]any
	for key, v := range raw {
		switch key {
		case "include", "exclude":
			if v == nil {
				continue
			}
			list, ok := v.([]any)
			if !ok {
				return nil, fmt.Errorf("matrix.%s must be a list of mappings", key)
			}
			for _, item := range list {
				m, ok := item.(map[string]any)
				if !ok {
					return nil, fmt.Errorf("matrix.%s must be a list of mappings", key)
				}
				clone := make(map[string]any, len(m))
				for k, val := range m {
					clone[k] = val
				}
				if key == "include" {
					includes = append(includes, clone)
				} else {
					excludes = append(excludes, clone)
				}
			}
		default:
			list, ok := v.([]any)
			if !ok {
				return nil, fmt.Errorf("matrix.%s must be a list of values", key)
			}
			vals := append([]any{}, list...)
			sort.SliceStable(vals, func(i, j int) bool { return asString(vals[i]) < asString(vals[j]) })
			dims[key] = vals
		}
	}
	return expandMatrixParts(dims, includes, excludes)
}

func compileRuntimeServices(raw map[string]any) ([]ServicePlan, error) {
	d := &diagnostics{}
	names := sortedKeys(raw)
	out := make([]ServicePlan, 0, len(names))
	for _, name := range names {
		svc := raw[name]
		if err := validateService(name, svc); err != nil {
			return nil, err
		}
		out = append(out, compileService(d, "services."+name, name, svc))
	}
	return out, nil
}
