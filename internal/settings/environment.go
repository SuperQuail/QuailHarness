package settings

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/superquail/quailharness/runner/local"
)

// Environment contains only public settings. Credentials never belong in
// this document, which is returned to both authenticated windows.
type Environment struct {
	Trusted        []local.TrustedDirectory `json:"trusted"`
	Parallel       bool                     `json:"parallel"`
	WorkspaceLimit int                      `json:"workspaceLimit"`
	GlobalLimit    int                      `json:"globalLimit"`
	AutoDiscover   bool                     `json:"autoDiscover"`
	ExtraPath      []string                 `json:"extraPath"`
	Variables      map[string]string        `json:"variables"`
	Snapshots      bool                     `json:"snapshots"`
	IgnoreGit      bool                     `json:"ignoreGit"`
	MaxFileMiB     int                      `json:"maxFileMiB"`
}

var ErrEnvironment = errors.New("settings: invalid execution environment")

func DefaultEnvironment() *Environment {
	return &Environment{
		Trusted: []local.TrustedDirectory{}, Parallel: true, WorkspaceLimit: 4, GlobalLimit: 8,
		AutoDiscover: true, ExtraPath: []string{}, Variables: map[string]string{},
		Snapshots: true, IgnoreGit: true, MaxFileMiB: 64,
	}
}

// Distinguish omitted limits and switches from explicit zero/false values.
func (e *Environment) UnmarshalJSON(data []byte) error {
	type fields Environment
	v := fields(*DefaultEnvironment())
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&v); err != nil {
		return err
	}
	*e = Environment(v)
	return nil
}

func (e *Environment) clone() *Environment {
	if e == nil {
		return DefaultEnvironment()
	}
	v := *e
	v.Trusted = append([]local.TrustedDirectory{}, e.Trusted...)
	v.ExtraPath = append([]string{}, e.ExtraPath...)
	v.Variables = maps.Clone(e.Variables)
	if v.Variables == nil {
		v.Variables = map[string]string{}
	}
	return &v
}

func (e *Environment) LocalPreferences() local.Preferences {
	if e == nil {
		e = DefaultEnvironment()
	}
	return local.Preferences{
		Parallelism: local.Parallelism{Enabled: e.Parallel, WorkspaceLimit: e.WorkspaceLimit, GlobalLimit: e.GlobalLimit},
		Environment: local.EnvironmentConfig{
			Trusted:      slices.Clone(e.Trusted),
			AutoDiscover: e.AutoDiscover, ExtraPath: slices.Clone(e.ExtraPath), Variables: maps.Clone(e.Variables),
		},
		Checkpoints: local.CheckpointPolicy{
			Disabled: !e.Snapshots, IncludeGitIgnored: !e.IgnoreGit, MaxFileBytes: int64(e.MaxFileMiB) << 20,
		},
	}
}

func cleanEnvironment(e *Environment) (*Environment, error) {
	e = e.clone()
	if len(e.Trusted) > 64 || e.WorkspaceLimit < 1 || e.WorkspaceLimit > 32 || e.GlobalLimit < 1 || e.GlobalLimit > 64 ||
		e.MaxFileMiB < 1 || e.MaxFileMiB > 64 || len(e.ExtraPath) > 64 || len(e.Variables) > 64 ||
		local.ValidateEnvironment(e.LocalPreferences().Environment) != nil {
		return nil, ErrEnvironment
	}
	return e, nil
}

// LocalPreferences never touches disk, even during a concurrent settings save.
func (s *Store) LocalPreferences() local.Preferences {
	return s.environment.Load().LocalPreferences()
}
