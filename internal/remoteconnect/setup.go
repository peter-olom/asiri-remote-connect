package remoteconnect

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type setupOptions struct {
	workspace     string
	target        string
	fromSSH       string
	host          string
	username      string
	port          int
	privateKey    string
	knownHosts    string
	acceptHostKey bool
	environment   string
	projectID     string
	setDefault    bool
	replace       bool
	noMarker      bool
	noAssociate   bool
	noVerify      bool
	localOnly     bool
	cwd           string
}

func setupTarget(options setupOptions) (targetResolution, error) {
	workspace, err := selectWorkspace(options.workspace)
	if err != nil {
		return targetResolution{}, err
	}
	target, err := validateSlug(options.target, "Target")
	if err != nil {
		return targetResolution{}, err
	}
	if err := ensureLocalRecords(workspace, targetPrefix+target+"/"); err != nil {
		return targetResolution{}, err
	}
	paths, err := metadataPaths(workspace)
	if err != nil {
		return targetResolution{}, err
	}
	fields := targetFieldsFromPaths(paths)[target]
	if fields == nil {
		fields = map[string]bool{}
	}
	missingCore := !fields["USERNAME"] || !fields["PRIVATE_KEY"] || !(fields["HOST"] || fields["IP"])
	missingKnownHosts := !fields["KNOWN_HOSTS"]

	source := sshSource{}
	hasSource := false
	knownHostsText := ""
	if options.fromSSH != "" && (missingCore || missingKnownHosts) {
		source, err = parseSSHConfig(options.fromSSH)
		if err != nil {
			return targetResolution{}, err
		}
		hasSource = true
	} else if missingCore {
		if options.host == "" || options.username == "" || options.privateKey == "" {
			return targetResolution{}, newError("Missing target fields. Provide --from-ssh or --host, --username, and --private-key.")
		}
		port := options.port
		if port == 0 {
			port = 22
		}
		privateKey, absErr := filepath.Abs(expandUser(options.privateKey))
		if absErr != nil {
			return targetResolution{}, newError("Resolved SSH private key does not exist")
		}
		source = sshSource{host: options.host, username: options.username, port: strconv.Itoa(port), privateKey: privateKey}
		hasSource = true
	}
	if hasSource {
		source.host, err = validateScalar(source.host, "SSH host")
		if err != nil {
			return targetResolution{}, err
		}
		source.username, err = validateScalar(source.username, "SSH username")
		if err != nil {
			return targetResolution{}, err
		}
		source.port, err = validatePort(source.port)
		if err != nil {
			return targetResolution{}, err
		}
		info, statErr := os.Stat(source.privateKey)
		if statErr != nil || !info.Mode().IsRegular() {
			return targetResolution{}, newError("Resolved SSH private key does not exist")
		}
		if _, signerErr := privateKeySigner(source.privateKey); signerErr != nil {
			return targetResolution{}, signerErr
		}
	}

	if missingKnownHosts {
		if options.knownHosts != "" {
			knownHostsPath, absErr := filepath.Abs(expandUser(options.knownHosts))
			if absErr != nil {
				return targetResolution{}, newError("Known-hosts file does not exist")
			}
			info, statErr := os.Stat(knownHostsPath)
			if statErr != nil || !info.Mode().IsRegular() {
				return targetResolution{}, newError("Known-hosts file does not exist")
			}
			contents, readErr := os.ReadFile(knownHostsPath)
			if readErr != nil {
				return targetResolution{}, newError("Could not read known-hosts file: %v", readErr)
			}
			knownHostsText = string(contents)
		} else if hasSource {
			knownHostsText, err = findKnownHosts(source.host, source.port, source.knownHostsFiles...)
			if err != nil {
				return targetResolution{}, err
			}
			if knownHostsText == "" {
				scanned, scanErr := retrieveHostKeys(source.host, source.port)
				if scanErr != nil {
					return targetResolution{}, scanErr
				}
				fingerprints, fingerprintErr := hostKeyFingerprints(scanned)
				if fingerprintErr != nil {
					return targetResolution{}, fingerprintErr
				}
				if !options.acceptHostKey {
					return targetResolution{}, newError("SSH host key is not trusted yet. Retrieved fingerprint(s): %s. Ask the user to verify them or approve trust on first use, then rerun with --accept-host-key.", strings.Join(fingerprints, ", "))
				}
				knownHostsText = scanned
			}
		}
		if strings.TrimSpace(knownHostsText) == "" {
			return targetResolution{}, newError("An SSH known-hosts entry is required")
		}
	}

	if hasSource {
		if !fields["HOST"] && !fields["IP"] {
			if err := addSecretStdin(workspace, targetPrefix+target+"/HOST", source.host); err != nil {
				return targetResolution{}, err
			}
			fields["HOST"] = true
		}
		if !fields["USERNAME"] {
			if err := addSecretStdin(workspace, targetPrefix+target+"/USERNAME", source.username); err != nil {
				return targetResolution{}, err
			}
			fields["USERNAME"] = true
		}
		if !fields["PORT"] {
			if err := addSecretStdin(workspace, targetPrefix+target+"/PORT", source.port); err != nil {
				return targetResolution{}, err
			}
			fields["PORT"] = true
		}
		if !fields["PRIVATE_KEY"] {
			if err := addSecretFile(workspace, targetPrefix+target+"/PRIVATE_KEY", source.privateKey); err != nil {
				return targetResolution{}, err
			}
			fields["PRIVATE_KEY"] = true
		}
	}
	if missingKnownHosts && knownHostsText != "" {
		if err := addSecretStdin(workspace, targetPrefix+target+"/KNOWN_HOSTS", knownHostsText); err != nil {
			return targetResolution{}, err
		}
		fields["KNOWN_HOSTS"] = true
	}
	if !targetReady(fields) {
		return targetResolution{}, newError("Target envelope remains incomplete: %s", target)
	}
	for _, field := range recognizedTargetFields(fields) {
		if err := grantMount(workspace, targetPrefix+target+"/"+field); err != nil {
			return targetResolution{}, err
		}
	}
	if !options.localOnly {
		if _, err := runCommand([]string{"asiri", "push", "--workspace", workspace, "--scope", targetPrefix + target, "--yes"}, "", true); err != nil {
			return targetResolution{}, err
		}
	}

	result := targetResolution{Workspace: workspace, Target: target}
	if !options.noAssociate {
		result, err = associateProject(associateOptions{
			workspace: workspace, cwd: options.cwd, target: target,
			environment: options.environment, projectID: options.projectID,
			setDefault: options.setDefault, replace: options.replace,
			writeProjectMarker: !options.noMarker, localOnly: options.localOnly,
		})
		if err != nil {
			return targetResolution{}, err
		}
	}
	if !options.noVerify {
		if err := verifyTarget(workspace, target); err != nil {
			return targetResolution{}, err
		}
	}
	return result, nil
}

func sortedTargets(targets map[string]map[string]bool) []string {
	keys := make([]string, 0, len(targets))
	for target := range targets {
		keys = append(keys, target)
	}
	sort.Strings(keys)
	return keys
}

func sortedFields(fields map[string]bool) []string {
	keys := make([]string, 0, len(fields))
	for field := range fields {
		keys = append(keys, field)
	}
	sort.Strings(keys)
	return keys
}

func formatSetupResult(result targetResolution) []string {
	lines := []string{fmt.Sprintf("Workspace: %s", result.Workspace), fmt.Sprintf("Target ready: %s", result.Target)}
	if result.Project != "" {
		lines = append(lines, fmt.Sprintf("Associated %s %s with %s.", result.Project, result.Environment, result.Target))
	}
	return lines
}
