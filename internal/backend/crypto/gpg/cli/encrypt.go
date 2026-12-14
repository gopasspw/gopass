package cli

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/debug"
)

// Encrypt will encrypt the given content for the recipients. If alwaysTrust is true
// the trust-model will be set to always as to avoid (annoying) "unusable public key"
// errors when encrypting.
func (g *GPG) Encrypt(ctx context.Context, plaintext []byte, recipients []string) ([]byte, error) {
	ctx, cancel := withTimeout(ctx, timeoutFromContext(ctx))
	defer cancel()

	args := make([]string, 0, len(g.args)+2+len(recipients))
	args = append(args, g.args...)
	args = append(args, "--encrypt")
	if gpg.IsAlwaysTrust(ctx) {
		// changing the trustmodel is possibly dangerous. A user should always
		// explicitly opt-in to do this
		args = append(args, "--trust-model=always")
	}

	buf := &bytes.Buffer{}
	if len(recipients) == 0 {
		return buf.Bytes(), errors.New("recipients list is empty")
	}
	alwaysTrust := gpg.IsAlwaysTrust(ctx)
	var badRecipients []string
	for _, r := range recipients {
		r = strings.TrimSpace(r)
		if r == "" || strings.HasPrefix(r, "-") {
			badRecipients = append(badRecipients, r)

			continue
		}
		kl, err := g.listKeys(ctx, "public", r)
		if err != nil {
			badRecipients = append(badRecipients, r)
			debug.Log("Failed to check key %s: %s", r, err)
			out.Warningf(ctx, "Not using unverified key %q for encryption: %s", out.Untrusted(r), err)

			continue
		}
		resolved, err := resolveEncryptRecipient(kl, r, alwaysTrust)
		if err != nil {
			badRecipients = append(badRecipients, r)
			debug.Log("Not using invalid key %q for encryption: %s", r, err)
			out.Warningf(ctx, "Not using invalid key %q for encryption: %s", out.Untrusted(r), err)

			continue
		}
		debug.Log("adding recipient %s (resolved: %s)", r, resolved)
		args = append(args, "--recipient="+resolved)
	}
	if len(badRecipients) == len(recipients) {
		return buf.Bytes(), errors.New("no valid and trusted recipients were found")
	}

	cmd := exec.CommandContext(ctx, g.binary, args...)
	configureCmdCancel(cmd)
	cmd.Stdin = bytes.NewReader(plaintext)
	cmd.Stdout = buf
	cmd.Stderr = io.MultiWriter(os.Stderr, debug.LogWriter)

	debug.V(1).Log("%s %+v", cmd.Path, cmd.Args)
	err := cmd.Run()
	if err != nil {
		debug.Log("GPG encrypt failed: %s %+v: %+v", cmd.Path, cmd.Args, err)
	} else if debug.IsEnabled() && isDebugLogSecretsEnabled() {
		debug.V(2).Log("%s", hex.Dump(buf.Bytes()))
	}

	return buf.Bytes(), err
}

func isDebugLogSecretsEnabled() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("GOPASS_DEBUG_LOG_SECRETS")))

	return v == "1" || v == "true"
}

func resolveEncryptRecipient(kl gpg.KeyList, r string, alwaysTrust bool) (string, error) {
	if strings.HasSuffix(r, "!") {
		matched, err := findForcedSubkeyMatches(kl, r, alwaysTrust)
		if err != nil {
			return "", err
		}
		if len(matched) == 0 {
			return "", errors.New("no usable subkey found (check expiration, revocation, parent key status, encryption capabilities, and trust)")
		}

		return matched[0], nil
	}

	fps := kl.UseableKeys(alwaysTrust).Fingerprints()
	if len(fps) == 0 {
		return "", errors.New("check its expiration date, its encryption capabilities and trust")
	}
	if len(fps) > 1 {
		return "", fmt.Errorf("matched %d keys (%s): %w", len(fps), strings.Join(fps, ", "), backend.ErrAmbiguousRecipient)
	}

	return fps[0], nil
}
