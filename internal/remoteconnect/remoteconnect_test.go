package remoteconnect

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestVersionCommand(t *testing.T) {
	previousVersion, previousCommit := Version, Commit
	Version, Commit = "1.2.3", "abc123"
	t.Cleanup(func() { Version, Commit = previousVersion, previousCommit })

	var stdout, stderr bytes.Buffer
	if code := runCLI([]string{"version"}, strings.NewReader(""), &stdout, &stderr); code != 0 {
		t.Fatalf("version exited %d: %s", code, stderr.String())
	}
	if got, want := stdout.String(), "remote-connect 1.2.3 (abc123)\n"; got != want {
		t.Fatalf("version output = %q, want %q", got, want)
	}
}

func TestVersionDefaults(t *testing.T) {
	if Version != "dev" || Commit != "unknown" {
		t.Fatalf("version defaults = %q/%q, want dev/unknown", Version, Commit)
	}
}

func TestRunAttachedReturnsChildExitCode(t *testing.T) {
	if os.Getenv("REMOTE_CONNECT_ATTACHED_HELPER") == "1" {
		os.Exit(7)
	}
	previous := os.Getenv("REMOTE_CONNECT_ATTACHED_HELPER")
	if err := os.Setenv("REMOTE_CONNECT_ATTACHED_HELPER", "1"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Setenv("REMOTE_CONNECT_ATTACHED_HELPER", previous) })
	code, err := runAttached([]string{os.Args[0], "-test.run=TestRunAttachedReturnsChildExitCode"}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if code != 7 {
		t.Fatalf("exit code = %d, want 7", code)
	}
}

func TestDoctorChecksDependenciesByOperation(t *testing.T) {
	want := map[string][]string{
		"targets":   {"asiri"},
		"resolve":   {"asiri", "git"},
		"associate": {"asiri", "git"},
		"connect":   {"asiri"},
		"setup":     {"asiri", "git"},
	}
	for operation, expected := range want {
		actual, err := doctorRequiredTools(operation)
		if err != nil {
			t.Fatalf("%s: %v", operation, err)
		}
		if !reflect.DeepEqual(actual, expected) {
			t.Fatalf("%s tools = %v, want %v", operation, actual, expected)
		}
	}
	if _, err := doctorRequiredTools("unknown"); err == nil {
		t.Fatal("unknown doctor operation unexpectedly succeeded")
	}
}

func TestSkillUsesNativeBinaryAndKeepsEnvelopeContract(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	skill, err := os.ReadFile(filepath.Join(root, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(skill)
	for _, required := range []string{
		"<skill-dir>/bin/remote-connect doctor",
		`<skill-dir>\bin\remote-connect.exe`,
		"<workspace>/remote-connect/MAP",
		"<workspace>/remote-connect/<target>/PRIVATE_KEY",
	} {
		if !strings.Contains(text, required) {
			t.Fatalf("SKILL.md is missing %q", required)
		}
	}
	if strings.Contains(strings.ToLower(text), "python") {
		t.Fatal("SKILL.md still requires Python")
	}
}

func TestNormalizeGitRemote(t *testing.T) {
	want := "git.example.com/platform/inventory-service"
	for _, remote := range []string{
		"git@git.example.com:platform/inventory-service.git",
		"https://git.example.com/platform/inventory-service.git",
		"ssh://git@git.example.com/platform/INVENTORY-service.git",
	} {
		got, err := normalizeGitRemote(remote)
		if err != nil {
			t.Fatalf("normalize %q: %v", remote, err)
		}
		if got != want {
			t.Fatalf("normalize %q = %q, want %q", remote, got, want)
		}
	}
	for _, remote := range []string{`C:\repos\demo`, `\\server\share\demo`, "/tmp/demo", "file:///tmp/demo"} {
		if _, err := normalizeGitRemote(remote); err == nil {
			t.Fatalf("normalize %q unexpectedly succeeded", remote)
		}
	}
}

func TestUpdateMapData(t *testing.T) {
	data := projectMap{}
	updated, err := updateMapData(data, "inventory-service", "git.example.com/platform/inventory-service", "prod", "app-prod", false, false)
	if err != nil {
		t.Fatal(err)
	}
	entry := updated["inventory-service"]
	if entry["default"] != "prod" || entryEnvironments(entry)["prod"] != "app-prod" {
		t.Fatalf("unexpected map entry: %#v", entry)
	}
	original, _ := compactMap(updated)
	updated, err = updateMapData(updated, "inventory-service", "git.example.com/platform/inventory-service", "prod", "app-prod", false, false)
	if err != nil {
		t.Fatal(err)
	}
	repeated, _ := compactMap(updated)
	if !bytes.Equal(original, repeated) {
		t.Fatalf("repeated update changed content:\n%s\n%s", original, repeated)
	}
	if _, err := updateMapData(updated, "inventory-service", "", "prod", "new-host", false, false); err == nil {
		t.Fatal("mapping replacement succeeded without opt-in")
	}
}

func TestUpdateMapPreservesUnknownFields(t *testing.T) {
	data := projectMap{"demo": {
		"remotes": []any{}, "default": "prod", "environments": map[string]any{"prod": "demo-host"},
		"owner": "platform",
	}}
	updated, err := updateMapData(data, "demo", "github.com/example/demo", "staging", "demo-staging", false, false)
	if err != nil {
		t.Fatal(err)
	}
	if updated["demo"]["owner"] != "platform" {
		t.Fatal("unknown entry field was discarded")
	}
}

func TestUpdateMapAddsMissingEnvironments(t *testing.T) {
	data := projectMap{"demo": {"remotes": []any{}}}
	updated, err := updateMapData(data, "demo", "", "prod", "demo-host", false, false)
	if err != nil {
		t.Fatal(err)
	}
	environments := entryEnvironments(updated["demo"])
	if environments["prod"] != "demo-host" {
		t.Fatalf("missing environments map was not persisted: %#v", updated["demo"])
	}
}

func TestLoadMapRejectsTrailingJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "MAP")
	if err := os.WriteFile(path, []byte("{}\n{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadMapFile(path); err == nil {
		t.Fatal("MAP with multiple JSON values unexpectedly succeeded")
	}
}

func TestTargetReady(t *testing.T) {
	for _, address := range []string{"HOST", "IP"} {
		fields := map[string]bool{address: true, "USERNAME": true, "PRIVATE_KEY": true, "KNOWN_HOSTS": true}
		if !targetReady(fields) {
			t.Fatalf("target with %s should be ready", address)
		}
	}
	if targetReady(map[string]bool{"HOST": true, "USERNAME": true, "PRIVATE_KEY": true}) {
		t.Fatal("target without known hosts should not be ready")
	}
}

func TestWorkspaceRows(t *testing.T) {
	output := "WORKSPACE  ALIAS  TYPE\r\nprimary  -  personal\r\nteam  work  domain\r\n"
	want := [][2]string{{"primary", ""}, {"team", "work"}}
	if got := workspaceRows(output); !reflect.DeepEqual(got, want) {
		t.Fatalf("workspace rows = %#v, want %#v", got, want)
	}
}

func TestResolveMapFallsBackToMarker(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, markerName), []byte("local-project\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	data := projectMap{"local-project": {
		"remotes": []any{}, "default": "prod", "environments": map[string]any{"prod": "local-host"},
	}}
	result, err := resolveMap(data, directory, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if result.Target != "local-host" {
		t.Fatalf("target = %q, want local-host", result.Target)
	}
}

func TestResolveMapUsesMarkerWhenGitIsUnavailable(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, markerName), []byte("local-project\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	previousRunCommand := runCommand
	t.Cleanup(func() { runCommand = previousRunCommand })
	runCommand = func(command []string, input string, check bool) (commandResult, error) {
		return commandResult{}, fmt.Errorf("command unavailable: %s", command[0])
	}
	data := projectMap{"local-project": {
		"remotes": []any{}, "default": "prod", "environments": map[string]any{"prod": "local-host"},
	}}
	result, err := resolveMap(data, directory, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if result.Target != "local-host" {
		t.Fatalf("target = %q, want local-host", result.Target)
	}
}

func TestMountedSSHClientLoadsEnvelope(t *testing.T) {
	directory := t.TempDir()
	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	privateKeyBlock, err := ssh.MarshalPrivateKey(privateKey, "test")
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	fixtures := map[string]string{
		"HOST": "private.example.test\n", "USERNAME": "deploy\n", "PORT": "2222\n",
		"PRIVATE_KEY": string(pem.EncodeToMemory(privateKeyBlock)),
		"KNOWN_HOSTS": knownhosts.Line([]string{"[private.example.test]:2222"}, signer.PublicKey()) + "\n",
	}
	for name, value := range fixtures {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	address, config, err := mountedSSHClient(directory)
	if err != nil {
		t.Fatal(err)
	}
	if address != "private.example.test:2222" {
		t.Fatalf("address = %q", address)
	}
	if config.User != "deploy" || len(config.Auth) != 1 || config.HostKeyCallback == nil {
		t.Fatalf("unexpected client config: user=%q auth=%d callback=%t", config.User, len(config.Auth), config.HostKeyCallback != nil)
	}
}

func TestInternalMapUpdateSkipsUnchangedRotation(t *testing.T) {
	directory := t.TempDir()
	data := projectMap{"demo": {
		"remotes": []any{"github.com/example/demo"}, "default": "prod", "environments": map[string]any{"prod": "demo-host"},
	}}
	contents, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "MAP"), contents, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ASIRI_SECRETS_DIR", directory)
	var output bytes.Buffer
	code, err := commandInternalUpdateMap("demo", "demo", "github.com/example/demo", "prod", "demo-host", false, false, &output)
	if err != nil || code != 0 {
		t.Fatalf("update failed (%d): %v", code, err)
	}
	if output.String() != "unchanged\n" {
		t.Fatalf("output = %q", output.String())
	}
}

func TestSetupRequiresHostKeyApprovalBeforeSecretWrites(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "id_ed25519")
	_, clientPrivateKey := generateTestSigner(t)
	privateKeyBlock, err := ssh.MarshalPrivateKey(clientPrivateKey, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(privateKeyBlock), 0o600); err != nil {
		t.Fatal(err)
	}

	configPath := filepath.Join(t.TempDir(), "config")
	config := fmt.Sprintf("Host demo-alias\n  HostName host.example.test\n  User deploy\n  Port 22\n  IdentityFile %s\n", keyPath)
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	_, hostPrivateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostPrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	scannedHostKeys := knownhosts.Line([]string{"host.example.test"}, hostSigner.PublicKey()) + "\n"

	previousRunCommand, previousLookPath := runCommand, lookPath
	previousConfigFile := sshConfigFile
	previousFindKnownHosts, previousRetrieveHostKeys := findKnownHosts, retrieveHostKeys
	t.Cleanup(func() {
		runCommand = previousRunCommand
		lookPath = previousLookPath
		sshConfigFile = previousConfigFile
		findKnownHosts = previousFindKnownHosts
		retrieveHostKeys = previousRetrieveHostKeys
	})
	lookPath = func(name string) (string, error) { return name, nil }
	sshConfigFile = func() (string, error) { return configPath, nil }
	findKnownHosts = func(string, string, ...string) (string, error) { return "", nil }
	retrieveHostKeys = func(string, string) (string, error) { return scannedHostKeys, nil }

	var secretWrites []string
	runCommand = func(command []string, input string, check bool) (commandResult, error) {
		joined := strings.Join(command, " ")
		switch {
		case joined == "asiri workspace list":
			return commandResult{stdout: "WORKSPACE  ALIAS  TYPE\ndemo  -  personal\n"}, nil
		case strings.HasPrefix(joined, "asiri list "):
			return commandResult{stdout: "No secrets found\n"}, nil
		case strings.HasPrefix(joined, "asiri add "):
			secretWrites = append(secretWrites, joined)
			return commandResult{}, nil
		case strings.HasPrefix(joined, "asiri policy list "):
			return commandResult{}, nil
		case strings.HasPrefix(joined, "asiri grant "):
			return commandResult{}, nil
		default:
			return commandResult{}, fmt.Errorf("unexpected command: %s", joined)
		}
	}

	options := setupOptions{
		target: "demo", fromSSH: "demo-alias", environment: "prod",
		noAssociate: true, noVerify: true, localOnly: true, cwd: t.TempDir(),
	}
	if _, err := setupTarget(options); err == nil || !strings.Contains(err.Error(), "--accept-host-key") {
		t.Fatalf("setup error = %v, want host-key approval request", err)
	}
	if len(secretWrites) != 0 {
		t.Fatalf("setup wrote secrets before approval: %v", secretWrites)
	}

	options.acceptHostKey = true
	if _, err := setupTarget(options); err != nil {
		t.Fatalf("approved setup failed: %v", err)
	}
	foundKnownHosts := false
	for _, command := range secretWrites {
		if strings.Contains(command, "remote-connect/demo/KNOWN_HOSTS") {
			foundKnownHosts = true
		}
	}
	if !foundKnownHosts {
		t.Fatalf("approved setup did not store known hosts: %v", secretWrites)
	}
}

func TestNativeSSHRemoteCommandAndExitStatus(t *testing.T) {
	server := startTestSSHServer(t)
	directory := writeMountedSSHFixture(t, server.address, server.clientPrivateKey, server.hostSigner.PublicKey())

	var stdout, stderr bytes.Buffer
	code, err := runMountedSSH(directory, []string{"report"}, strings.NewReader(""), &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if code != 7 {
		t.Fatalf("exit code = %d, want 7", code)
	}
	if stdout.String() != "native stdout\n" || stderr.String() != "native stderr\n" {
		t.Fatalf("unexpected output: stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
}

func TestNativeSSHInteractiveShellWithoutLocalTTY(t *testing.T) {
	server := startTestSSHServer(t)
	directory := writeMountedSSHFixture(t, server.address, server.clientPrivateKey, server.hostSigner.PublicKey())

	var stdout bytes.Buffer
	code, err := runMountedSSH(directory, nil, strings.NewReader(""), &stdout, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 || stdout.String() != "shell ready\n" {
		t.Fatalf("shell result: code=%d stdout=%q", code, stdout.String())
	}
}

func TestNativeSSHRejectsUntrustedHostKey(t *testing.T) {
	server := startTestSSHServer(t)
	wrongHostSigner, _ := generateTestSigner(t)
	directory := writeMountedSSHFixture(t, server.address, server.clientPrivateKey, wrongHostSigner.PublicKey())

	_, err := runMountedSSH(directory, []string{"true"}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "host-key verification failed") {
		t.Fatalf("host-key error = %v", err)
	}
}

func TestNativeHostKeyScanAndFingerprint(t *testing.T) {
	server := startTestSSHServer(t)
	host, port, err := net.SplitHostPort(server.address)
	if err != nil {
		t.Fatal(err)
	}
	knownHostsText, err := scanHostKeys(host, port)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(knownHostsText, ssh.KeyAlgoED25519) {
		t.Fatalf("scan did not return the server key: %q", knownHostsText)
	}
	fingerprints, err := hostKeyFingerprints(knownHostsText)
	if err != nil {
		t.Fatal(err)
	}
	want := ssh.FingerprintSHA256(server.hostSigner.PublicKey()) + " (ED25519)"
	if len(fingerprints) != 1 || fingerprints[0] != want {
		t.Fatalf("fingerprints = %v, want %q", fingerprints, want)
	}
}

func TestKnownHostsLookupPreservesHashedEntry(t *testing.T) {
	hostSigner, _ := generateTestSigner(t)
	address := "[private.example.test]:2222"
	hashed := knownhosts.HashHostname(address)
	line := knownhosts.Line([]string{hashed}, hostSigner.PublicKey())
	knownHostsPath := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(knownHostsPath, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	actual, err := knownHostsFor("private.example.test", "2222", knownHostsPath)
	if err != nil {
		t.Fatal(err)
	}
	if actual != line+"\n" {
		t.Fatalf("known-host lookup = %q, want %q", actual, line+"\n")
	}
}

type testSSHServer struct {
	address          string
	hostSigner       ssh.Signer
	clientPrivateKey ed25519.PrivateKey
}

func startTestSSHServer(t *testing.T) testSSHServer {
	t.Helper()
	hostSigner, _ := generateTestSigner(t)
	clientSigner, clientPrivateKey := generateTestSigner(t)
	config := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if bytes.Equal(key.Marshal(), clientSigner.PublicKey().Marshal()) {
				return nil, nil
			}
			return nil, fmt.Errorf("untrusted client key")
		},
	}
	config.AddHostKey(hostSigner)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wait sync.WaitGroup
	wait.Add(1)
	go func() {
		defer wait.Done()
		for {
			connection, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			wait.Add(1)
			go func() {
				defer wait.Done()
				handleTestSSHConnection(connection, config)
			}()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		wait.Wait()
	})
	return testSSHServer{address: listener.Addr().String(), hostSigner: hostSigner, clientPrivateKey: clientPrivateKey}
}

func handleTestSSHConnection(connection net.Conn, config *ssh.ServerConfig) {
	defer connection.Close()
	_, channels, requests, err := ssh.NewServerConn(connection, config)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(requests)
	for newChannel := range channels {
		if newChannel.ChannelType() != "session" {
			_ = newChannel.Reject(ssh.UnknownChannelType, "session required")
			continue
		}
		channel, channelRequests, err := newChannel.Accept()
		if err != nil {
			continue
		}
		go func() {
			defer channel.Close()
			for request := range channelRequests {
				if request.Type == "shell" {
					_ = request.Reply(true, nil)
					_, _ = channel.Write([]byte("shell ready\n"))
					_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
					return
				}
				if request.Type != "exec" {
					_ = request.Reply(false, nil)
					continue
				}
				var payload struct{ Command string }
				if ssh.Unmarshal(request.Payload, &payload) != nil {
					_ = request.Reply(false, nil)
					continue
				}
				_ = request.Reply(true, nil)
				status := uint32(0)
				if payload.Command == "report" {
					_, _ = channel.Write([]byte("native stdout\n"))
					_, _ = channel.Stderr().Write([]byte("native stderr\n"))
					status = 7
				}
				_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
				return
			}
		}()
	}
}

func generateTestSigner(t *testing.T) (ssh.Signer, ed25519.PrivateKey) {
	t.Helper()
	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	return signer, privateKey
}

func writeMountedSSHFixture(t *testing.T, address string, privateKey ed25519.PrivateKey, hostKey ssh.PublicKey) string {
	t.Helper()
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	privateKeyBlock, err := ssh.MarshalPrivateKey(privateKey, "test")
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	fixtures := map[string]string{
		"HOST": host, "USERNAME": "test-user", "PORT": port,
		"PRIVATE_KEY": string(pem.EncodeToMemory(privateKeyBlock)),
		"KNOWN_HOSTS": knownhosts.Line([]string{address}, hostKey) + "\n",
	}
	for name, value := range fixtures {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return directory
}
