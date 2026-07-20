package remoteconnect

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

const markerName = ".remote-connect"

var (
	slugPattern      = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
	scpRemotePattern = regexp.MustCompile(`^(?:[^@/]+@)?([^:/]+):(.+)$`)
	windowsDrivePath = regexp.MustCompile(`^[A-Za-z]:[\\/]`)
)

func validateSlug(value, label string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if !slugPattern.MatchString(value) {
		return "", newError("%s must use lowercase letters, numbers, dots, underscores, or hyphens", label)
	}
	return value, nil
}

func validateScalar(value, label string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || strings.IndexFunc(value, func(r rune) bool { return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\v' || r == '\f' }) >= 0 {
		return "", newError("%s must be a non-empty value without whitespace", label)
	}
	if strings.HasPrefix(value, "-") {
		return "", newError("%s cannot start with a hyphen", label)
	}
	return value, nil
}

func validatePort(value string) (string, error) {
	if value == "" {
		return "", newError("SSH port must be between 1 and 65535")
	}
	port := 0
	for _, character := range value {
		if character < '0' || character > '9' {
			return "", newError("SSH port must be between 1 and 65535")
		}
		port = port*10 + int(character-'0')
		if port > 65535 {
			return "", newError("SSH port must be between 1 and 65535")
		}
	}
	if port < 1 {
		return "", newError("SSH port must be between 1 and 65535")
	}
	return value, nil
}

func normalizeGitRemote(remote string) (string, error) {
	value := strings.TrimSpace(remote)
	if value == "" {
		return "", newError("Git remote is empty")
	}
	if windowsDrivePath.MatchString(value) || strings.HasPrefix(value, `\\`) {
		return "", newError("Git remote is not a portable hosted URL")
	}

	var host, path string
	if strings.Contains(value, "://") {
		parsed, err := url.Parse(value)
		if err != nil || parsed.Hostname() == "" {
			return "", newError("Git remote does not contain a host")
		}
		host = strings.ToLower(parsed.Hostname())
		if parsed.Port() != "" {
			host += ":" + parsed.Port()
		}
		path = parsed.Path
	} else {
		matches := scpRemotePattern.FindStringSubmatch(value)
		if matches == nil {
			return "", newError("Git remote is not a portable hosted URL")
		}
		host = strings.ToLower(matches[1])
		path = matches[2]
	}

	path = strings.Trim(path, "/")
	if strings.HasSuffix(path, ".git") {
		path = strings.TrimSuffix(path, ".git")
	}
	if path == "" || strings.HasPrefix(path, "../") || strings.Contains(path, `\`) {
		return "", newError("Git remote does not contain a repository path")
	}
	return host + "/" + strings.ToLower(path), nil
}

func gitRoot(cwd string) (string, error) {
	result, err := runCommand([]string{"git", "-C", cwd, "rev-parse", "--show-toplevel"}, "", false)
	if err != nil {
		return "", err
	}
	if result.code != 0 || strings.TrimSpace(result.stdout) == "" {
		return "", nil
	}
	return filepath.Abs(strings.TrimSpace(result.stdout))
}

func gitRemote(cwd string) (string, error) {
	root, err := gitRoot(cwd)
	if err != nil || root == "" {
		return "", err
	}
	result, err := runCommand([]string{"git", "-C", root, "remote"}, "", false)
	if err != nil || result.code != 0 {
		return "", err
	}
	var names []string
	for _, line := range strings.Split(result.stdout, "\n") {
		if name := strings.TrimSpace(line); name != "" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return "", nil
	}
	name := names[0]
	for _, candidate := range names {
		if candidate == "origin" {
			name = candidate
			break
		}
	}
	result, err = runCommand([]string{"git", "-C", root, "remote", "get-url", name}, "", false)
	if err != nil || result.code != 0 || strings.TrimSpace(result.stdout) == "" {
		return "", err
	}
	normalized, normalizeErr := normalizeGitRemote(result.stdout)
	if normalizeErr != nil {
		return "", nil
	}
	return normalized, nil
}

func findMarker(cwd string) (string, string, error) {
	current, err := filepath.Abs(cwd)
	if err != nil {
		return "", "", newError("Could not resolve current directory: %v", err)
	}
	for {
		contents, readErr := os.ReadFile(filepath.Join(current, markerName))
		if readErr != nil {
			if !os.IsNotExist(readErr) {
				return "", current, newError("Could not read repository marker: %v", readErr)
			}
		} else {
			projectID, validateErr := validateSlug(string(contents), "Project ID")
			if validateErr != nil {
				return "", current, validateErr
			}
			return projectID, current, nil
		}
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		current = parent
	}
	return "", "", nil
}

func projectRoot(cwd string) (string, error) {
	root, err := gitRoot(cwd)
	if err != nil {
		return "", err
	}
	if root != "" {
		return root, nil
	}
	return filepath.Abs(cwd)
}

func projectIDFromRemote(remote string) (string, error) {
	parts := strings.Split(strings.TrimRight(remote, "/"), "/")
	name := parts[len(parts)-1]
	nonSlug := regexp.MustCompile(`[^a-z0-9._-]+`)
	candidate := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(name), "-"), "-._")
	return validateSlug(candidate, "Project ID")
}

func writeMarker(root, projectID string, replace bool) error {
	path := filepath.Join(root, markerName)
	contents, err := os.ReadFile(path)
	if err == nil {
		existing := strings.TrimSpace(string(contents))
		if existing == projectID {
			return nil
		}
		if !replace {
			return newError("Repository marker already names %s; use --replace to change it", existing)
		}
	} else if !os.IsNotExist(err) {
		return newError("Could not read repository marker: %v", err)
	}
	if err := os.WriteFile(path, []byte(projectID+"\n"), 0o666); err != nil {
		return newError("Could not write repository marker: %v", err)
	}
	return nil
}

func expandUser(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") || (runtime.GOOS == "windows" && strings.HasPrefix(path, `~\`)) {
		home, err := os.UserHomeDir()
		if err == nil {
			if path == "~" {
				return home
			}
			return filepath.Join(home, path[2:])
		}
	}
	return path
}
