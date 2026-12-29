package age

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync/atomic"

	"filippo.io/age"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
)

// testScryptWorkFactor overrides filippo.io/age's default scrypt work factor
// during Go tests when > 0. Production binaries leave this at 0.
var testScryptWorkFactor atomic.Int64

// ScryptWorkFactorForTesting returns the configured test scrypt work factor
// override (0 means filippo.io/age's production default).
func ScryptWorkFactorForTesting() int {
	return int(testScryptWorkFactor.Load())
}

// SetScryptWorkFactorForTesting sets the scrypt work factor used when
// encrypting the local age keyring inside Go test binaries (where testing.Init
// has registered -test.v). It panics if called outside of tests or with an
// out-of-range work factor.
func SetScryptWorkFactorForTesting(wf int) {
	if flag.Lookup("test.v") == nil {
		panic("age: SetScryptWorkFactorForTesting called outside of tests")
	}
	if wf < 0 || wf > 18 {
		panic(fmt.Sprintf("age: invalid test scrypt work factor %d", wf))
	}
	testScryptWorkFactor.Store(int64(wf))
}

// ErrNoLocalIdentity is returned when none of the local identities is among
// the effective recipients of a store. Encrypting in that situation would
// create a secret the local user cannot decrypt, so we refuse to do so
// unless the force flag is set.
var ErrNoLocalIdentity = errors.New("none of the local age identities is among the recipients of this store; you would not be able to decrypt this secret. Use --force to encrypt anyway")

// Encrypt will encrypt the given payload.
func (a *Age) Encrypt(ctx context.Context, plaintext []byte, recipients []string) ([]byte, error) {
	// fetch the recipients of our own identities. These are NOT added to the
	// recipients (see https://github.com/gopasspw/gopass/issues/3392), we only
	// use them to check that we will be able to decrypt the secret later.
	idRecps, err := a.IdentityRecipients(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch identity recipients for encryption: %w", err)
	}

	if err := a.checkPlugins(ctx, recipients, idRecps); err != nil {
		return nil, err
	}

	// parse the most specific recipients file and add it to the final
	// recipients, too.
	recp, err := a.parseRecipients(ctx, recipients)
	if err != nil {
		return nil, fmt.Errorf("failed to parse recipients file for encryption: %w", err)
	}

	if !ctxutil.IsForce(ctx) && !hasAnyRecipient(recp, idRecps) {
		return nil, ErrNoLocalIdentity
	}

	// dedupe also order recipients so that native ones are first
	recp = dedupe(recp)

	return a.encrypt(plaintext, recp...)
}

// hasAnyRecipient returns true if any of the local identity recipients is
// already among the effective recipients.
func hasAnyRecipient(recp, idRecps []age.Recipient) bool {
	if len(idRecps) < 1 {
		// no local identities, nothing to check.
		return true
	}

	effective := make(map[string]struct{}, len(recp))
	for _, r := range recp {
		if s, ok := r.(fmt.Stringer); ok {
			effective[s.String()] = struct{}{}
		}
	}

	for _, r := range idRecps {
		if s, ok := r.(fmt.Stringer); ok {
			if _, found := effective[s.String()]; found {
				return true
			}
		}
	}

	return false
}

// identityBasedRecipientString is the placeholder returned by
// filippo.io/age/plugin's identity-derived recipients when String() is called.
// Distinct identity-based recipients all share this placeholder string and must
// not be collapsed by dedupe.
const identityBasedRecipientString = "<identity-based recipient>"

// dedupe removes duplicate recipients that implement fmt.Stringer (such as
// native age, plugin, and SSH recipients). Recipients that do not implement
// fmt.Stringer or that return the shared "<identity-based recipient>"
// placeholder are preserved as-is.
func dedupe(recp []age.Recipient) []age.Recipient {
	out := make([]age.Recipient, 0, len(recp))
	set := make(map[string]age.Recipient, len(recp))
	for _, r := range recp {
		k, ok := r.(fmt.Stringer)
		// handle recipients that do not implement fmt.Stringer or share the
		// placeholder string from identity-based plugin recipients.
		if !ok || k.String() == identityBasedRecipientString {
			out = append(out, r)

			continue
		}
		set[k.String()] = r
	}

	for _, r := range set {
		out = append(out, r)
	}

	// we make sure they are sorted so that age1 identities are first,
	// because age by default tries to decrypt in the order of the stanzas,
	// and if we do have a native identity on our machine, we probably want to
	// use that first before using a hardware token which might require a PIN.
	slices.SortFunc(out, func(a, b age.Recipient) int {
		i, oka := a.(fmt.Stringer)
		j, okb := b.(fmt.Stringer)

		// handle recipients without fmt.Stringer, we want them at the bottom
		if !oka && !okb {
			return 0
		}
		if !oka {
			return 1
		}
		if !okb {
			return -1
		}
		// yubikey identities are typically longer
		if d := len(i.String()) - len(j.String()); d != 0 {
			return d
		}

		return strings.Compare(i.String(), j.String())
	})
	debug.Log("in: %s - out: %s", safeRecipientList(recp), safeRecipientList(out))

	return out
}

func (a *Age) encrypt(plaintext []byte, recp ...age.Recipient) ([]byte, error) {
	out := &bytes.Buffer{}
	w, err := age.Encrypt(out, recp...)
	if err != nil {
		return nil, err
	}
	n, err := w.Write(plaintext)
	if err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	debug.Log("Encrypted %d bytes of plaintext to %d bytes of ciphertext for %s", n, out.Len(), safeRecipientList(recp))

	return out.Bytes(), nil
}

func (a *Age) encryptFile(ctx context.Context, filename string, plaintext []byte, confirm bool, pwcb func(string, bool) ([]byte, error)) error {
	recipients, err := a.keyringRecipients(ctx)
	if err != nil {
		return err
	}
	recipientProtected := len(recipients) > 0
	var reviewedRecipients []string
	if recipientProtected {
		reviewedRecipients = normalizedKeyringRecipients(ctx)
		if err := reviewKeyringRecipients(ctx, filename, reviewedRecipients); err != nil {
			return err
		}
	}
	if !recipientProtected {
		if err := requirePassphraseKeyring(filename); err != nil {
			return err
		}
		pw, err := pwcb(filename, confirm)
		if err != nil {
			return err
		}
		recipient, err := a.newScryptRecipient(string(pw))
		if err != nil {
			return err
		}
		recipients = []age.Recipient{recipient}
	}

	buf, err := a.encrypt(plaintext, recipients...)
	if err != nil {
		return err
	}

	if recipientProtected {
		if err := a.verifyKeyringProtection(ctx, buf, plaintext); err != nil {
			return err
		}
	}

	if err := writeEncryptedKeyring(filename, buf); err != nil {
		return err
	}
	if recipientProtected {
		return saveKeyringReview(filename, reviewedRecipients, buf)
	}

	return nil
}

func (a *Age) newScryptRecipient(password string) (*age.ScryptRecipient, error) {
	if a.scryptRecipientFactory != nil {
		return a.scryptRecipientFactory(password)
	}

	recipient, err := age.NewScryptRecipient(password)
	if err != nil {
		return nil, err
	}
	if wf := int(testScryptWorkFactor.Load()); wf > 0 && flag.Lookup("test.v") != nil {
		recipient.SetWorkFactor(wf)
	}

	return recipient, nil
}

// requirePassphraseKeyring prevents an omitted setting from silently replacing
// hardware protection with a passphrase during an identity mutation.
func requirePassphraseKeyring(filename string) error {
	ciphertext, err := os.ReadFile(filename)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	passphrase, err := keyringUsesPassphrase(ciphertext)
	if err != nil {
		return err
	}
	if !passphrase {
		return fmt.Errorf("age.keyring-recipients is required to save an existing recipient-encrypted keyring")
	}

	return nil
}
