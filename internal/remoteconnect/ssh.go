package remoteconnect

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	sshconfig "github.com/kevinburke/ssh_config"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
	"golang.org/x/term"
)

const (
	sshConnectTimeout  = 10 * time.Second
	hostKeyScanTimeout = 5 * time.Second
)

type sshSource struct {
	host            string
	username        string
	port            string
	privateKey      string
	knownHostsFiles []string
}

var (
	sshConfigFile = func() (string, error) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", newError("Could not locate the user SSH configuration: %v", err)
		}
		return filepath.Join(home, ".ssh", "config"), nil
	}
	findKnownHosts   = knownHostsFor
	retrieveHostKeys = scanHostKeys
)

func parseSSHConfig(alias string) (sshSource, error) {
	configPath, err := sshConfigFile()
	if err != nil {
		return sshSource{}, err
	}
	settings := &sshconfig.UserSettings{}
	settings.ConfigFinder(func() string { return configPath })
	get := func(key string) (string, error) {
		value, getErr := settings.GetStrict(alias, key)
		if getErr != nil {
			return "", newError("Could not parse SSH configuration: %v", getErr)
		}
		return value, nil
	}

	host, err := get("Hostname")
	if err != nil {
		return sshSource{}, err
	}
	if host == "" {
		host = alias
	}
	username, err := get("User")
	if err != nil {
		return sshSource{}, err
	}
	if username == "" {
		if current, currentErr := user.Current(); currentErr == nil {
			username = current.Username
		}
	}
	port, err := get("Port")
	if err != nil {
		return sshSource{}, err
	}
	if port == "" {
		port = "22"
	}
	for _, key := range []string{"ProxyCommand", "ProxyJump"} {
		value, getErr := get(key)
		if getErr != nil {
			return sshSource{}, getErr
		}
		if value != "" && !strings.EqualFold(value, "none") {
			return sshSource{}, newError("SSH %s profiles are not supported in this release", key)
		}
	}

	identities, err := settings.GetAllStrict(alias, "IdentityFile")
	if err != nil {
		return sshSource{}, newError("Could not parse SSH configuration: %v", err)
	}
	identities = append(identities,
		"~/.ssh/id_rsa", "~/.ssh/id_ecdsa", "~/.ssh/id_ed25519",
	)
	identity := ""
	for _, candidate := range identities {
		candidate = expandSSHPath(candidate, host, username)
		path, absErr := filepath.Abs(candidate)
		if absErr != nil || strings.HasSuffix(path, ".pub") {
			continue
		}
		if info, statErr := os.Stat(path); statErr == nil && info.Mode().IsRegular() {
			identity = path
			break
		}
	}
	if identity == "" {
		return sshSource{}, newError("No readable private key was resolved for SSH alias %s", alias)
	}

	knownHostValues, err := settings.GetAllStrict(alias, "UserKnownHostsFile")
	if err != nil {
		return sshSource{}, newError("Could not parse SSH configuration: %v", err)
	}
	var knownHostFiles []string
	for _, value := range knownHostValues {
		for _, candidate := range strings.Fields(value) {
			path, absErr := filepath.Abs(expandSSHPath(strings.Trim(candidate, `"'`), host, username))
			if absErr == nil {
				knownHostFiles = append(knownHostFiles, path)
			}
		}
	}
	return sshSource{
		host: host, username: username, port: port, privateKey: identity,
		knownHostsFiles: knownHostFiles,
	}, nil
}

func expandSSHPath(value, host, remoteUser string) string {
	home, _ := os.UserHomeDir()
	localUser := ""
	if current, err := user.Current(); err == nil {
		localUser = current.Username
	}
	replacer := strings.NewReplacer(
		"%%", "\x00", "%d", home, "%h", host, "%r", remoteUser, "%u", localUser,
	)
	value = strings.ReplaceAll(replacer.Replace(value), "\x00", "%")
	if value == "~" {
		return home
	}
	if strings.HasPrefix(value, "~/") || strings.HasPrefix(value, `~\`) {
		return filepath.Join(home, value[2:])
	}
	return value
}

func knownHostsFor(host, port string, configuredFiles ...string) (string, error) {
	files := existingKnownHostsFiles(configuredFiles)
	if len(files) == 0 {
		return "", nil
	}
	callback, err := knownhosts.New(files...)
	if err != nil {
		return "", newError("Could not read known-hosts data: %v", err)
	}
	dummy, err := newDummyPublicKey()
	if err != nil {
		return "", err
	}
	address := net.JoinHostPort(host, port)
	checkErr := callback(address, remoteAddress(address), dummy)
	var keyErr *knownhosts.KeyError
	if !errors.As(checkErr, &keyErr) || len(keyErr.Want) == 0 {
		return "", nil
	}

	lineCache := map[string][]string{}
	seen := map[string]bool{}
	var lines []string
	for _, wanted := range keyErr.Want {
		fileLines := lineCache[wanted.Filename]
		if fileLines == nil {
			contents, readErr := os.ReadFile(wanted.Filename)
			if readErr != nil {
				return "", newError("Could not read known-hosts data: %v", readErr)
			}
			fileLines = strings.Split(strings.ReplaceAll(string(contents), "\r\n", "\n"), "\n")
			lineCache[wanted.Filename] = fileLines
		}
		if wanted.Line <= 0 || wanted.Line > len(fileLines) {
			continue
		}
		line := strings.TrimSpace(fileLines[wanted.Line-1])
		if line != "" && !seen[line] {
			seen[line] = true
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return "", nil
	}
	return strings.Join(lines, "\n") + "\n", nil
}

func existingKnownHostsFiles(configured []string) []string {
	candidates := configured
	if len(candidates) == 0 {
		if home, err := os.UserHomeDir(); err == nil {
			candidates = []string{
				filepath.Join(home, ".ssh", "known_hosts"),
				filepath.Join(home, ".ssh", "known_hosts2"),
			}
		}
	}
	var files []string
	seen := map[string]bool{}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && !seen[candidate] {
			seen[candidate] = true
			files = append(files, candidate)
		}
	}
	return files
}

func newDummyPublicKey() (ssh.PublicKey, error) {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, newError("Could not initialize host-key lookup: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		return nil, newError("Could not initialize host-key lookup: %v", err)
	}
	return signer.PublicKey(), nil
}

func scanHostKeys(host, port string) (string, error) {
	address := net.JoinHostPort(host, port)
	deadline := time.Now().Add(hostKeyScanTimeout)
	seen := map[string]bool{}
	var lines []string
	for _, algorithm := range ssh.SupportedAlgorithms().HostKeys {
		if strings.Contains(algorithm, "-cert-") {
			continue
		}
		if time.Now().After(deadline) {
			break
		}
		key := scanHostKey(address, algorithm, deadline)
		if key == nil {
			continue
		}
		line := knownhosts.Line([]string{address}, key)
		if !seen[line] {
			seen[line] = true
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return "", newError("Could not retrieve the SSH host key")
	}
	return strings.Join(lines, "\n") + "\n", nil
}

func scanHostKey(address, algorithm string, deadline time.Time) ssh.PublicKey {
	connection, err := net.DialTimeout("tcp", address, time.Until(deadline))
	if err != nil {
		return nil
	}
	defer connection.Close()
	_ = connection.SetDeadline(deadline)
	var captured ssh.PublicKey
	config := &ssh.ClientConfig{
		User:              "remote-connect-host-key-scan",
		HostKeyAlgorithms: []string{algorithm},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			captured = key
			return errors.New("host key captured")
		},
	}
	_, _, _, _ = ssh.NewClientConn(connection, address, config)
	return captured
}

func hostKeyFingerprints(knownHostsText string) ([]string, error) {
	rest := []byte(knownHostsText)
	seen := map[string]bool{}
	var fingerprints []string
	for len(strings.TrimSpace(string(rest))) > 0 {
		_, _, key, _, remaining, err := ssh.ParseKnownHosts(rest)
		if err != nil {
			return nil, newError("Could not calculate the SSH host-key fingerprint: %v", err)
		}
		rest = remaining
		fingerprint := ssh.FingerprintSHA256(key)
		label := fmt.Sprintf("%s (%s)", fingerprint, hostKeyTypeLabel(key.Type()))
		if !seen[label] {
			seen[label] = true
			fingerprints = append(fingerprints, label)
		}
	}
	if len(fingerprints) == 0 {
		return nil, newError("Could not calculate the SSH host-key fingerprint")
	}
	return fingerprints, nil
}

func hostKeyTypeLabel(keyType string) string {
	certificate := strings.Contains(keyType, "-cert-")
	keyType = strings.Split(keyType, "-cert-")[0]
	label := strings.ToUpper(keyType)
	switch {
	case keyType == ssh.KeyAlgoED25519:
		label = "ED25519"
	case keyType == ssh.KeyAlgoRSA:
		label = "RSA"
	case strings.HasPrefix(keyType, "ecdsa-"):
		label = "ECDSA"
	case strings.HasPrefix(keyType, "sk-ssh-ed25519"):
		label = "ED25519-SK"
	case strings.HasPrefix(keyType, "sk-ecdsa-"):
		label = "ECDSA-SK"
	}
	if certificate {
		label += "-CERT"
	}
	return label
}

func readMountedField(directory string, names []string, required bool) (string, string, error) {
	for _, name := range names {
		path := filepath.Join(directory, name)
		contents, err := os.ReadFile(path)
		if err == nil {
			return strings.TrimSpace(string(contents)), path, nil
		}
		if !os.IsNotExist(err) {
			return "", "", newError("Could not read mounted target field %s: %v", name, err)
		}
	}
	if required {
		return "", "", newError("Mounted target is missing %s", names[0])
	}
	return "", "", nil
}

func mountedFile(directory, name string) (string, error) {
	path := filepath.Join(directory, name)
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", newError("Mounted target is missing %s", name)
	}
	return path, nil
}

func mountedSSHClient(directory string) (string, *ssh.ClientConfig, error) {
	host, _, err := readMountedField(directory, []string{"HOST", "IP"}, true)
	if err != nil {
		return "", nil, err
	}
	username, _, err := readMountedField(directory, []string{"USERNAME"}, true)
	if err != nil {
		return "", nil, err
	}
	port, _, err := readMountedField(directory, []string{"PORT"}, false)
	if err != nil {
		return "", nil, err
	}
	privateKeyPath, err := mountedFile(directory, "PRIVATE_KEY")
	if err != nil {
		return "", nil, err
	}
	knownHostsPath, err := mountedFile(directory, "KNOWN_HOSTS")
	if err != nil {
		return "", nil, err
	}
	host, err = validateScalar(host, "SSH host")
	if err != nil {
		return "", nil, err
	}
	username, err = validateScalar(username, "SSH username")
	if err != nil {
		return "", nil, err
	}
	if port == "" {
		port = "22"
	}
	port, err = validatePort(port)
	if err != nil {
		return "", nil, err
	}
	signer, err := privateKeySigner(privateKeyPath)
	if err != nil {
		return "", nil, err
	}
	hostKeyCallback, err := knownhosts.New(knownHostsPath)
	if err != nil {
		return "", nil, newError("Could not parse mounted known-hosts data: %v", err)
	}
	address := net.JoinHostPort(host, port)
	return address, &ssh.ClientConfig{
		User:              username,
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback:   hostKeyCallback,
		HostKeyAlgorithms: trustedHostKeyAlgorithms(hostKeyCallback, address),
		Timeout:           sshConnectTimeout,
	}, nil
}

func privateKeySigner(path string) (ssh.Signer, error) {
	privateKey, err := os.ReadFile(path)
	if err != nil {
		return nil, newError("Could not read SSH private key: %v", err)
	}
	signer, err := ssh.ParsePrivateKey(privateKey)
	if err != nil {
		var passphraseErr *ssh.PassphraseMissingError
		if errors.As(err, &passphraseErr) {
			return nil, newError("The SSH private key requires a passphrase; Remote Connect supports unattended keys only")
		}
		return nil, newError("Could not parse SSH private key: %v", err)
	}
	return signer, nil
}

func trustedHostKeyAlgorithms(callback ssh.HostKeyCallback, address string) []string {
	dummy, err := newDummyPublicKey()
	if err != nil {
		return nil
	}
	checkErr := callback(address, remoteAddress(address), dummy)
	var keyErr *knownhosts.KeyError
	if !errors.As(checkErr, &keyErr) {
		return nil
	}
	supported := map[string]bool{}
	for _, algorithm := range ssh.SupportedAlgorithms().HostKeys {
		supported[algorithm] = true
	}
	seen := map[string]bool{}
	var algorithms []string
	for _, wanted := range keyErr.Want {
		for _, algorithm := range hostKeyAlgorithms(wanted.Key.Type()) {
			if supported[algorithm] && !seen[algorithm] {
				seen[algorithm] = true
				algorithms = append(algorithms, algorithm)
			}
		}
	}
	return algorithms
}

func hostKeyAlgorithms(keyType string) []string {
	switch keyType {
	case ssh.KeyAlgoRSA:
		return []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA}
	default:
		return []string{keyType}
	}
}

func runMountedSSH(directory string, remoteCommand []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if len(remoteCommand) > 0 && strings.HasPrefix(remoteCommand[0], "-") {
		return 1, newError("OpenSSH options are not supported; pass only a remote command after --")
	}
	address, config, err := mountedSSHClient(directory)
	if err != nil {
		return 1, err
	}
	connection, err := net.DialTimeout("tcp", address, sshConnectTimeout)
	if err != nil {
		return 1, newError("Could not connect to the SSH server: %v", err)
	}
	_ = connection.SetDeadline(time.Now().Add(sshConnectTimeout))
	clientConnection, channels, requests, err := ssh.NewClientConn(connection, address, config)
	if err != nil {
		connection.Close()
		return 1, newError("SSH authentication or host-key verification failed: %v", err)
	}
	_ = connection.SetDeadline(time.Time{})
	client := ssh.NewClient(clientConnection, channels, requests)
	defer client.Close()
	session, err := client.NewSession()
	if err != nil {
		return 1, newError("Could not create the SSH session: %v", err)
	}
	defer session.Close()
	session.Stdin = stdin
	session.Stdout = stdout
	session.Stderr = stderr

	var restoreTerminal func()
	if len(remoteCommand) == 0 {
		restoreTerminal, err = prepareInteractiveTerminal(session, stdin)
		if err != nil {
			return 1, err
		}
		defer restoreTerminal()
		if err := session.Shell(); err != nil {
			return 1, newError("Could not start the remote shell: %v", err)
		}
	} else if err := session.Start(strings.Join(remoteCommand, " ")); err != nil {
		return 1, newError("Could not start the remote command: %v", err)
	}

	stopSignals := forwardSessionSignals(session)
	defer stopSignals()
	if err := session.Wait(); err != nil {
		var exitErr *ssh.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitStatus(), nil
		}
		return 1, newError("SSH session failed: %v", err)
	}
	return 0, nil
}

func prepareInteractiveTerminal(session *ssh.Session, stdin io.Reader) (func(), error) {
	file, ok := stdin.(*os.File)
	if !ok || !term.IsTerminal(int(file.Fd())) {
		return func() {}, nil
	}
	width, height, err := term.GetSize(int(file.Fd()))
	if err != nil {
		return nil, newError("Could not read the local terminal size: %v", err)
	}
	terminalName := os.Getenv("TERM")
	if terminalName == "" {
		terminalName = "xterm-256color"
	}
	if err := session.RequestPty(terminalName, height, width, ssh.TerminalModes{ssh.ECHO: 1}); err != nil {
		return nil, newError("Could not allocate a remote terminal: %v", err)
	}
	state, err := term.MakeRaw(int(file.Fd()))
	if err != nil {
		return nil, newError("Could not prepare the local terminal: %v", err)
	}
	stopResize := watchTerminalSize(session, file, width, height)
	return func() {
		stopResize()
		_ = term.Restore(int(file.Fd()), state)
	}, nil
}

func watchTerminalSize(session *ssh.Session, terminal *os.File, width, height int) func() {
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				newWidth, newHeight, err := term.GetSize(int(terminal.Fd()))
				if err == nil && (newWidth != width || newHeight != height) {
					width, height = newWidth, newHeight
					_ = session.WindowChange(height, width)
				}
			case <-done:
				return
			}
		}
	}()
	return func() { close(done) }
}

func forwardSessionSignals(session *ssh.Session) func() {
	signals := make(chan os.Signal, 1)
	done := make(chan struct{})
	signal.Notify(signals, attachedSignals()...)
	go func() {
		for {
			select {
			case received := <-signals:
				remoteSignal := ssh.SIGTERM
				if received == os.Interrupt {
					remoteSignal = ssh.SIGINT
				}
				_ = session.Signal(remoteSignal)
			case <-done:
				return
			}
		}
	}()
	return func() {
		signal.Stop(signals)
		close(done)
	}
}

func remoteAddress(address string) net.Addr {
	return &namedAddress{network: "tcp", address: address}
}

type namedAddress struct {
	network string
	address string
}

func (a *namedAddress) Network() string { return a.network }
func (a *namedAddress) String() string  { return a.address }

func verifyTarget(workspace, target string) error {
	executable, err := executablePath()
	if err != nil {
		return err
	}
	command := []string{"asiri", "mount", "--workspace", workspace, "--agent", runtimeLabel, targetPrefix + target, "--", executable, "_verify"}
	result, runErr := runCommand(command, "", false)
	if runErr != nil || result.code != 0 {
		return newError("Target was saved, but SSH verification failed. Check the key, username, network, and verified host key.")
	}
	return nil
}
