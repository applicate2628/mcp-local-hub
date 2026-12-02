package api

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestPaperSearchCatalogsConstrainMCPToV1(t *testing.T) {
	want := []string{"--from", "paper-search-mcp==0.1.4", "--with", "fastmcp==3.4.12", "--with", "mcp==1.30.0", "python", "-m", "paper_search_mcp.server"}
	embedded, err := loadManifestYAMLEmbedFirst("paper-search-mcp")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := parseManifestForName("paper-search-mcp", embedded)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(manifest.BaseArgs, want) {
		t.Fatalf("embedded base_args = %#v, want %#v", manifest.BaseArgs, want)
	}
	legacy := append([]string(nil), want...)
	legacy[3], legacy[5] = "fastmcp==3.4.7", "mcp==1.29.0"
	for _, version := range []string{"v1", "v2", "v3"} {
		catalogPath := filepath.Join("..", "..", "marketplace", version, "catalog.json")
		expected := want
		if version == "v1" {
			expected = legacy
		}
		raw, err := os.ReadFile(catalogPath)
		if err != nil {
			t.Fatal(err)
		}
		catalog, err := ParseMarketplaceCatalog(raw)
		if err != nil {
			t.Fatal(err)
		}
		matches := 0
		for _, entry := range catalog.Entries {
			if entry.ID != "paper-search-mcp" {
				continue
			}
			if !reflect.DeepEqual(entry.Args, expected) {
				t.Fatalf("%s args = %#v, want %#v", catalogPath, entry.Args, expected)
			}
			matches++
		}
		if matches != 1 {
			t.Fatalf("%s matching entries = %d, want 1", catalogPath, matches)
		}
	}
}
