package api

import (
	"fmt"

	"gopkg.in/yaml.v3"

	"mcp-local-hub/internal/clients"
)

// parseManifestPorts leniently extracts the daemon ports declared by a
// manifest YAML. It uses a permissive yaml.Unmarshal (NOT config.ParseManifest,
// whose KnownFields(true) strict decode would reject a manifest with any
// unrecognized field) because the ONLY thing this scan needs is the set of
// `daemons[].port` values to avoid a port collision. A manifest that does not
// parse at all yields an error the caller treats as best-effort-skip.
func parseManifestPorts(raw string) ([]int, error) {
	var doc struct {
		Daemons []struct {
			Port int `yaml:"port"`
		} `yaml:"daemons"`
	}
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		return nil, err
	}
	ports := make([]int, 0, len(doc.Daemons))
	for _, d := range doc.Daemons {
		ports = append(ports, d.Port)
	}
	return ports, nil
}

// writeDirectEntry writes the exact remote HTTP entry supported by the client
// adapter. Other transports require the hub materialization path.
func writeDirectEntry(c clients.Client, entry *MarketplaceEntry) error {
	switch entry.Transport {
	case "http":
		if entry.URL == "" {
			return fmt.Errorf("catalog entry %q transport=http but url is empty", entry.ID)
		}
		return c.AddEntry(clients.MCPEntry{
			Name:    entry.ID,
			URL:     entry.URL,
			Headers: nil, // catalog http entries carry no headers; operator edits later
		})
	default:
		return fmt.Errorf("catalog entry %q transport %q is not supported by direct-mode install (http only; use hub mode for stdio)", entry.ID, entry.Transport)
	}
}
