package remoteconnect

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	mapPath      = "remote-connect/MAP"
	runtimeLabel = "remote-connect"
	targetPrefix = "remote-connect/"
)

var (
	requiredFields = map[string]bool{"USERNAME": true, "PRIVATE_KEY": true, "KNOWN_HOSTS": true}
	addressFields  = map[string]bool{"HOST": true, "IP": true}
	optionalFields = map[string]bool{"PORT": true}
)

type metadataRow struct {
	workspace string
	path      string
	state     string
}

func workspaceRows(output string) [][2]string {
	var rows [][2]string
	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "WORKSPACE") {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) == 0 {
			continue
		}
		alias := ""
		if len(parts) >= 2 && parts[1] != "-" {
			alias = parts[1]
		}
		rows = append(rows, [2]string{parts[0], alias})
	}
	return rows
}

func selectWorkspace(explicit string) (string, error) {
	if _, err := requireTool("asiri"); err != nil {
		return "", err
	}
	result, err := runCommand([]string{"asiri", "workspace", "list"}, "", true)
	if err != nil {
		return "", err
	}
	rows := workspaceRows(result.stdout)
	if len(rows) == 0 {
		return "", newError("No Asiri workspace is available. Set up Asiri or create a workspace first.")
	}
	if explicit != "" {
		for _, row := range rows {
			if explicit == row[0] || explicit == row[1] {
				return explicit, nil
			}
		}
		return "", newError("Asiri workspace is not visible: %s", explicit)
	}
	return rows[0][0], nil
}

func listMetadata(workspace string) ([]metadataRow, error) {
	result, err := runCommand([]string{"asiri", "list", "--workspace", workspace, "remote-connect"}, "", true)
	if err != nil {
		return nil, err
	}
	var rows []metadataRow
	for _, rawLine := range strings.Split(result.stdout, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "WORKSPACE") || strings.HasPrefix(line, "No secrets") || strings.HasPrefix(line, "Next:") {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) < 7 || !strings.HasPrefix(parts[1], targetPrefix) {
			continue
		}
		rows = append(rows, metadataRow{workspace: parts[0], path: parts[1], state: parts[4]})
	}
	return rows, nil
}

func metadataPaths(workspace string) (map[string]bool, error) {
	rows, err := listMetadata(workspace)
	if err != nil {
		return nil, err
	}
	paths := make(map[string]bool, len(rows))
	for _, row := range rows {
		paths[row.path] = true
	}
	return paths, nil
}

func targetFieldsFromPaths(paths map[string]bool) map[string]map[string]bool {
	targets := map[string]map[string]bool{}
	for path := range paths {
		parts := strings.Split(path, "/")
		if len(parts) != 3 || parts[0] != "remote-connect" || parts[1] == "MAP" {
			continue
		}
		if targets[parts[1]] == nil {
			targets[parts[1]] = map[string]bool{}
		}
		targets[parts[1]][parts[2]] = true
	}
	return targets
}

func targetReady(fields map[string]bool) bool {
	for field := range requiredFields {
		if !fields[field] {
			return false
		}
	}
	return fields["HOST"] || fields["IP"]
}

func ensureLocalRecords(workspace, prefix string) error {
	rows, err := listMetadata(workspace)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if strings.HasPrefix(row.path, prefix) && strings.HasPrefix(row.state, "remote-only") {
			_, err := runCommand([]string{"asiri", "pull", "--workspace", workspace}, "", true)
			return err
		}
	}
	return nil
}

func grantMount(workspace, path string) error {
	result, err := runCommand([]string{"asiri", "policy", "list", "--workspace", workspace}, "", true)
	if err != nil {
		return err
	}
	suffix := "/" + path
	for _, line := range strings.Split(result.stdout, "\n") {
		parts := strings.Fields(line)
		if len(parts) >= 5 && parts[1] == runtimeLabel && strings.HasSuffix(parts[2], suffix) {
			for _, permission := range strings.Split(parts[3], ",") {
				if permission == "mount" {
					return nil
				}
			}
		}
	}
	_, err = runCommand([]string{"asiri", "grant", "--workspace", workspace, runtimeLabel, path, "--mount"}, "", true)
	return err
}

func addSecretStdin(workspace, path, value string) error {
	_, err := runCommand([]string{"asiri", "add", "--workspace", workspace, path, "--stdin"}, value, true)
	return err
}

func addSecretFile(workspace, path, valueFile string) error {
	info, err := os.Stat(valueFile)
	if err != nil || !info.Mode().IsRegular() {
		return newError("Secret input file does not exist: %s", valueFile)
	}
	_, err = runCommand([]string{"asiri", "add", "--workspace", workspace, path, "--value-file", valueFile}, "", true)
	return err
}

func ensureMap(workspace string) error {
	rows, err := listMetadata(workspace)
	if err != nil {
		return err
	}
	var mapRow *metadataRow
	for index := range rows {
		if rows[index].path == mapPath {
			mapRow = &rows[index]
			break
		}
	}
	if mapRow != nil && (strings.HasPrefix(mapRow.state, "remote-only") || strings.HasPrefix(mapRow.state, "synced")) {
		if _, err := runCommand([]string{"asiri", "pull", "--workspace", workspace}, "", true); err != nil {
			return err
		}
		rows, err = listMetadata(workspace)
		if err != nil {
			return err
		}
		mapRow = nil
		for index := range rows {
			if rows[index].path == mapPath {
				mapRow = &rows[index]
				break
			}
		}
	}
	if mapRow == nil {
		temp, err := os.CreateTemp("", "remote-connect-map-*")
		if err != nil {
			return newError("Could not create Remote Connect MAP: %v", err)
		}
		name := temp.Name()
		defer os.Remove(name)
		if err := temp.Chmod(0o600); err != nil {
			temp.Close()
			return newError("Could not secure Remote Connect MAP: %v", err)
		}
		if _, err := temp.WriteString("{}\n"); err != nil {
			temp.Close()
			return newError("Could not create Remote Connect MAP: %v", err)
		}
		if err := temp.Close(); err != nil {
			return newError("Could not create Remote Connect MAP: %v", err)
		}
		if _, err := runCommand([]string{"asiri", "add", "--workspace", workspace, mapPath, "--value-file", name}, "", true); err != nil {
			return err
		}
	}
	return grantMount(workspace, mapPath)
}

func mountedInternalCommand(workspace string, internalArgs []string) ([]string, error) {
	executable, err := executablePath()
	if err != nil {
		return nil, err
	}
	command := []string{"asiri", "mount", "--workspace", workspace, "--agent", runtimeLabel, mapPath, "--", executable}
	return append(command, internalArgs...), nil
}

type targetResolution struct {
	Workspace   string `json:"workspace"`
	Project     string `json:"project,omitempty"`
	Environment string `json:"environment,omitempty"`
	Target      string `json:"target"`
}

func resolveTarget(workspace, cwd, project, environment, target string) (targetResolution, error) {
	if target != "" {
		validated, err := validateSlug(target, "Target")
		if err != nil {
			return targetResolution{}, err
		}
		return targetResolution{Workspace: workspace, Project: project, Environment: environment, Target: validated}, nil
	}
	paths, err := metadataPaths(workspace)
	if err != nil {
		return targetResolution{}, err
	}
	if !paths[mapPath] {
		return targetResolution{}, newError("Remote Connect MAP is not configured in this workspace")
	}
	if err := ensureLocalRecords(workspace, mapPath); err != nil {
		return targetResolution{}, err
	}
	arguments := []string{"_resolve", "--cwd", cwd}
	if project != "" {
		arguments = append(arguments, "--project", project)
	}
	if environment != "" {
		arguments = append(arguments, "--environment", environment)
	}
	command, err := mountedInternalCommand(workspace, arguments)
	if err != nil {
		return targetResolution{}, err
	}
	result, err := runCommand(command, "", true)
	if err != nil {
		return targetResolution{}, err
	}
	var resolved resolution
	if err := json.Unmarshal([]byte(result.stdout), &resolved); err != nil {
		return targetResolution{}, newError("Remote Connect MAP resolver returned invalid output")
	}
	return targetResolution{Workspace: workspace, Project: resolved.Project, Environment: resolved.Environment, Target: resolved.Target}, nil
}

type associateOptions struct {
	workspace          string
	cwd                string
	target             string
	environment        string
	projectID          string
	setDefault         bool
	replace            bool
	writeProjectMarker bool
	localOnly          bool
}

func associateProject(options associateOptions) (targetResolution, error) {
	target, err := validateSlug(options.target, "Target")
	if err != nil {
		return targetResolution{}, err
	}
	environment, err := validateSlug(options.environment, "Environment")
	if err != nil {
		return targetResolution{}, err
	}
	paths, err := metadataPaths(options.workspace)
	if err != nil {
		return targetResolution{}, err
	}
	fields := targetFieldsFromPaths(paths)[target]
	if !targetReady(fields) {
		return targetResolution{}, newError("Target envelope is incomplete or missing: %s", target)
	}
	remote, err := gitRemote(options.cwd)
	if err != nil {
		return targetResolution{}, err
	}
	markerID, _, err := findMarker(options.cwd)
	if err != nil {
		return targetResolution{}, err
	}
	selectedProject := options.projectID
	if selectedProject == "" {
		selectedProject = markerID
	}
	if selectedProject == "" && remote != "" {
		selectedProject, err = projectIDFromRemote(remote)
		if err != nil {
			return targetResolution{}, err
		}
	}
	if selectedProject == "" {
		return targetResolution{}, newError("Provide --project-id when associating a directory without a Git remote")
	}
	selectedProject, err = validateSlug(selectedProject, "Project ID")
	if err != nil {
		return targetResolution{}, err
	}
	root, err := projectRoot(options.cwd)
	if err != nil {
		return targetResolution{}, err
	}
	markerPath := filepath.Join(root, markerName)
	if options.writeProjectMarker {
		if contents, readErr := os.ReadFile(markerPath); readErr == nil {
			existing := strings.TrimSpace(string(contents))
			if existing != selectedProject && !options.replace {
				return targetResolution{}, newError("Repository marker already names %s; use --replace to change it", existing)
			}
		}
	}
	if err := ensureMap(options.workspace); err != nil {
		return targetResolution{}, err
	}
	arguments := []string{"_update-map", "--workspace", options.workspace, "--project-id", selectedProject, "--environment", environment, "--target", target}
	if remote != "" {
		arguments = append(arguments, "--remote", remote)
	}
	if options.setDefault {
		arguments = append(arguments, "--set-default")
	}
	if options.replace {
		arguments = append(arguments, "--replace")
	}
	command, err := mountedInternalCommand(options.workspace, arguments)
	if err != nil {
		return targetResolution{}, err
	}
	result, err := runCommand(command, "", true)
	if err != nil {
		return targetResolution{}, err
	}
	status := strings.TrimSpace(result.stdout)
	if status != "changed" && status != "unchanged" {
		return targetResolution{}, newError("MAP updater returned an invalid status")
	}
	if status == "changed" && !options.localOnly {
		if _, err := runCommand([]string{"asiri", "push", "--workspace", options.workspace, "--secret", mapPath, "--yes"}, "", true); err != nil {
			return targetResolution{}, err
		}
	}
	if options.writeProjectMarker {
		if err := writeMarker(root, selectedProject, options.replace); err != nil {
			return targetResolution{}, err
		}
	}
	return targetResolution{Workspace: options.workspace, Project: selectedProject, Environment: environment, Target: target}, nil
}

func recognizedTargetFields(fields map[string]bool) []string {
	var result []string
	for field := range fields {
		if requiredFields[field] || addressFields[field] || optionalFields[field] {
			result = append(result, field)
		}
	}
	sort.Strings(result)
	return result
}
