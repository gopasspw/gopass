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
			debug.Log("Failed to check key %s. Adding anyway. %s", r, err)
		} else if !hasUseableRecipient(kl, r, alwaysTrust) {
			badRecipients = append(badRecipients, r)
			errmsg := fmt.Sprintf("Not using invalid key %q for encryption. Check its expiration date, its encryption capabilities and trust.", r)
			debug.Log(errmsg)
			out.Warningf(ctx, errmsg)

			continue
		}
		debug.Log("adding recipient %s", r)
		args = append(args, "--recipient="+r)
	}
	if len(badRecipients) == len(recipients) {
		return buf.Bytes(), errors.New("no valid and trusted recipients were found")
	}

	cmd := exec.CommandContext(ctx, g.binary, args...)
	cmd.Stdin = bytes.NewReader(plaintext)
	// the encrypted blob as an hexdump and errors are printed to the log file, and to stdout
	hexLogger := hex.Dumper(debug.LogWriter)
	cmd.Stdout = io.MultiWriter(buf, hexLogger)
	cmd.Stderr = io.MultiWriter(os.Stderr, debug.LogWriter)

	debug.V(1).Log("%s %+v", cmd.Path, cmd.Args)
	err := cmd.Run()
	_ = hexLogger.Close()
	if err != nil {
		debug.Log("GPG encrypt failed: %s %+v: %+v", cmd.Path, cmd.Args, err)
	}

	return buf.Bytes(), err
}

func hasUseableRecipient(kl gpg.KeyList, r string, alwaysTrust bool) bool {
	if !strings.HasSuffix(r, "!") {
		return len(kl.UseableKeys(alwaysTrust)) > 0
	}

	for _, k := range kl {
		if sk, ok := k.MatchSubKey(r); ok {
			if sk.IsUseable(alwaysTrust) {
				return true
			}

			continue
		}
		if k.IsUseable(alwaysTrust) {
			return true
		}
	}

	return false
}
