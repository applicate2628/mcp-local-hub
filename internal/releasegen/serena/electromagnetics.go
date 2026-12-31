package main

import (
	"errors"
	"os"
	"path"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

const electromagneticsDescriptorPath = "servers/electromagnetics-mcp/release.yaml"

func loadElectromagneticsProjection(root string) (loadedProjection, error) {
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(electromagneticsDescriptorPath)))
	if err != nil {
		return loadedProjection{}, err
	}

	var release struct {
		SourceCommit string `yaml:"source_commit"`
	}
	if err := yaml.Unmarshal(data, &release); err != nil {
		return loadedProjection{}, err
	}
	if !commitPattern.MatchString(release.SourceCommit) {
		return loadedProjection{}, errors.New("electromagnetics source_commit must be a full Git commit ID")
	}
	source := "git+https://github.com/applicate2628/mcp-local-hub.git@" + release.SourceCommit + "#subdirectory=servers/electromagnetics-mcp"
	return loadedProjection{
		checkManifest: func(manifest target) error {
			serverID := path.Base(path.Dir(manifest.path))
			return checkRuntimeManifest(manifest.data, serverID, "uvx", "stdio-bridge", electromagneticsArgs(source, serverID))
		},
		generateManifest: func(manifest target) ([]byte, error) {
			serverID := path.Base(path.Dir(manifest.path))
			return generateRuntimeManifest(manifest.data, serverID, "uvx", "stdio-bridge", electromagneticsArgs(source, serverID))
		},
	}, nil
}

func electromagneticsArgs(source, serverID string) []string {
	return []string{"--from", source, "mcphub-" + serverID + "-mcp"}
}
