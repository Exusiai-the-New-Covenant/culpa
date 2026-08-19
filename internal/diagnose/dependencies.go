package diagnose

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

var dependencyMetadata = map[string]bool{
	"package.json": true, "package-lock.json": true, "npm-shrinkwrap.json": true,
	"pnpm-lock.yaml": true, "yarn.lock": true, "bun.lock": true, "bun.lockb": true,
	"pyproject.toml": true, "poetry.lock": true, "uv.lock": true,
	"Pipfile": true, "Pipfile.lock": true,
	"Cargo.toml": true, "Cargo.lock": true,
	"go.mod": true, "go.sum": true,
	"composer.json": true, "composer.lock": true,
	"Gemfile": true, "Gemfile.lock": true,
}

var sharedDependencyDirs = map[string]bool{
	"node_modules": true,
	".venv":        true,
	"venv":         true,
	"vendor":       true,
	"target":       true,
}

func sharedDependencyNote(changedFiles, linked []string, baselineRef string) string {
	var shared []string
	for _, path := range linked {
		if sharedDependencyDirs[filepath.Base(path)] {
			shared = append(shared, path)
		}
	}
	if len(shared) == 0 {
		return ""
	}

	var metadata []string
	for _, path := range changedFiles {
		base := filepath.Base(path)
		if dependencyMetadata[base] || strings.HasPrefix(base, "requirements") && strings.HasSuffix(base, ".txt") {
			metadata = append(metadata, path)
		}
	}
	if len(metadata) == 0 {
		return ""
	}

	sort.Strings(shared)
	sort.Strings(metadata)
	return fmt.Sprintf("Baseline %s shares %s from the working tree while dependency metadata changed (%s); dependency state may not represent the baseline.",
		baselineRef, strings.Join(shared, ", "), strings.Join(metadata, ", "))
}
