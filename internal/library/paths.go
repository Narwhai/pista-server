// Package library owns canonical filesystem resolution for catalog media paths.
package library

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Resolver resolves stored catalog paths against explicitly configured roots.
type Resolver struct {
	roots      []string
	legacyRoot string
}

// NewResolver validates and canonicalizes the configured library roots. Roots
// must already exist; the runtime never creates or silently substitutes one.
func NewResolver(roots []string, legacyRoot string) (*Resolver, error) {
	if len(roots) == 0 {
		return nil, errors.New("at least one library root is required")
	}

	canonicalRoots := make([]string, 0, len(roots))
	seen := make(map[string]struct{}, len(roots))
	for _, root := range roots {
		canonical, err := canonicalExistingDirectory(root, "library root")
		if err != nil {
			return nil, err
		}
		if _, exists := seen[canonical]; exists {
			return nil, fmt.Errorf("duplicate library root %q", canonical)
		}
		for _, existing := range canonicalRoots {
			if containsPath(existing, canonical) || containsPath(canonical, existing) {
				return nil, fmt.Errorf("library roots overlap: %q and %q", existing, canonical)
			}
		}
		seen[canonical] = struct{}{}
		canonicalRoots = append(canonicalRoots, canonical)
	}
	sort.Strings(canonicalRoots)

	canonicalLegacyRoot := ""
	if legacyRoot != "" {
		var err error
		canonicalLegacyRoot, err = canonicalExistingDirectory(legacyRoot, "legacy path root")
		if err != nil {
			return nil, err
		}
	}

	return &Resolver{roots: canonicalRoots, legacyRoot: canonicalLegacyRoot}, nil
}

// Roots returns a defensive copy of the canonical roots.
func (r *Resolver) Roots() []string {
	roots := make([]string, len(r.roots))
	copy(roots, r.roots)
	return roots
}

// ResolveStored resolves an existing database path. Relative paths are only
// accepted when an explicit legacy root was configured.
func (r *Resolver) ResolveStored(stored string) (string, error) {
	if strings.TrimSpace(stored) == "" {
		return "", errors.New("stored media path is empty")
	}

	candidate := stored
	if !filepath.IsAbs(candidate) {
		if r.legacyRoot == "" {
			return "", fmt.Errorf("relative media path %q requires an explicit legacy path root", stored)
		}
		candidate = filepath.Join(r.legacyRoot, candidate)
	}
	return r.canonicalAllowedPath(candidate, false)
}

// NormalizeScanRoot validates an API scan path and returns its canonical form.
func (r *Resolver) NormalizeScanRoot(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("scan path must be absolute: %q", path)
	}
	canonical, err := r.canonicalAllowedPath(path, true)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return "", fmt.Errorf("stat scan path %q: %w", canonical, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("scan path is not a directory: %q", canonical)
	}
	return canonical, nil
}

// NormalizeMediaFile canonicalizes a discovered media file before it is stored.
func (r *Resolver) NormalizeMediaFile(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("media file path must be absolute: %q", path)
	}
	canonical, err := r.canonicalAllowedPath(path, true)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return "", fmt.Errorf("stat media file %q: %w", canonical, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("media path is not a regular file: %q", canonical)
	}
	return canonical, nil
}

// ResolveBrowseDirectory validates a directory browser path. An omitted path is
// unambiguous only when exactly one library root is configured.
func (r *Resolver) ResolveBrowseDirectory(path string) (string, error) {
	if path == "" {
		if len(r.roots) != 1 {
			return "", errors.New("path is required when multiple library roots are configured")
		}
		return r.roots[0], nil
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("browse path must be absolute: %q", path)
	}
	canonical, err := r.canonicalAllowedPath(path, true)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return "", fmt.Errorf("stat browse path %q: %w", canonical, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("browse path is not a directory: %q", canonical)
	}
	return canonical, nil
}

// Parent returns an allowed parent or an empty string at a configured root.
func (r *Resolver) Parent(path string) string {
	parent := filepath.Dir(path)
	if parent == path || !r.isAllowed(parent) {
		return ""
	}
	return parent
}

// Contains reports whether path is inside a configured library root.
func (r *Resolver) Contains(path string) bool {
	return r.isAllowed(filepath.Clean(path))
}

func (r *Resolver) canonicalAllowedPath(path string, resolveExistingSymlinks bool) (string, error) {
	canonical := filepath.Clean(path)
	if resolveExistingSymlinks {
		resolved, err := filepath.EvalSymlinks(canonical)
		if err != nil {
			return "", fmt.Errorf("resolve path %q: %w", canonical, err)
		}
		canonical = filepath.Clean(resolved)
	} else if resolved, err := filepath.EvalSymlinks(canonical); err == nil {
		canonical = filepath.Clean(resolved)
	}
	if !r.isAllowed(canonical) {
		return "", fmt.Errorf("path is outside configured library roots: %q", canonical)
	}
	return canonical, nil
}

func (r *Resolver) isAllowed(path string) bool {
	for _, root := range r.roots {
		if containsPath(root, path) {
			return true
		}
	}
	return false
}

func canonicalExistingDirectory(path string, label string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("%s is required", label)
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%s must be absolute: %q", label, path)
	}
	resolved, err := filepath.EvalSymlinks(filepath.Clean(path))
	if err != nil {
		return "", fmt.Errorf("resolve %s %q: %w", label, path, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("stat %s %q: %w", label, resolved, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory: %q", label, resolved)
	}
	return filepath.Clean(resolved), nil
}

func containsPath(root string, path string) bool {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return relative == "." || (relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)))
}
