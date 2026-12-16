package action

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fatih/color"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRecipients(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	out.Stderr = buf
	stdout = buf
	color.NoColor = true
	defer func() {
		out.Stdout = os.Stdout
		out.Stderr = os.Stderr
		stdout = os.Stdout
	}()

	t.Run("print recipients tree", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, act.RecipientsPrint(ctx, gptest.CliCtx(ctx, t)))

		hint := `Hint: run 'gopass sync' to import any missing public keys`
		want := `gopass
└── 0xDEADBEEF`

		assert.Contains(t, buf.String(), hint)
		assert.Contains(t, buf.String(), want)
	})

	t.Run("complete recipients", func(t *testing.T) {
		defer buf.Reset()
		act.RecipientsComplete(ctx, gptest.CliCtx(ctx, t))
		want := "0xDEADBEEF\n"
		assert.Equal(t, want, buf.String())
	})

	t.Run("add recipients w/o args", func(t *testing.T) {
		defer buf.Reset()
		require.Error(t, act.RecipientsAdd(ctx, gptest.CliCtx(ctx, t)))
	})

	t.Run("remove recipients w/o args", func(t *testing.T) {
		defer buf.Reset()
		require.Error(t, act.RecipientsRemove(ctx, gptest.CliCtx(ctx, t)))
	})

	t.Run("add recipient 0xFEEDBEEF", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, act.RecipientsAdd(ctx, gptest.CliCtx(ctx, t, "0xFEEDBEEF")))
	})

	t.Run("add recipient 0xBEEFFEED", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, act.RecipientsAdd(ctx, gptest.CliCtx(ctx, t, "0xBEEFFEED")))
	})

	t.Run("remove recipient 0xDEADBEEF", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, act.RecipientsRemove(ctx, gptest.CliCtx(ctx, t, "0xDEADBEEF")))
	})

	t.Run("print recipients as JSON", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, act.RecipientsPrint(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"json": "true"})))
		var jsonOut []string
		require.NoError(t, json.Unmarshal(buf.Bytes(), &jsonOut))
		// after removing 0xDEADBEEF there should still be other recipients
		assert.NotNil(t, jsonOut)
	})
}

func TestRecipientsGpg(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping test in short mode.")
	}

	u := gptest.NewGUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)
	ctx = backend.WithCryptoBackend(ctx, backend.GPGCLI)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	require.NotNil(t, act)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	out.Stderr = buf
	stdout = buf
	color.NoColor = true
	defer func() {
		out.Stdout = os.Stdout
		out.Stderr = os.Stderr
		stdout = os.Stdout
	}()

	t.Run("print recipients tree", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, act.RecipientsPrint(ctx, gptest.CliCtx(ctx, t)))

		hint := `Hint: run 'gopass sync' to import any missing public keys`
		want := `gopass
└── BE73F104`

		assert.Contains(t, buf.String(), hint)
		assert.Contains(t, buf.String(), want)
	})

	t.Run("complete recipients", func(t *testing.T) {
		defer buf.Reset()
		act.RecipientsComplete(ctx, gptest.CliCtx(ctx, t))
		want := "BE73F104\n"
		assert.Equal(t, want, buf.String())
	})

	t.Run("add recipients w/o args", func(t *testing.T) {
		defer buf.Reset()
		require.Error(t, act.RecipientsAdd(ctx, gptest.CliCtx(ctx, t)))
	})

	t.Run("remove recipients w/o args", func(t *testing.T) {
		defer buf.Reset()
		require.Error(t, act.RecipientsRemove(ctx, gptest.CliCtx(ctx, t)))
	})

	t.Run("add recipient with missing key", func(t *testing.T) {
		defer buf.Reset()
		err := act.RecipientsAdd(ctx, gptest.CliCtx(ctx, t, "0xFEEDBEEF"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no key added")
	})

	t.Run("add recipient 0xBEEFFEED", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, act.RecipientsAdd(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"force": "true"}, "0xBEEFFEED")))
	})

	t.Run("remove recipient 0x82EBD945BE73F104", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, act.RecipientsRemove(ctx, gptest.CliCtx(ctx, t, "0x82EBD945BE73F104")))
	})

	t.Run("add recipient 0xFEEDFEED", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, act.RecipientsAdd(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"force": "true"}, "0xFEEDFEED")))
	})

	t.Run("remove recipient 0xFEEDFEED", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, act.RecipientsRemove(ctx, gptest.CliCtx(ctx, t, "0xFEEDFEED")))
	})

	t.Run("add recipient 0xFEEDFEED", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, act.RecipientsAdd(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"force": "true"}, "0xFEEDFEED")))
	})

	t.Run("remove recipient 0xFEEDFEED (force)", func(t *testing.T) {
		defer buf.Reset()
		require.NoError(t, act.RecipientsRemove(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"force": "true"}, "0xFEEDFEED")))
	})
}

func TestRecipientsAck(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	out.Stderr = buf
	color.NoColor = true
	defer func() {
		out.Stdout = os.Stdout
		out.Stderr = os.Stderr
	}()

	idFile := filepath.Join(u.StoreDir(""), ".plain-id")
	sub, err := act.Store.GetSubStore("")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(idFile, []byte("0xDEADBEEF\n"), 0o600))
	require.NoError(t, sub.AckRecipients(ctx))
	pinned := act.cfg.GetGlobal("recipients.hash")
	require.True(t, strings.HasPrefix(pinned, "v2:"))

	for _, tc := range []struct {
		name    string
		content string
		yes     bool
		wantOut string
		wantPin bool
	}{
		{name: "unchanged list", content: "0xDEADBEEF\n", wantPin: true},
		{name: "changed list, declined", content: "0xDEADBEEF\n0xFEEDBEEF\n", wantOut: "0xFEEDBEEF"},
		{name: "changed list, accepted", content: "0xDEADBEEF\n0xFEEDBEEF\n", yes: true, wantOut: "0xFEEDBEEF", wantPin: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer buf.Reset()
			require.NoError(t, act.cfg.Set("", "recipients.hash", pinned))
			require.NoError(t, act.cfg.Set("", "recipients.idfile", ".plain-id"))
			require.NoError(t, os.WriteFile(idFile, []byte(tc.content), 0o600))

			statuses, err := sub.RecipientPinStatuses(ctx)
			require.NoError(t, err)
			require.Len(t, statuses, 1)
			expectedNewHash := statuses[0].NewHash

			ctx := ctxutil.WithAlwaysYes(ctx, tc.yes)
			require.NoError(t, act.RecipientsAck(ctx, gptest.CliCtx(ctx, t)))

			if tc.wantOut == "" {
				assert.Empty(t, buf.String())
			} else {
				assert.Contains(t, buf.String(), tc.wantOut)
			}

			want := pinned
			if tc.wantPin {
				want = expectedNewHash
			}
			assert.Equal(t, want, act.cfg.GetGlobal("recipients.hash"))
			assert.NotEmpty(t, act.cfg.GetGlobal("recipients.idfile"), "recipients.idfile recorded")
		})
	}
}

func TestRecipientsAckInteractiveAndStoreScoped(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, false)
	ctx = ctxutil.WithInteractive(ctx, true)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	teamDir := u.StoreDir("team")
	require.NoError(t, u.InitStore("team"))
	require.NoError(t, act.Store.AddMount(ctx, "team", teamDir))

	rootSub, err := act.Store.GetSubStore("")
	require.NoError(t, err)
	teamSub, err := act.Store.GetSubStore("team")
	require.NoError(t, err)
	_, err = rootSub.GetRecipients(ctx, "")
	require.NoError(t, err)
	_, err = teamSub.GetRecipients(ctx, "")
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(filepath.Join(u.StoreDir(""), ".plain-id"), []byte("0xDEADBEEF\n0xFEEDBEEF\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(teamDir, ".plain-id"), []byte("0xDEADBEEF\n0xFEEDBEEF\n"), 0o600))

	buf := &bytes.Buffer{}
	origOut, origErr, origStdout, origStdin := out.Stdout, out.Stderr, stdout, termio.Stdin
	out.Stdout = buf
	out.Stderr = buf
	stdout = buf
	color.NoColor = true
	defer func() {
		out.Stdout = origOut
		out.Stderr = origErr
		stdout = origStdout
		termio.Stdin = origStdin
	}()

	// 1. Unknown --store must fail closed.
	err = act.RecipientsAck(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"store": "does-not-exist"}))
	require.Error(t, err)

	// 2. Declining confirmation on --store team must not update the pin.
	buf.Reset()
	termio.Stdin = strings.NewReader("n\n")
	require.NoError(t, act.RecipientsAck(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"store": "team"})))
	assert.Contains(t, buf.String(), "crypto: plain")
	assert.Contains(t, buf.String(), "+ 0xFEEDBEEF")
	_, err = teamSub.GetRecipients(ctx, "")
	require.Error(t, err, "declined ack must leave pin invalid")

	// 3. Accepting confirmation on --store team must update ONLY team's pin, leaving root unacknowledged.
	buf.Reset()
	termio.Stdin = strings.NewReader("y\n")
	require.NoError(t, act.RecipientsAck(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"store": "team"})))
	assert.Contains(t, buf.String(), "+ 0xFEEDBEEF")

	_, err = teamSub.GetRecipients(ctx, "")
	require.NoError(t, err, "acked store must now validate")

	_, err = rootSub.GetRecipients(ctx, "")
	require.Error(t, err, "root store must NOT have been silently acked by --store team")
}

func TestRecipientsAddAmbiguous(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	out.Stderr = buf
	color.NoColor = true
	defer func() {
		out.Stdout = os.Stdout
		out.Stderr = os.Stderr
	}()

	// The plain backend matches IDs by suffix, so BEEF selects two keys.
	for _, force := range []string{"false", "true"} {
		buf.Reset()
		require.Error(t, act.RecipientsAdd(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{"force": force}, "BEEF")))
		assert.Contains(t, buf.String(), "matches 2 keys")
	}

	assert.Equal(t, []string{"0xDEADBEEF"}, act.Store.ListRecipients(ctx, ""))
}

// keySetCrypto is a backend in which github:<user> names the keys of a user.
type keySetCrypto struct {
	backend.Crypto

	keys map[string][]string
}

func (k *keySetCrypto) NamesKeySet(id string) bool {
	return strings.HasPrefix(id, "github:")
}

func (k *keySetCrypto) FindRecipients(ctx context.Context, ids ...string) ([]string, error) {
	if len(ids) == 1 && k.NamesKeySet(ids[0]) {
		return k.keys[ids[0]], nil
	}

	return k.Crypto.FindRecipients(ctx, ids...)
}

type keySetLoader struct {
	backend.CryptoLoader

	keys map[string][]string
}

func (l keySetLoader) New(ctx context.Context) (backend.Crypto, error) {
	c, err := l.CryptoLoader.New(ctx)

	return &keySetCrypto{Crypto: c, keys: l.keys}, err
}

func TestRecipientsAddKeySet(t *testing.T) {
	keys := map[string][]string{
		"github:alice": {"ssh-ed25519 AAAA1", "ssh-ed25519 AAAA2"},
		"github:bob":   {"ssh-ed25519 BBBB1"},
	}

	orig, err := backend.CryptoRegistry.Get(backend.Plain)
	require.NoError(t, err)
	backend.CryptoRegistry.Register(backend.Plain, "plain", keySetLoader{CryptoLoader: orig, keys: keys})
	defer backend.CryptoRegistry.Register(backend.Plain, "plain", orig)

	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithAlwaysYes(ctx, true)
	ctx = ctxutil.WithInteractive(ctx, false)

	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)
	ctx = act.cfg.WithConfig(ctx)

	buf := &bytes.Buffer{}
	out.Stdout = buf
	out.Stderr = buf
	color.NoColor = true
	defer func() {
		out.Stdout = os.Stdout
		out.Stderr = os.Stderr
	}()

	want := make([]string, 1, 1+len(keys))
	want[0] = "0xDEADBEEF"
	for _, id := range []string{"github:alice", "github:bob"} {
		buf.Reset()
		require.NoError(t, act.RecipientsAdd(ctx, gptest.CliCtx(ctx, t, id)), "RecipientsAdd(%q)", id)

		assert.Contains(t, buf.String(), fmt.Sprintf("%s selects %d keys at the moment:", id, len(keys[id])))
		for _, key := range keys[id] {
			assert.Contains(t, buf.String(), "  "+key)
		}
		assert.NotContains(t, buf.String(), "matches")

		// The identifier is stored, not one of its keys.
		want = append(want, id)
		assert.Equal(t, want, act.Store.ListRecipients(ctx, ""))
	}
}
