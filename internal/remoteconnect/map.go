package remoteconnect

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
)

type projectMap map[string]map[string]any

type resolution struct {
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Target      string `json:"target"`
}

func validateMap(data any) (projectMap, error) {
	projects, ok := data.(map[string]any)
	if !ok {
		if typed, typedOK := data.(projectMap); typedOK {
			return validateTypedMap(typed)
		}
		return nil, newError("Remote Connect MAP must be a JSON object")
	}
	typed := make(projectMap, len(projects))
	for projectID, rawEntry := range projects {
		entry, ok := rawEntry.(map[string]any)
		if !ok {
			return nil, newError("MAP entry %s must be an object", projectID)
		}
		typed[projectID] = entry
	}
	return validateTypedMap(typed)
}

func validateTypedMap(data projectMap) (projectMap, error) {
	for projectID, entry := range data {
		if _, err := validateSlug(projectID, "Project ID"); err != nil {
			return nil, err
		}
		if entry == nil {
			return nil, newError("MAP entry %s must be an object", projectID)
		}
		remotesRaw, exists := entry["remotes"]
		if !exists {
			remotesRaw = []any{}
		}
		remotes, ok := remotesRaw.([]any)
		if !ok {
			if stringsValue, stringsOK := remotesRaw.([]string); stringsOK {
				remotes = make([]any, len(stringsValue))
				for index, value := range stringsValue {
					remotes[index] = value
				}
				entry["remotes"] = remotes
			} else {
				return nil, newError("MAP entry %s has invalid remotes", projectID)
			}
		}
		for _, remote := range remotes {
			if _, ok := remote.(string); !ok {
				return nil, newError("MAP entry %s has invalid remotes", projectID)
			}
		}

		environmentsRaw, exists := entry["environments"]
		if !exists {
			environmentsRaw = map[string]any{}
		}
		environments, ok := environmentsRaw.(map[string]any)
		if !ok {
			if stringsValue, stringsOK := environmentsRaw.(map[string]string); stringsOK {
				environments = make(map[string]any, len(stringsValue))
				for key, value := range stringsValue {
					environments[key] = value
				}
				entry["environments"] = environments
			} else {
				return nil, newError("MAP entry %s has invalid environments", projectID)
			}
		}
		for environment, rawTarget := range environments {
			target, ok := rawTarget.(string)
			if !ok {
				return nil, newError("MAP entry %s has invalid environments", projectID)
			}
			if _, err := validateSlug(environment, "Environment"); err != nil {
				return nil, err
			}
			if _, err := validateSlug(target, "Target"); err != nil {
				return nil, err
			}
		}
		if rawDefault, exists := entry["default"]; exists && rawDefault != nil {
			defaultEnvironment, ok := rawDefault.(string)
			if !ok {
				return nil, newError("MAP entry %s has invalid default environment", projectID)
			}
			if _, err := validateSlug(defaultEnvironment, "Default environment"); err != nil {
				return nil, err
			}
			if _, exists := environments[defaultEnvironment]; !exists {
				return nil, newError("MAP entry %s default is not present in environments", projectID)
			}
		}
	}
	return data, nil
}

func loadMapFile(path string) (projectMap, error) {
	contents, err := os.ReadFile(path)
	if err != nil {
		return nil, newError("Could not read Remote Connect MAP: %v", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(contents))
	var data any
	if err := decoder.Decode(&data); err != nil {
		return nil, newError("Could not read Remote Connect MAP: %v", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return nil, newError("Could not read Remote Connect MAP: multiple JSON values")
		}
		return nil, newError("Could not read Remote Connect MAP: %v", err)
	}
	return validateMap(data)
}

func resolveMap(data projectMap, cwd, project, environment string) (resolution, error) {
	markerID, _, err := findMarker(cwd)
	if err != nil {
		return resolution{}, err
	}
	remote := ""
	if project == "" {
		remote, err = gitRemote(cwd)
		if err != nil && markerID == "" {
			return resolution{}, err
		}
	}

	projectID := ""
	if project != "" {
		projectID, err = validateSlug(project, "Project ID")
		if err != nil {
			return resolution{}, err
		}
		if _, exists := data[projectID]; !exists {
			return resolution{}, newError("Project is not present in MAP: %s", projectID)
		}
	} else if remote != "" {
		var matches []string
		for candidate, entry := range data {
			for _, rawRemote := range entryRemotes(entry) {
				if rawRemote == remote {
					matches = append(matches, candidate)
					break
				}
			}
		}
		if len(matches) > 1 {
			return resolution{}, newError("Current Git remote matches multiple MAP projects")
		}
		if len(matches) == 1 {
			projectID = matches[0]
		} else if _, exists := data[markerID]; markerID != "" && exists {
			projectID = markerID
		} else {
			return resolution{}, newError("Current Git remote is not associated in MAP")
		}
	} else if _, exists := data[markerID]; markerID != "" && exists {
		projectID = markerID
	} else {
		return resolution{}, newError("Could not identify this project. Associate it or provide --project.")
	}

	entry := data[projectID]
	selectedEnvironment := environment
	if selectedEnvironment == "" {
		selectedEnvironment, _ = entry["default"].(string)
	}
	if selectedEnvironment == "" {
		return resolution{}, newError("Project %s has no default environment", projectID)
	}
	selectedEnvironment, err = validateSlug(selectedEnvironment, "Environment")
	if err != nil {
		return resolution{}, err
	}
	environments := entryEnvironments(entry)
	target, _ := environments[selectedEnvironment].(string)
	if target == "" {
		return resolution{}, newError("Project %s has no %s environment mapping", projectID, selectedEnvironment)
	}
	return resolution{Project: projectID, Environment: selectedEnvironment, Target: target}, nil
}

func updateMapData(data projectMap, projectID, remote, environment, target string, setDefault, replace bool) (projectMap, error) {
	if _, err := validateTypedMap(data); err != nil {
		return nil, err
	}
	var err error
	projectID, err = validateSlug(projectID, "Project ID")
	if err != nil {
		return nil, err
	}
	environment, err = validateSlug(environment, "Environment")
	if err != nil {
		return nil, err
	}
	target, err = validateSlug(target, "Target")
	if err != nil {
		return nil, err
	}
	entry, exists := data[projectID]
	if !exists {
		entry = map[string]any{
			"remotes":      []any{},
			"default":      environment,
			"environments": map[string]any{},
		}
		data[projectID] = entry
	}
	remotes := entryRemotes(entry)
	environments := entryEnvironments(entry)
	if environments == nil {
		environments = map[string]any{}
		entry["environments"] = environments
	}
	if existingTarget, _ := environments[environment].(string); existingTarget != "" && existingTarget != target && !replace {
		return nil, newError("%s %s already maps to %s; use --replace to change it", projectID, environment, existingTarget)
	}
	environments[environment] = target
	if remote != "" && !containsString(remotes, remote) {
		remotes = append(remotes, remote)
		sort.Strings(remotes)
	}
	entry["remotes"] = stringsToAny(remotes)
	if currentDefault, _ := entry["default"].(string); currentDefault == "" || setDefault {
		entry["default"] = environment
	}
	return validateTypedMap(data)
}

func entryRemotes(entry map[string]any) []string {
	raw, exists := entry["remotes"]
	if !exists {
		return []string{}
	}
	switch values := raw.(type) {
	case []any:
		result := make([]string, 0, len(values))
		for _, value := range values {
			if text, ok := value.(string); ok {
				result = append(result, text)
			}
		}
		return result
	case []string:
		return append([]string(nil), values...)
	default:
		return nil
	}
}

func entryEnvironments(entry map[string]any) map[string]any {
	raw, exists := entry["environments"]
	if !exists {
		return nil
	}
	if values, ok := raw.(map[string]any); ok {
		return values
	}
	return nil
}

func containsString(values []string, needle string) bool {
	for _, value := range values {
		if value == needle {
			return true
		}
	}
	return false
}

func stringsToAny(values []string) []any {
	result := make([]any, len(values))
	for index, value := range values {
		result[index] = value
	}
	return result
}

func compactMap(data projectMap) ([]byte, error) {
	contents, err := json.Marshal(data)
	if err != nil {
		return nil, newError("Could not encode Remote Connect MAP: %v", err)
	}
	return contents, nil
}

func prettyMap(data projectMap) (string, error) {
	contents, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return "", newError("Could not encode Remote Connect MAP: %v", err)
	}
	return fmt.Sprintf("%s\n", contents), nil
}
