package agent

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func existingSourceID(spec EngineSpec) string { return coreMigrationSourceDigest(spec) }

// Managed base and shared instances already have an ownership and lifecycle
// mapping. An alias or a renamed service must not turn them into external input.
func isManagedCoreSource(spec EngineSpec) bool {
	if strings.HasPrefix(spec.Service, "qagent-") {
		return true
	}
	for _, path := range []string{spec.ConfigPath, spec.ConfigDirectory} {
		if path == "" {
			continue
		}
		if filepath.Clean(path) == managedCoreConfigurationRoot || pathWithin(path, managedCoreConfigurationRoot) {
			return true
		}
		if resolved, err := filepath.EvalSymlinks(path); err == nil && (resolved == managedCoreConfigurationRoot || pathWithin(resolved, managedCoreConfigurationRoot)) {
			return true
		}
	}
	return false
}

func (e *Executor) existingSources(engine core.Engine) []EngineSpec {
	e.specsMu.RLock()
	defer e.specsMu.RUnlock()
	return e.existingSourcesLocked(engine)
}

func (e *Executor) existingSourcesLocked(engine core.Engine) []EngineSpec {
	if e.ExistingDiscoveryIssues[engine] != "" {
		return nil
	}
	values := e.ExistingSources[engine]
	if len(values) == 0 {
		if value, ok := e.ExistingSpecs[engine]; ok {
			values = []EngineSpec{value}
		}
	}
	var sources []EngineSpec
	for _, value := range values {
		if !isManagedCoreSource(value) {
			sources = append(sources, value)
		}
	}
	return sources
}

func (e *Executor) LoadExistingCoreSources() error {
	if e.ExistingDiscoveryStatePath == "" {
		return nil
	}
	e.specsMu.Lock()
	defer e.specsMu.Unlock()
	sources, err := e.readExistingCoreSources(e.ExistingSpecs)
	if err == nil && sources != nil {
		e.ExistingSources = sources
	}
	return err
}

func (e *Executor) readExistingCoreSources(specs map[core.Engine]EngineSpec) (map[core.Engine][]EngineSpec, error) {
	state, err := loadExistingCoreDiscoveryState(e.ExistingDiscoveryStatePath, e.serviceManager())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sources := make(map[core.Engine][]EngineSpec)
	for engine, values := range state.Sources {
		// A manual mapping takes precedence over every automatic candidate.
		if value, ok := specs[engine]; ok && value.SourceContext == "" {
			sources[engine] = []EngineSpec{value}
			continue
		}
		for _, value := range values {
			spec := value.engineSpec()
			if err := validateExistingSpecPaths(engine, spec); err != nil {
				return nil, err
			}
			sources[engine] = append(sources[engine], spec)
		}
	}
	return sources, nil
}

func (e *Executor) RefreshDiscoveredSources(ctx context.Context, managed, manual map[core.Engine]EngineSpec) error {
	e.migrationMu.Lock()
	defer e.migrationMu.Unlock()
	specs, issues, err := RefreshExistingCoreDiscovery(ctx, e.ExistingDiscoveryStatePath, e.MigrationMarkerPrefix, managed, manual, e.serviceManager())
	if err != nil {
		return err
	}
	sources, err := e.readExistingCoreSources(specs)
	if err != nil {
		return err
	}
	// Refresh must not erase the startup validation error for an unsafe
	// explicit mapping merely because automatic discovery skips that engine.
	for engine, spec := range manual {
		if err := e.validateImportMapping(engine, spec); err != nil {
			issues[engine] = core.DiagnosticText(err.Error())
		}
	}
	e.specsMu.Lock()
	for engine := range e.completedMigrations {
		delete(specs, engine)
		delete(sources, engine)
		delete(issues, engine)
	}
	e.ExistingSpecs = specs
	e.ExistingSources = sources
	e.ExistingDiscoveryIssues = issues
	e.specsMu.Unlock()
	return nil
}

func (e *Executor) HasExistingDiscoveryIssues() bool {
	e.specsMu.RLock()
	defer e.specsMu.RUnlock()
	return len(e.ExistingDiscoveryIssues) != 0
}

// Called with mainOperationMu held so a background scan cannot race a main
// instance operation or queue behind one. An empty engine refreshes any issue.
func (e *Executor) refreshExistingDiscoveryIssues(parent context.Context, engine core.Engine) bool {
	if e.RefreshExistingSources == nil || parent.Err() != nil {
		return false
	}
	e.specsMu.RLock()
	before := maps.Clone(e.ExistingDiscoveryIssues)
	e.specsMu.RUnlock()
	if len(before) == 0 || (engine != "" && before[engine] == "") {
		return false
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	if err := e.RefreshExistingSources(ctx); err != nil {
		slog.Warn("refresh existing core discovery", "error", core.DiagnosticText(err.Error()))
		return false
	}
	e.specsMu.RLock()
	defer e.specsMu.RUnlock()
	return !maps.Equal(before, e.ExistingDiscoveryIssues)
}
