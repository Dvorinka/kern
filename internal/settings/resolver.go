package settings

import (
	"sync"
	"time"
)

// Override is a persisted explicit setting value supplied by the store.
// Plaintext Value is used only for non-secret settings during resolution;
// secret overrides pass Value="" and SecretSet=true.
type Override struct {
	Value     string
	SecretSet bool
	Revision  int64
	Source    string
	UpdatedAt *time.Time
}

// ResolvedSetting is the API-safe view of one setting with precedence metadata.
// Secret values are never populated in Value.
type ResolvedSetting struct {
	Key           string     `json:"key"`
	EnvVar        string     `json:"env_var"`
	Group         string     `json:"group"`
	Label         string     `json:"label"`
	Description   string     `json:"description"`
	Type          ValueType  `json:"type"`
	Default       string     `json:"default"`
	Value         string     `json:"value"`
	Secret        bool       `json:"secret"`
	SecretSet     bool       `json:"secret_set"`
	BootstrapOnly bool       `json:"bootstrap_only"`
	HotReload     bool       `json:"hot_reload"`
	Allowed       []string   `json:"allowed,omitempty"`
	Min           *int64     `json:"min,omitempty"`
	Max           *int64     `json:"max,omitempty"`
	Source        Source     `json:"source"`
	Revision      int64      `json:"revision"`
	Drift         bool       `json:"drift"`
	EnvPresent    bool       `json:"env_present"`
	UpdatedAt     *time.Time `json:"updated_at,omitempty"`
}

// Resolver caches resolved views briefly and invalidates on write.
type Resolver struct {
	mu      sync.Mutex
	ttl     time.Duration
	expires time.Time
	cached  []ResolvedSetting
	getenv  func(string) (string, bool)
}

func NewResolver(getenv func(string) (string, bool), ttl time.Duration) *Resolver {
	if ttl <= 0 {
		ttl = 15 * time.Second
	}
	return &Resolver{getenv: getenv, ttl: ttl}
}

func (r *Resolver) Invalidate() {
	r.mu.Lock()
	r.cached = nil
	r.expires = time.Time{}
	r.mu.Unlock()
}

// Resolve computes effective settings with precedence: override > env > default.
// envFile, when provided, is compared against persisted overrides to flag drift.
func (r *Resolver) Resolve(overrides map[string]Override, envFile map[string]string, useCache bool) []ResolvedSetting {
	now := time.Now()
	if useCache {
		r.mu.Lock()
		if r.cached != nil && now.Before(r.expires) {
			cp := make([]ResolvedSetting, len(r.cached))
			copy(cp, r.cached)
			r.mu.Unlock()
			return cp
		}
		r.mu.Unlock()
	}

	out := make([]ResolvedSetting, 0, len(registryEntries))
	for _, spec := range registryEntries {
		rs := ResolvedSetting{
			Key:           spec.Key,
			EnvVar:        spec.EnvVar,
			Group:         spec.Group,
			Label:         spec.Label,
			Description:   spec.Description,
			Type:          spec.Type,
			Default:       spec.Default,
			Secret:        spec.Secret,
			BootstrapOnly: spec.BootstrapOnly,
			HotReload:     spec.HotReload,
			Allowed:       spec.Allowed,
			Min:           spec.Min,
			Max:           spec.Max,
			Source:        SourceDefault,
		}
		envVal, envSet := "", false
		if r.getenv != nil {
			envVal, envSet = r.getenv(spec.EnvVar)
			if envSet && envVal != "" {
				rs.EnvPresent = true
			} else {
				envSet = false
			}
		}
		if ov, hasOv := overrides[spec.Key]; hasOv && !spec.BootstrapOnly {
			rs.Source = SourceOverride
			rs.Revision = ov.Revision
			rs.UpdatedAt = ov.UpdatedAt
			if spec.Secret {
				rs.SecretSet = ov.SecretSet
				if fv, ok := envFile[spec.EnvVar]; ok && ov.SecretSet && fv != "" && ov.Value != "" && fv != ov.Value {
					rs.Drift = true
				}
			} else {
				rs.Value = ov.Value
				if envFile != nil {
					if fv, ok := envFile[spec.EnvVar]; !ok || fv != ov.Value {
						rs.Drift = true
					}
				} else if envSet && envVal != ov.Value {
					rs.Drift = true
				}
			}
		} else if envSet {
			rs.Source = SourceEnv
			if spec.Secret {
				rs.SecretSet = true
			} else {
				rs.Value = envVal
			}
		} else {
			rs.Source = SourceDefault
			if !spec.Secret {
				rs.Value = spec.Default
			}
		}
		out = append(out, rs)
	}

	if useCache {
		r.mu.Lock()
		cp := make([]ResolvedSetting, len(out))
		copy(cp, out)
		r.cached = cp
		r.expires = now.Add(r.ttl)
		r.mu.Unlock()
	}
	return out
}
