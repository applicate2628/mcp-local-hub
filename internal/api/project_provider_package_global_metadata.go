package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"path"
	"strings"
	"unicode"
)

// globalProjectProviderMetadata is DATA read from the selected npm package.
// The caller separately owns filesystem confinement and currentness.
type globalProjectProviderMetadata struct {
	version    string
	binPath    string
	inspection *globalProjectProviderInspection
}

// An absent result is accepted only from a well-formed, problem-free npm
// listing. A separately observed filesystem absence is still required.
func parseGlobalProjectProviderList(raw []byte, exitCode int, packageName string) (version string, present bool, err error) {
	if exitCode != 0 && exitCode != 1 {
		return "", false, errors.New("PROJECT_PROVIDER_NPM_LIST_FAILED")
	}
	fields, err := projectProviderNPMObjectFields(raw)
	if err != nil {
		return "", false, errors.New("PROJECT_PROVIDER_NPM_LIST_INVALID")
	}
	if _, exists := fields["error"]; exists {
		return "", false, errors.New("PROJECT_PROVIDER_NPM_LIST_FAILED")
	}
	if rawProblems, exists := fields["problems"]; exists {
		var problems []json.RawMessage
		if bytes.Equal(bytes.TrimSpace(rawProblems), []byte("null")) || json.Unmarshal(rawProblems, &problems) != nil || len(problems) != 0 {
			return "", false, errors.New("PROJECT_PROVIDER_NPM_LIST_FAILED")
		}
	}
	if rawInvalid, exists := fields["invalid"]; exists {
		var invalid bool
		if bytes.Equal(bytes.TrimSpace(rawInvalid), []byte("null")) || json.Unmarshal(rawInvalid, &invalid) != nil || invalid {
			return "", false, errors.New("PROJECT_PROVIDER_NPM_LIST_FAILED")
		}
	}
	depsRaw, exists := fields["dependencies"]
	if !exists {
		if exitCode != 1 {
			return "", false, errors.New("PROJECT_PROVIDER_NPM_LIST_INVALID")
		}
		return "", false, nil
	}
	deps, err := projectProviderNPMObjectFields(depsRaw)
	if err != nil {
		return "", false, errors.New("PROJECT_PROVIDER_NPM_LIST_INVALID")
	}
	item, exists := deps[packageName]
	if !exists {
		if exitCode != 1 {
			return "", false, errors.New("PROJECT_PROVIDER_NPM_LIST_INVALID")
		}
		return "", false, nil
	}
	itemFields, err := projectProviderNPMObjectFields(item)
	if err != nil || json.Unmarshal(itemFields["version"], &version) != nil || version == "" || strings.IndexFunc(version, unicode.IsControl) >= 0 {
		return "", false, errors.New("PROJECT_PROVIDER_NPM_LIST_INVALID")
	}
	if _, exists := itemFields["problems"]; exists {
		return "", false, errors.New("PROJECT_PROVIDER_NPM_LIST_FAILED")
	}
	if exitCode != 0 {
		return "", false, errors.New("PROJECT_PROVIDER_NPM_LIST_FAILED")
	}
	return version, true, nil
}

func parseGlobalProjectProviderMetadata(raw []byte, packageName, binName string) (globalProjectProviderMetadata, error) {
	fields, err := projectProviderNPMObjectFields(raw)
	if err != nil {
		return globalProjectProviderMetadata{}, errors.New("PROJECT_PROVIDER_PACKAGE_METADATA_INVALID")
	}
	var name, version, bin string
	if json.Unmarshal(fields["name"], &name) != nil || name != packageName || json.Unmarshal(fields["version"], &version) != nil || version == "" || strings.IndexFunc(version, unicode.IsControl) >= 0 {
		return globalProjectProviderMetadata{}, errors.New("PROJECT_PROVIDER_PACKAGE_METADATA_INVALID")
	}
	if json.Unmarshal(fields["bin"], &bin) != nil {
		bins, binErr := projectProviderNPMObjectFields(fields["bin"])
		if binErr != nil || json.Unmarshal(bins[binName], &bin) != nil {
			return globalProjectProviderMetadata{}, errors.New("PROJECT_PROVIDER_BIN_INVALID")
		}
	} else {
		_, unscoped, scoped := strings.Cut(packageName, "/")
		if !scoped {
			unscoped = packageName
		}
		if unscoped != binName {
			return globalProjectProviderMetadata{}, errors.New("PROJECT_PROVIDER_BIN_INVALID")
		}
	}
	clean := path.Clean(bin)
	if bin == "" || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") || strings.ContainsAny(bin, "\\:\x00") {
		return globalProjectProviderMetadata{}, errors.New("PROJECT_PROVIDER_BIN_INVALID")
	}
	return globalProjectProviderMetadata{version: version, binPath: clean}, nil
}

// Reuse the strict member receiver. npm streams must also be one complete
// JSON value before their raw members can contribute to package identity.
func projectProviderNPMObjectFields(raw []byte) (map[string]json.RawMessage, error) {
	if !json.Valid(raw) {
		return nil, errors.New("invalid npm JSON document")
	}
	return marketplaceProviderObjectFields(raw)
}
