package gogit

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/plumbing/transport/ssh"
	gopassconfig "github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/fsutil"
	gossh "golang.org/x/crypto/ssh"
)

// This file is the single seam for all transport and authentication concerns.
// Every call to CloneOptions.Auth, FetchOptions.Auth, PushOptions.Auth and
// PullOptions.Auth must go through g.auth (or resolveAuth / authForURL).
// When go-git is later bumped to /v6 — which rewrites the transport layer — this
// is the only file that needs to be rewritten.

// auth resolves a transport.AuthMethod for the named remote and surfaces
// errors from a context-injected TransportProvider or SSH key parsing.
func (g *GoGit) auth(ctx context.Context, remote string) (transport.AuthMethod, error) {
	return resolveAuth(ctx, g.remoteURL(remote), g.fs.Path())
}

// authForURL returns an auth method suitable for the given remote URL. dir is
// the directory `git credential fill` runs in, so credential helpers resolve
// against the store's config rather than the process working directory.
func authForURL(ctx context.Context, rawURL, dir string) transport.AuthMethod {
	a, err := resolveAuth(ctx, rawURL, dir)
	if err != nil {
		debug.Log("auth resolution failed for %s: %s", redactURL(rawURL), err)

		return nil
	}

	return a
}

// resolveAuth returns an auth method suitable for the given remote URL,
// consulting any context-injected TransportProvider first and wiring the
// persisted SSH known_hosts TOFU callback on all SSH auth methods.
func resolveAuth(ctx context.Context, rawURL, dir string) (transport.AuthMethod, error) {
	lower := strings.ToLower(rawURL)
	provider := TransportProviderFromContext(ctx)

	switch {
	case isSSHURL(rawURL):
		return resolveSSHAuth(ctx, rawURL, provider)
	case strings.HasPrefix(lower, "https://"), strings.HasPrefix(lower, "http://"):
		return resolveHTTPAuth(ctx, rawURL, dir, provider)
	default:
		// local file paths need no auth.
		var noAuth transport.AuthMethod

		return noAuth, nil
	}
}

// resolveSSHAuth builds an SSH transport.AuthMethod with persisted known_hosts
// TOFU verification. When provider supplies SSHPrivateKeyPEM, the private key
// and optional passphrase byte buffers are zeroed immediately after the SSH
// signer is constructed.
func resolveSSHAuth(ctx context.Context, rawURL string, provider TransportProvider) (transport.AuthMethod, error) {
	user := userFromURL(rawURL)
	hkCallback := sshHostKeyCallback(ctx, provider)

	if provider != nil {
		a, err := providerSSHAuth(ctx, rawURL, user, hkCallback, provider)
		if err != nil || a != nil {
			return a, err
		}
	}

	if a, err := ssh.NewSSHAgentAuth(user); err == nil {
		a.HostKeyCallback = hkCallback

		return a, nil
	}
	for _, key := range sshKeyPaths() {
		if a, err := ssh.NewPublicKeysFromFile(user, key, ""); err == nil {
			a.HostKeyCallback = hkCallback

			return a, nil
		}
	}

	var noAuth transport.AuthMethod

	return noAuth, nil
}

func providerSSHAuth(ctx context.Context, rawURL, user string, hkCallback gossh.HostKeyCallback, provider TransportProvider) (transport.AuthMethod, error) {
	creds, err := provider.CredentialsForURL(ctx, rawURL)
	if creds != nil {
		defer creds.Zero()
	}
	if err != nil {
		return nil, fmt.Errorf("failed to resolve SSH credentials for %s: %w", redactURL(rawURL), err)
	}
	if creds == nil || len(creds.SSHPrivateKeyPEM) == 0 {
		var noAuth transport.AuthMethod

		return noAuth, nil
	}

	if creds.SSHUsername != "" {
		user = creds.SSHUsername
	}

	signer, err := parseSSHSigner(creds.SSHPrivateKeyPEM, creds.SSHPassphrase)
	if err != nil {
		return nil, fmt.Errorf("failed to parse SSH private key for %s: %w", redactURL(rawURL), err)
	}

	return &ssh.PublicKeys{
		User:   user,
		Signer: signer,
		HostKeyCallbackHelper: ssh.HostKeyCallbackHelper{
			HostKeyCallback: hkCallback,
		},
	}, nil
}

func parseSSHSigner(pemBytes, passphrase []byte) (gossh.Signer, error) {
	if len(passphrase) > 0 {
		return gossh.ParsePrivateKeyWithPassphrase(pemBytes, passphrase)
	}

	return gossh.ParsePrivateKey(pemBytes)
}

// resolveHTTPAuth enforces TB-4 plaintext HTTP blocking before consulting any
// TransportProvider or desktop credential fallback.
func resolveHTTPAuth(ctx context.Context, rawURL, dir string, provider TransportProvider) (transport.AuthMethod, error) {
	if strings.HasPrefix(strings.ToLower(rawURL), "http://") && !allowInsecureHTTP(ctx) {
		out.Warningf(ctx, "Refusing to send credentials over plaintext HTTP (%s); use HTTPS or set gogit.allow-insecure-http=true.", redactURL(rawURL))
		var noAuth transport.AuthMethod

		return noAuth, nil
	}

	if provider != nil {
		a, err := providerHTTPAuth(ctx, rawURL, provider)
		if err != nil || a != nil {
			return a, err
		}
	}

	return httpsAuth(ctx, rawURL, dir), nil
}

func providerHTTPAuth(ctx context.Context, rawURL string, provider TransportProvider) (transport.AuthMethod, error) {
	creds, err := provider.CredentialsForURL(ctx, rawURL)
	if creds != nil {
		defer creds.Zero()
	}
	if err != nil {
		return nil, fmt.Errorf("failed to resolve HTTP credentials for %s: %w", redactURL(rawURL), err)
	}
	if creds == nil || (creds.HTTPUsername == "" && creds.HTTPPassword == "") {
		var noAuth transport.AuthMethod

		return noAuth, nil
	}
	if creds.HTTPUsername == "" {
		return &http.TokenAuth{Token: creds.HTTPPassword}, nil
	}

	return &http.BasicAuth{Username: creds.HTTPUsername, Password: creds.HTTPPassword}, nil
}

// isSSHURL reports whether rawURL describes an SSH remote.
func isSSHURL(rawURL string) bool {
	if strings.HasPrefix(strings.ToLower(rawURL), "ssh://") {
		return true
	}
	if strings.Contains(rawURL, "://") {
		return false
	}
	// Reject Windows drive-letter paths (e.g. C:\Users\alice@corp\store).
	if len(rawURL) >= 2 && ((rawURL[0] >= 'a' && rawURL[0] <= 'z') || (rawURL[0] >= 'A' && rawURL[0] <= 'Z')) && rawURL[1] == ':' {
		return false
	}

	colon := strings.IndexByte(rawURL, ':')
	if colon <= 0 {
		return false
	}
	hostPart := rawURL[:colon]
	// SCP-style syntax cannot have path separators before ':'.
	if strings.ContainsAny(hostPart, `/\`) {
		return false
	}
	if strings.HasPrefix(hostPart, "git@") {
		return len(hostPart) > len("git@")
	}

	at := strings.IndexByte(hostPart, '@')

	return at > 0 && at < len(hostPart)-1
}

// userFromURL extracts the SSH user from a remote URL, defaulting to "git".
func userFromURL(rawURL string) string {
	if strings.Contains(rawURL, "://") {
		u, err := url.Parse(rawURL)
		if err == nil && u.User != nil && u.User.Username() != "" {
			return u.User.Username()
		}

		return "git"
	}

	hostPart := rawURL
	if i := strings.IndexAny(hostPart, ":/\\"); i >= 0 {
		hostPart = hostPart[:i]
	}
	if i := strings.IndexByte(hostPart, '@'); i > 0 {
		return hostPart[:i]
	}

	return "git"
}

// sshKeyPaths returns candidate SSH private key paths in priority order from
// the environment and default ~/.ssh locations.
func sshKeyPaths() []string {
	var paths []string
	seen := make(map[string]struct{})
	add := func(p string) {
		p = fsutil.ExpandHomedir(strings.TrimSpace(p))
		if p == "" {
			return
		}
		if _, ok := seen[p]; ok {
			return
		}
		seen[p] = struct{}{}
		paths = append(paths, p)
	}

	if k := os.Getenv("GIT_SSH_KEY"); k != "" {
		add(k)
	}
	if c := os.Getenv("GIT_SSH_COMMAND"); c != "" {
		if k := keyFromSSHCommand(c); k != "" {
			add(k)
		}
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return paths
	}
	for _, name := range []string{"id_ed25519", "id_rsa", "id_ecdsa"} {
		p := filepath.Join(home, ".ssh", name)
		if _, err := os.Stat(p); err == nil {
			add(p)
		}
	}

	return paths
}

// keyFromSSHCommand extracts an identity file (-i) from a GIT_SSH_COMMAND value.
func keyFromSSHCommand(cmd string) string {
	fields := splitShellWords(cmd)
	for i, f := range fields {
		if f == "--" {
			break
		}
		if f == "-i" && i+1 < len(fields) {
			return fields[i+1]
		}
		if strings.HasPrefix(f, "-i") && len(f) > 2 {
			candidate := f[2:]
			// Only treat joined -i<path> as an identity file when the suffix looks
			// like a path (starts with /, \, ., ~, contains a separator, or exists),
			// avoiding mis-parsing unrelated flags such as -identity.
			if strings.HasPrefix(candidate, "/") ||
				strings.HasPrefix(candidate, `\`) ||
				strings.HasPrefix(candidate, ".") ||
				strings.HasPrefix(candidate, "~") ||
				strings.ContainsAny(candidate, `/\`) ||
				fsutil.IsFile(candidate) {
				return candidate
			}
		}
	}

	return ""
}

// splitShellWords tokenizes a shell command line honoring single quotes,
// double quotes, and backslash escapes.
func splitShellWords(s string) []string {
	var words []string
	var cur strings.Builder
	inWord := false
	inSingle := false
	inDouble := false

	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inSingle:
			if c == '\'' {
				inSingle = false
			} else {
				cur.WriteByte(c)
			}
		case inDouble:
			if c == '"' {
				inDouble = false
			} else if c == '\\' && i+1 < len(s) && (s[i+1] == '"' || s[i+1] == '\\' || s[i+1] == '$' || s[i+1] == '`') {
				i++
				cur.WriteByte(s[i])
			} else {
				cur.WriteByte(c)
			}
		default:
			switch c {
			case ' ', '\t', '\r', '\n':
				if inWord {
					words = append(words, cur.String())
					cur.Reset()
					inWord = false
				}
			case '\'':
				inSingle = true
				inWord = true
			case '"':
				inDouble = true
				inWord = true
			case '\\':
				inWord = true
				if i+1 < len(s) {
					i++
					cur.WriteByte(s[i])
				}
			default:
				inWord = true
				cur.WriteByte(c)
			}
		}
	}
	if inWord {
		words = append(words, cur.String())
	}

	return words
}

// allowInsecureHTTP reports whether the user explicitly opted into sending
// credentials over plaintext http:// remotes via user-scoped configuration.
func allowInsecureHTTP(ctx context.Context) bool {
	return gopassconfig.UserBool(ctx, "gogit.allow-insecure-http")
}

// httpsAuth resolves HTTP(S) credentials. go-git ignores git's credential
// helpers, so when a git binary is available we shell out to
// `git credential fill`. Otherwise we fall back to URL userinfo and finally to
// GIT_ASKPASS/.netrc being honoured by the caller providing explicit config.
func httpsAuth(ctx context.Context, rawURL, dir string) transport.AuthMethod {
	if strings.HasPrefix(strings.ToLower(rawURL), "http://") && !allowInsecureHTTP(ctx) {
		out.Warningf(ctx, "Refusing to send credentials over plaintext HTTP (%s); use HTTPS or set gogit.allow-insecure-http=true.", redactURL(rawURL))

		return nil
	}

	// URL userinfo (https://user:pass@host/...) takes precedence, but only
	// when it actually carries a password. A username-only URL (e.g. Azure
	// DevOps https://org@dev.azure.com/...) must still consult the credential
	// helper.
	if u, p, ok := urlUserInfo(rawURL); ok && p != "" {
		return &http.BasicAuth{Username: u, Password: p}
	}

	if a := credentialHelperAuth(ctx, rawURL, dir); a != nil {
		return a
	}

	debug.Log("no HTTPS credentials found for %s; go-git does not read git credential helpers", redactURL(rawURL))

	return nil
}

// urlUserInfo extracts userinfo from an http(s) URL if present. The user and
// password are percent-decoded. ok is true only when a password is present, so
// a username-only URL does not short-circuit the credential helper.
func urlUserInfo(raw string) (string, string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return "", "", false
	}

	user := u.User.Username()
	pass, hasPass := u.User.Password()
	if !hasPass {
		return user, "", false
	}

	return user, pass, true
}

// containsControlOrNewline reports whether s contains any ASCII control
// character (< 0x20, including \r, \n, \x00) or DEL (0x7f).
func containsControlOrNewline(s string) bool {
	for i := range len(s) {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}

	return false
}

// credentialHelperAuth shells out to `git credential fill` when a git binary is
// available, returning nil otherwise. The secret is never logged. dir is the
// directory the command runs in so credential helpers resolve against the
// store's config.
func credentialHelperAuth(ctx context.Context, rawURL, dir string) transport.AuthMethod {
	if _, err := exec.LookPath("git"); err != nil {
		return nil
	}

	protocol, host, path, username := splitHTTPURL(rawURL)
	if host == "" {
		return nil
	}
	if protocol != "https" && (protocol != "http" || !allowInsecureHTTP(ctx)) {
		return nil
	}
	if containsControlOrNewline(protocol) || containsControlOrNewline(host) ||
		containsControlOrNewline(path) || containsControlOrNewline(username) {
		return nil
	}

	input := bytes.NewBufferString("protocol=" + protocol + "\nhost=" + host + "\n")
	if path != "" {
		input.WriteString("path=" + path + "\n")
	}
	if username != "" {
		input.WriteString("username=" + username + "\n")
	}
	input.WriteString("\n")

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "git", "credential", "fill")
	if dir != "" {
		cmd.Dir = dir
	}
	// Never let git prompt on the TTY: with no helper configured it would block
	// until the timeout and then be killed.
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	cmd.Stdin = input
	cmdOut, err := cmd.Output()
	if err != nil {
		debug.Log("git credential fill failed: %s", err)

		return nil
	}

	var user, pass string
	for line := range strings.SplitSeq(string(cmdOut), "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case strings.HasPrefix(line, "username="):
			user = strings.TrimPrefix(line, "username=")
		case strings.HasPrefix(line, "password="):
			pass = strings.TrimPrefix(line, "password=")
		}
	}

	if user == "" && pass == "" {
		return nil
	}
	if user == "" {
		return &http.TokenAuth{Token: pass}
	}

	return &http.BasicAuth{Username: user, Password: pass}
}

// splitHTTPURL splits an HTTP(S) URL into protocol, host and path. The host is
// returned without any userinfo, and a username present in the URL is returned
// separately so credential helpers keyed on the host (e.g. dev.azure.com) still
// match a username-only URL such as https://org@dev.azure.com/org/proj/_git/repo.
// Any URL containing control characters (raw or percent-decoded) is rejected.
func splitHTTPURL(raw string) (string, string, string, string) {
	if containsControlOrNewline(raw) {
		return "", "", "", ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", "", ""
	}

	protocol := strings.ToLower(u.Scheme)
	if protocol != "https" && protocol != "http" {
		return "", "", "", ""
	}
	host := u.Host
	if host == "" {
		return "", "", "", ""
	}
	path := strings.TrimPrefix(u.Path, "/")

	username := ""
	if u.User != nil {
		username = u.User.Username()
		if pass, ok := u.User.Password(); ok && containsControlOrNewline(pass) {
			return "", "", "", ""
		}
	}

	if containsControlOrNewline(protocol) || containsControlOrNewline(host) ||
		containsControlOrNewline(path) || containsControlOrNewline(username) {
		return "", "", "", ""
	}

	return protocol, host, path, username
}

// stripUserInfo removes any userinfo from a URL so it can be handed to go-git
// without the credentials ending up in go-git's error messages. Credentials are
// passed via Auth instead.
func stripUserInfo(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return raw
	}

	u.User = nil

	return u.String()
}

func redactMalformedURL(raw string) string {
	schemeEnd := strings.Index(raw, "://")
	if schemeEnd < 0 {
		return raw
	}
	rest := raw[schemeEnd+3:]
	authority := rest
	if slash := strings.IndexByte(rest, '/'); slash >= 0 {
		authority = rest[:slash]
	}
	at := strings.LastIndexByte(authority, '@')
	if at < 0 {
		return raw
	}

	return raw[:schemeEnd+3] + "REDACTED@" + rest[at+1:]
}

// redactURL removes any userinfo (both username and password, including
// username-only PATs) from a URL so it can be safely logged or embedded in an
// error message.
func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return redactMalformedURL(raw)
	}
	if u.User == nil {
		return raw
	}
	if _, hasPass := u.User.Password(); hasPass {
		u.User = url.UserPassword("REDACTED", "REDACTED")
	} else {
		u.User = url.User("REDACTED")
	}

	return u.String()
}
