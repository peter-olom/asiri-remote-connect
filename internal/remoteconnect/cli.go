package remoteconnect

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

var (
	Version = "dev"
	Commit  = "unknown"
)

func Main(args []string) int {
	return runCLI(args, os.Stdin, os.Stdout, os.Stderr)
}

func runCLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	code, err := execute(args, stdin, stdout, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "remote-connect: %v\n", err)
		return 1
	}
	return code
}

func execute(args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if len(args) == 0 {
		return 1, newError("a command is required: doctor, targets, resolve, associate, setup, connect, or version")
	}
	cwd, err := os.Getwd()
	if err != nil {
		return 1, newError("Could not resolve current directory: %v", err)
	}
	switch args[0] {
	case "version":
		fs := newFlagSet("version")
		if err := parseFlags(fs, args[1:]); err != nil {
			return 1, err
		}
		if fs.NArg() != 0 {
			return 1, newError("version does not accept arguments")
		}
		fmt.Fprintf(stdout, "remote-connect %s (%s)\n", Version, Commit)
		return 0, nil
	case "doctor":
		fs := newFlagSet("doctor")
		workspace := fs.String("workspace", "", "")
		selectedCWD := fs.String("cwd", cwd, "")
		operation := fs.String("operation", "all", "")
		jsonOutput := fs.Bool("json", false, "")
		if err := parseFlags(fs, args[1:]); err != nil {
			return 1, err
		}
		return commandDoctor(*workspace, *selectedCWD, *operation, *jsonOutput, stdout)
	case "targets":
		fs := newFlagSet("targets")
		workspace := fs.String("workspace", "", "")
		jsonOutput := fs.Bool("json", false, "")
		if err := parseFlags(fs, args[1:]); err != nil {
			return 1, err
		}
		return commandTargets(*workspace, *jsonOutput, stdout)
	case "resolve":
		fs := newFlagSet("resolve")
		workspace := fs.String("workspace", "", "")
		selectedCWD := fs.String("cwd", cwd, "")
		project := fs.String("project", "", "")
		environment := fs.String("environment", "", "")
		target := fs.String("target", "", "")
		jsonOutput := fs.Bool("json", false, "")
		if err := parseFlags(fs, args[1:]); err != nil {
			return 1, err
		}
		return commandResolve(*workspace, *selectedCWD, *project, *environment, *target, *jsonOutput, stdout)
	case "associate":
		fs := newFlagSet("associate")
		workspace := fs.String("workspace", "", "")
		selectedCWD := fs.String("cwd", cwd, "")
		target := fs.String("target", "", "")
		environment := fs.String("environment", "prod", "")
		projectID := fs.String("project-id", "", "")
		setDefault := fs.Bool("set-default", false, "")
		replace := fs.Bool("replace", false, "")
		noMarker := fs.Bool("no-marker", false, "")
		localOnly := fs.Bool("local-only", false, "")
		if err := parseFlags(fs, args[1:]); err != nil {
			return 1, err
		}
		if *target == "" {
			return 1, newError("--target is required")
		}
		return commandAssociate(associateOptions{
			workspace: *workspace, cwd: *selectedCWD, target: *target,
			environment: *environment, projectID: *projectID,
			setDefault: *setDefault, replace: *replace,
			writeProjectMarker: !*noMarker, localOnly: *localOnly,
		}, stdout)
	case "setup":
		fs := newFlagSet("setup")
		workspace := fs.String("workspace", "", "")
		selectedCWD := fs.String("cwd", cwd, "")
		target := fs.String("target", "", "")
		fromSSH := fs.String("from-ssh", "", "")
		host := fs.String("host", "", "")
		username := fs.String("username", "", "")
		port := fs.Int("port", 0, "")
		privateKey := fs.String("private-key", "", "")
		knownHosts := fs.String("known-hosts", "", "")
		acceptHostKey := fs.Bool("accept-host-key", false, "")
		environment := fs.String("environment", "prod", "")
		projectID := fs.String("project-id", "", "")
		setDefault := fs.Bool("set-default", false, "")
		replace := fs.Bool("replace", false, "")
		noMarker := fs.Bool("no-marker", false, "")
		noAssociate := fs.Bool("no-associate", false, "")
		noVerify := fs.Bool("no-verify", false, "")
		localOnly := fs.Bool("local-only", false, "")
		if err := parseFlags(fs, args[1:]); err != nil {
			return 1, err
		}
		if *target == "" {
			return 1, newError("--target is required")
		}
		return commandSetup(setupOptions{
			workspace: *workspace, cwd: *selectedCWD, target: *target,
			fromSSH: *fromSSH, host: *host, username: *username, port: *port,
			privateKey: *privateKey, knownHosts: *knownHosts,
			acceptHostKey: *acceptHostKey, environment: *environment,
			projectID: *projectID, setDefault: *setDefault, replace: *replace,
			noMarker: *noMarker, noAssociate: *noAssociate,
			noVerify: *noVerify, localOnly: *localOnly,
		}, stdout)
	case "connect":
		fs := newFlagSet("connect")
		workspace := fs.String("workspace", "", "")
		selectedCWD := fs.String("cwd", cwd, "")
		project := fs.String("project", "", "")
		environment := fs.String("environment", "", "")
		target := fs.String("target", "", "")
		if err := parseFlags(fs, args[1:]); err != nil {
			return 1, err
		}
		return commandConnect(*workspace, *selectedCWD, *project, *environment, *target, fs.Args(), stdin, stdout, stderr)
	case "_resolve":
		fs := newFlagSet("_resolve")
		selectedCWD := fs.String("cwd", "", "")
		project := fs.String("project", "", "")
		environment := fs.String("environment", "", "")
		if err := parseFlags(fs, args[1:]); err != nil {
			return 1, err
		}
		if *selectedCWD == "" {
			return 1, newError("--cwd is required")
		}
		return commandInternalResolve(*selectedCWD, *project, *environment, stdout)
	case "_update-map":
		fs := newFlagSet("_update-map")
		workspace := fs.String("workspace", "", "")
		projectID := fs.String("project-id", "", "")
		remote := fs.String("remote", "", "")
		environment := fs.String("environment", "", "")
		target := fs.String("target", "", "")
		setDefault := fs.Bool("set-default", false, "")
		replace := fs.Bool("replace", false, "")
		if err := parseFlags(fs, args[1:]); err != nil {
			return 1, err
		}
		if *workspace == "" || *projectID == "" || *environment == "" || *target == "" {
			return 1, newError("--workspace, --project-id, --environment, and --target are required")
		}
		return commandInternalUpdateMap(*workspace, *projectID, *remote, *environment, *target, *setDefault, *replace, stdout)
	case "_connect":
		sshArgs := args[1:]
		if len(sshArgs) > 0 && sshArgs[0] == "--" {
			sshArgs = sshArgs[1:]
		}
		return commandInternalConnect(sshArgs, stdin, stdout, stderr)
	case "_verify":
		return commandInternalVerify()
	default:
		return 1, newError("unknown command: %s", args[0])
	}
}

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

func parseFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		return newError("%v", err)
	}
	return nil
}

func doctorRequiredTools(operation string) ([]string, error) {
	switch operation {
	case "targets":
		return []string{"asiri"}, nil
	case "resolve", "associate":
		return []string{"asiri", "git"}, nil
	case "connect":
		return []string{"asiri"}, nil
	case "setup", "all":
		return []string{"asiri", "git"}, nil
	default:
		return nil, newError("unknown doctor operation: %s", operation)
	}
}

func commandDoctor(explicitWorkspace, cwd, operation string, jsonOutput bool, stdout io.Writer) (int, error) {
	status := map[string]any{}
	required, err := doctorRequiredTools(operation)
	if err != nil {
		return 1, err
	}
	requiredSet := map[string]bool{}
	for _, tool := range required {
		requiredSet[tool] = true
	}
	var missing []string
	for _, tool := range []string{"asiri", "git"} {
		_, err := lookPath(tool)
		available := err == nil
		status[tool] = available
		if requiredSet[tool] && !available {
			missing = append(missing, tool)
		}
	}
	if len(missing) > 0 {
		return 1, newError("Missing required commands: %s", strings.Join(missing, ", "))
	}
	workspace, err := selectWorkspace(explicitWorkspace)
	if err != nil {
		return 1, err
	}
	paths, err := metadataPaths(workspace)
	if err != nil {
		return 1, err
	}
	targets := targetFieldsFromPaths(paths)
	marker, _, markerErr := findMarker(cwd)
	if markerErr != nil {
		return 1, markerErr
	}
	identity := marker
	if status["git"] == true {
		remote, remoteErr := gitRemote(cwd)
		if remoteErr != nil {
			return 1, remoteErr
		}
		if identity == "" {
			identity = remote
		}
	}
	status["operation"] = operation
	status["workspace"] = workspace
	status["map"] = paths[mapPath]
	status["targets"] = len(targets)
	if identity == "" {
		status["projectIdentity"] = nil
	} else {
		status["projectIdentity"] = identity
	}
	if jsonOutput {
		return 0, writeJSON(stdout, status)
	}
	fmt.Fprintf(stdout, "Workspace: %s\n", workspace)
	mapState := "not configured"
	if paths[mapPath] {
		mapState = "ready"
	}
	fmt.Fprintf(stdout, "Remote Connect MAP: %s\n", mapState)
	fmt.Fprintf(stdout, "Targets: %d\n", len(targets))
	if identity == "" {
		identity = "not identified"
	}
	fmt.Fprintf(stdout, "Current project: %s\n", identity)
	return 0, nil
}

func commandTargets(explicitWorkspace string, jsonOutput bool, stdout io.Writer) (int, error) {
	workspace, err := selectWorkspace(explicitWorkspace)
	if err != nil {
		return 1, err
	}
	paths, err := metadataPaths(workspace)
	if err != nil {
		return 1, err
	}
	targets := targetFieldsFromPaths(paths)
	type targetStatus struct {
		Target string   `json:"target"`
		Ready  bool     `json:"ready"`
		Fields []string `json:"fields"`
	}
	items := make([]targetStatus, 0, len(targets))
	for _, target := range sortedTargets(targets) {
		fields := targets[target]
		items = append(items, targetStatus{Target: target, Ready: targetReady(fields), Fields: sortedFields(fields)})
	}
	if jsonOutput {
		return 0, writeJSON(stdout, map[string]any{"workspace": workspace, "targets": items})
	}
	fmt.Fprintf(stdout, "Workspace: %s\n", workspace)
	if len(items) == 0 {
		fmt.Fprintln(stdout, "No Remote Connect targets found.")
	}
	for _, item := range items {
		state := "incomplete"
		if item.Ready {
			state = "ready"
		}
		fmt.Fprintf(stdout, "%s\t%s\t%s\n", item.Target, state, strings.Join(item.Fields, ","))
	}
	return 0, nil
}

func commandResolve(explicitWorkspace, cwd, project, environment, target string, jsonOutput bool, stdout io.Writer) (int, error) {
	workspace, err := selectWorkspace(explicitWorkspace)
	if err != nil {
		return 1, err
	}
	result, err := resolveTarget(workspace, cwd, project, environment, target)
	if err != nil {
		return 1, err
	}
	if jsonOutput {
		var projectValue, environmentValue any
		if result.Project != "" {
			projectValue = result.Project
		}
		if result.Environment != "" {
			environmentValue = result.Environment
		}
		return 0, writeJSON(stdout, map[string]any{
			"workspace": result.Workspace, "project": projectValue,
			"environment": environmentValue, "target": result.Target,
		})
	}
	fmt.Fprintf(stdout, "Workspace: %s\n", result.Workspace)
	if result.Project != "" {
		fmt.Fprintf(stdout, "Project: %s\n", result.Project)
	}
	if result.Environment != "" {
		fmt.Fprintf(stdout, "Environment: %s\n", result.Environment)
	}
	fmt.Fprintf(stdout, "Target: %s\n", result.Target)
	return 0, nil
}

func commandAssociate(options associateOptions, stdout io.Writer) (int, error) {
	workspace, err := selectWorkspace(options.workspace)
	if err != nil {
		return 1, err
	}
	options.workspace = workspace
	result, err := associateProject(options)
	if err != nil {
		return 1, err
	}
	fmt.Fprintf(stdout, "Workspace: %s\n", result.Workspace)
	fmt.Fprintf(stdout, "Associated %s %s with %s.\n", result.Project, result.Environment, result.Target)
	return 0, nil
}

func commandSetup(options setupOptions, stdout io.Writer) (int, error) {
	result, err := setupTarget(options)
	if err != nil {
		return 1, err
	}
	for _, line := range formatSetupResult(result) {
		fmt.Fprintln(stdout, line)
	}
	return 0, nil
}

func commandConnect(explicitWorkspace, cwd, project, environment, target string, sshArgs []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	workspace, err := selectWorkspace(explicitWorkspace)
	if err != nil {
		return 1, err
	}
	resolved, err := resolveTarget(workspace, cwd, project, environment, target)
	if err != nil {
		return 1, err
	}
	if err := ensureLocalRecords(workspace, targetPrefix+resolved.Target+"/"); err != nil {
		return 1, err
	}
	paths, err := metadataPaths(workspace)
	if err != nil {
		return 1, err
	}
	if !targetReady(targetFieldsFromPaths(paths)[resolved.Target]) {
		return 1, newError("Target envelope is incomplete or missing: %s", resolved.Target)
	}
	executable, err := executablePath()
	if err != nil {
		return 1, err
	}
	command := []string{"asiri", "mount", "--workspace", workspace, "--agent", runtimeLabel, targetPrefix + resolved.Target, "--", executable, "_connect"}
	if len(sshArgs) > 0 {
		command = append(command, "--")
		command = append(command, sshArgs...)
	}
	return runAttached(command, stdin, stdout, stderr)
}

func commandInternalResolve(cwd, project, environment string, stdout io.Writer) (int, error) {
	directory := os.Getenv("ASIRI_SECRETS_DIR")
	if directory == "" {
		return 1, newError("MAP resolver must run inside asiri mount")
	}
	data, err := loadMapFile(filepath.Join(directory, "MAP"))
	if err != nil {
		return 1, err
	}
	result, err := resolveMap(data, cwd, project, environment)
	if err != nil {
		return 1, err
	}
	return 0, writeJSON(stdout, result)
}

func commandInternalUpdateMap(workspace, projectID, remote, environment, target string, setDefault, replace bool, stdout io.Writer) (int, error) {
	directory := os.Getenv("ASIRI_SECRETS_DIR")
	if directory == "" {
		return 1, newError("MAP updater must run inside asiri mount")
	}
	data, err := loadMapFile(filepath.Join(directory, "MAP"))
	if err != nil {
		return 1, err
	}
	original, err := compactMap(data)
	if err != nil {
		return 1, err
	}
	updated, err := updateMapData(data, projectID, remote, environment, target, setDefault, replace)
	if err != nil {
		return 1, err
	}
	current, err := compactMap(updated)
	if err != nil {
		return 1, err
	}
	if bytes.Equal(original, current) {
		fmt.Fprintln(stdout, "unchanged")
		return 0, nil
	}
	contents, err := prettyMap(updated)
	if err != nil {
		return 1, err
	}
	if _, err := runCommand([]string{"asiri", "rotate", "--workspace", workspace, mapPath, "--stdin"}, contents, true); err != nil {
		return 1, err
	}
	fmt.Fprintln(stdout, "changed")
	return 0, nil
}

func commandInternalConnect(sshArgs []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	directory := os.Getenv("ASIRI_SECRETS_DIR")
	if directory == "" {
		return 1, newError("SSH launcher must run inside asiri mount")
	}
	return runMountedSSH(directory, sshArgs, stdin, stdout, stderr)
}

func commandInternalVerify() (int, error) {
	directory := os.Getenv("ASIRI_SECRETS_DIR")
	if directory == "" {
		return 1, newError("SSH verifier must run inside asiri mount")
	}
	return runMountedSSH(directory, []string{"true"}, strings.NewReader(""), io.Discard, io.Discard)
}

func writeJSON(writer io.Writer, value any) error {
	encoder := json.NewEncoder(writer)
	if err := encoder.Encode(value); err != nil {
		return newError("Could not write JSON output: %v", err)
	}
	return nil
}
