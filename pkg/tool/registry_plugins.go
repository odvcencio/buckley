package tool

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"m31labs.dev/buckley/pkg/tool/external"
)

// LoadExternal loads external plugin tools from a directory
func (r *Registry) LoadExternal(pluginDir string) error {
	tools, err := external.DiscoverPlugins(pluginDir)
	if err != nil {
		return fmt.Errorf("failed to discover plugins in %s: %w", pluginDir, err)
	}

	for _, tool := range tools {
		r.Register(tool)
	}

	return nil
}

// LoadExternalFromMultipleDirs loads external plugins from multiple directories
func (r *Registry) LoadExternalFromMultipleDirs(dirs []string) error {
	tools, err := external.DiscoverFromMultipleDirs(dirs)
	if err != nil {
		return fmt.Errorf("failed to discover plugins: %w", err)
	}

	for _, tool := range tools {
		r.Register(tool)
	}

	return nil
}

// LoadDefaultPlugins loads plugins from standard locations
func (r *Registry) LoadDefaultPlugins() error {
	return r.LoadExternalFromMultipleDirs(defaultPluginDirs())
}

// UserPluginDirs returns user-level plugin directories outside any repository.
func UserPluginDirs() []string {
	homeDir, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(homeDir) == "" {
		return nil
	}
	return []string{filepath.Join(homeDir, ".buckley", "plugins")}
}

// ProjectPluginDirs returns repository-local plugin directories for workDir.
// Callers must gate these on explicit project trust before auto-loading.
func ProjectPluginDirs(workDir string) []string {
	workDir = strings.TrimSpace(workDir)
	if workDir == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return nil
		}
		workDir = cwd
	}
	return []string{
		filepath.Join(workDir, ".buckley", "plugins"),
		filepath.Join(workDir, "plugins"),
	}
}

// defaultPluginDirs returns the standard plugin locations: user
// (~/.buckley/plugins), project (./.buckley/plugins), and built-in
// (./plugins).
func defaultPluginDirs() []string {
	dirs := append([]string{}, UserPluginDirs()...)
	dirs = append(dirs, ProjectPluginDirs("")...)
	return dirs
}
