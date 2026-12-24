package action

import (
	"bytes"
	"context"
	stded25519 "crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/blang/semver/v4"
	"github.com/gopasspw/gopass/internal/backend"
	agebackend "github.com/gopasspw/gopass/internal/backend/crypto/age"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	openpgpbe "github.com/gopasspw/gopass/internal/backend/crypto/gpg/openpgp"
	"github.com/gopasspw/gopass/internal/backend/storage/gogit"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/pkg/pair"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/gopasspw/gopass/tests/gptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gossh "golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

type staticAgeProvider struct {
	id *age.X25519Identity
}

func (p *staticAgeProvider) Identities(context.Context) ([]age.Identity, error) {
	return []age.Identity{p.id}, nil
}

func (p *staticAgeProvider) Recipients(context.Context) ([]string, error) {
	return []string{p.id.Recipient().String()}, nil
}

func (p *staticAgeProvider) Lock() error { return nil }

type pairTestEnv struct {
	act            *Action
	desktopAgeID   *age.X25519Identity
	desktopPGPFP   string
	desktopPGPDir  string
	rootDir        string
	workDir        string
	knownHostsFile string
	knownHostFP    string
	now            time.Time
}

func setupPairTestEnv(t *testing.T, includeWorkPGP bool) (context.Context, *pairTestEnv) {
	t.Helper()

	home := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", home)
	t.Setenv("GOPASS_GPG_BACKEND", "openpgp")
	t.Setenv("GOPASS_GIT_BACKEND", "gogit")

	now := time.Now().UTC().Truncate(time.Second)

	desktopAgeID, err := age.GenerateX25519Identity()
	require.NoError(t, err)

	cfg := config.NewInMemory()
	rootDir := filepath.Join(home, "store-root")
	require.NoError(t, cfg.SetPath(rootDir))
	require.NoError(t, cfg.Set("", "core.autopush", "false"))
	require.NoError(t, cfg.Set("", "core.exportkeys", "true"))

	ctx := cfg.WithConfig(t.Context())
	ctx = ctxutil.WithInteractive(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	ctx = ctxutil.WithUsername(ctx, "Test User")
	ctx = ctxutil.WithEmail(ctx, "test@example.com")
	ctx = gpg.WithAlwaysTrust(ctx, true)
	ctx = agebackend.WithIdentityProvider(ctx, &staticAgeProvider{id: desktopAgeID})

	// Initialize age + gogit root store.
	_, err = gogit.Init(ctx, rootDir, "Test User", "test@example.com")
	require.NoError(t, err)
	rootInitCtx := backend.WithCryptoBackend(backend.WithStorageBackend(ctx, backend.GoGit), backend.Age)
	act, err := newAction(cfg, semver.Version{}, false)
	require.NoError(t, err)
	require.NoError(t, act.Store.Init(rootInitCtx, "", rootDir, desktopAgeID.Recipient().String()))

	rootSub, err := act.Store.GetSubStore("")
	require.NoError(t, err)
	require.NoError(t, rootSub.Storage().AddRemote(ctx, "origin", "git@github.com:example/pass-root.git"))

	sec := secrets.NewAKV()
	sec.SetPassword("root-secret-value-42")
	require.NoError(t, act.Store.Set(ctx, "foo/bar", sec))

	env := &pairTestEnv{
		act:          act,
		desktopAgeID: desktopAgeID,
		rootDir:      rootDir,
		now:          now,
	}

	if includeWorkPGP {
		// Initialize desktop pure-Go OpenPGP identity in GOPASS_HOMEDIR's config dir.
		pgpDir := filepath.Join(home, ".config", "gopass", "openpgp")
		o, err := openpgpbe.New(openpgpbe.Config{Dir: pgpDir})
		require.NoError(t, err)
		desktopPGPFP, err := o.GenerateIdentity(ctx, "Desktop User", "desktop@example.com", "")
		require.NoError(t, err)

		workDir := filepath.Join(home, "store-work")
		_, err = gogit.Init(ctx, workDir, "Test User", "test@example.com")
		require.NoError(t, err)
		workInitCtx := backend.WithCryptoBackend(backend.WithStorageBackend(ctx, backend.GoGit), backend.OpenPGP)
		require.NoError(t, act.Store.Init(workInitCtx, "work", workDir, desktopPGPFP))
		require.NoError(t, act.Store.AddMount(ctx, "work", workDir))

		workSub, err := act.Store.GetSubStore("work")
		require.NoError(t, err)
		require.NoError(t, workSub.Storage().AddRemote(ctx, "origin", "https://git.example.com/team/work.git"))

		wsec := secrets.NewAKV()
		wsec.SetPassword("work-secret-value-99")
		require.NoError(t, act.Store.Set(ctx, "work/api", wsec))

		env.desktopPGPFP = desktopPGPFP
		env.desktopPGPDir = pgpDir
		env.workDir = workDir
	}

	// Write a temporary known_hosts file with a pinned host key for github.com.
	hostPub, _, err := stded25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	sshHostPub, err := gossh.NewPublicKey(hostPub)
	require.NoError(t, err)
	khPath := filepath.Join(home, "known_hosts")
	khLine := knownhosts.Line([]string{"github.com"}, sshHostPub) + "\n"
	require.NoError(t, os.WriteFile(khPath, []byte(khLine), 0o600))

	env.knownHostsFile = khPath
	env.knownHostFP = gossh.FingerprintSHA256(sshHostPub)

	act.pairH.nowFn = func() time.Time { return now }
	act.pairH.scryptWorkFactor = pair.MinScryptWorkFactor
	act.pairH.knownHostsFilesFn = func() []string { return []string{khPath} }

	return ctx, env
}

func TestPairCommandRegistration(t *testing.T) {
	u := gptest.NewUnitTester(t)

	ctx := config.NewContextInMemory()
	ctx = ctxutil.WithInteractive(ctx, false)
	act, err := newMock(ctx, u.StoreDir(""))
	require.NoError(t, err)

	cmd := findCommand(act.GetCommands(), "pair")
	require.NotNil(t, cmd)
	assert.NotEmpty(t, cmd.Usage)
	assert.NotEmpty(t, cmd.Description)
	assert.NotNil(t, cmd.Before)
}

func TestPairModeA_AgeAndOpenPGP_EndToEnd(t *testing.T) {
	baseCtx, env := setupPairTestEnv(t, true)

	var stdoutBuf, stderrBuf bytes.Buffer
	ctx := out.WithWriter(baseCtx, &stdoutBuf, &stderrBuf)

	const transferPass = "one-time-passphrase-2026"
	ctx = termio.WithPassPromptFunc(ctx, func(_ context.Context, _ string) (string, error) {
		return transferPass, nil
	})
	env.act.pairH.askBoolFn = func(c context.Context, _ string, _ bool) (bool, error) {
		assert.False(t, ctxutil.IsAlwaysYes(c), "AlwaysYes must be stripped during explicit confirmation")

		return true, nil
	}

	cmd := gptest.CliCtxWithFlags(ctx, t, map[string]string{
		"device":   "Pixel 9",
		"mounts":   "root,work",
		"ttl":      "15m",
		"readonly": "true",
		"ssh":      "true",
		"no-qr":    "true",
	})

	require.NoError(t, env.act.Pair(ctx, cmd))

	// Diagnostics & SSH deploy pubkey must go to stderr, NOT stdout.
	assert.Contains(t, stderrBuf.String(), "Pixel 9")
	assert.Contains(t, stderrBuf.String(), "ssh-ed25519 ")
	assert.NotContains(t, stderrBuf.String(), env.desktopAgeID.String())
	assert.NotContains(t, stdoutBuf.String(), env.desktopAgeID.String())

	// Reassemble GP1 frames from stdout.
	asm := pair.NewFrameAssembler()
	lines := strings.Split(strings.TrimSpace(stdoutBuf.String()), "\n")
	require.NotEmpty(t, lines)
	for _, line := range lines {
		_, addErr := asm.Add(strings.TrimSpace(line))
		require.NoError(t, addErr)
	}
	require.True(t, asm.Complete())

	sealed, err := asm.Bytes()
	require.NoError(t, err)

	bundle, err := pair.OpenProvisionBundle(sealed, []byte(transferPass), pair.WithNow(func() time.Time {
		return env.now.Add(2 * time.Minute)
	}))
	require.NoError(t, err)
	defer bundle.Zero()

	assert.Equal(t, "Pixel 9", bundle.DeviceName)
	assert.Equal(t, env.now.Add(15*time.Minute), bundle.ExpiresAt)
	require.NotEmpty(t, bundle.AgeIdentity)
	require.NotEmpty(t, bundle.OpenPGPPrivateKey)
	require.NotEmpty(t, bundle.SSHPrivateKey)

	// Ephemeral mobile keys MUST NEVER be desktop's primary keys.
	assert.NotEqual(t, env.desktopAgeID.String(), string(bundle.AgeIdentity))

	mobileAgeID, err := age.ParseX25519Identity(string(bundle.AgeIdentity))
	require.NoError(t, err)

	// Verify SSH private key parses cleanly and matches stderr pubkey.
	signer, err := gossh.ParsePrivateKey(bundle.SSHPrivateKey)
	require.NoError(t, err)
	expectedSSHPub := strings.TrimSpace(string(gossh.MarshalAuthorizedKey(signer.PublicKey())))
	assert.Contains(t, stderrBuf.String(), expectedSSHPub)

	// Verify mounts metadata, v2 pins, SSH host fingerprints, and .public-keys/.
	require.Len(t, bundle.Mounts, 2)
	rootM := bundle.Mounts[0]
	assert.Empty(t, rootM.Alias)
	assert.Equal(t, "age", rootM.CryptoBackend)
	assert.Equal(t, "git@github.com:example/pass-root.git", rootM.RemoteURL)
	assert.True(t, rootM.ReadOnly)
	assert.Contains(t, rootM.SSHHostFingerprints, env.knownHostFP)
	assert.True(t, strings.HasPrefix(rootM.RecipientPins[".age-recipients"], "v2:"))

	workM := bundle.Mounts[1]
	assert.Equal(t, "work", workM.Alias)
	assert.Equal(t, "gpg", workM.CryptoBackend)
	assert.Equal(t, "https://git.example.com/team/work.git", workM.RemoteURL)
	assert.True(t, workM.ReadOnly)
	assert.True(t, strings.HasPrefix(workM.RecipientPins[".gpg-id"], "v2:"))
	assert.NotEmpty(t, workM.PublicKeys)

	// Prove the freshly provisioned mobile age key can decrypt foo/bar.
	rootCipher, err := os.ReadFile(filepath.Join(env.rootDir, "foo", "bar.age"))
	require.NoError(t, err)
	r, err := age.Decrypt(bytes.NewReader(rootCipher), mobileAgeID)
	require.NoError(t, err)
	plainRoot, err := io.ReadAll(r)
	require.NoError(t, err)
	assert.Contains(t, string(plainRoot), "root-secret-value-42")

	// Prove the freshly provisioned mobile OpenPGP key is NOT desktop's key and
	// can decrypt work/api.gpg.
	mobileEntities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(bundle.OpenPGPPrivateKey))
	require.NoError(t, err)
	require.Len(t, mobileEntities, 1)
	mobileFP := fmt.Sprintf("%X", mobileEntities[0].PrimaryKey.Fingerprint)
	assert.NotEqual(t, env.desktopPGPFP, mobileFP)

	workCipher, err := os.ReadFile(filepath.Join(env.workDir, "api.gpg"))
	require.NoError(t, err)
	md, err := openpgp.ReadMessage(bytes.NewReader(workCipher), mobileEntities, nil, nil)
	require.NoError(t, err)
	plainWork, err := io.ReadAll(md.UnverifiedBody)
	require.NoError(t, err)
	assert.Contains(t, string(plainWork), "work-secret-value-99")
}

func TestPairModeA_OutFileAndCompactQR(t *testing.T) {
	t.Run("out file 0600 and refuses symlink", func(t *testing.T) {
		baseCtx, env := setupPairTestEnv(t, false)
		var stdoutBuf, stderrBuf bytes.Buffer
		ctx := out.WithWriter(baseCtx, &stdoutBuf, &stderrBuf)

		const pw = "file-transfer-secret"
		ctx = termio.WithPassPromptFunc(ctx, func(context.Context, string) (string, error) { return pw, nil })
		env.act.pairH.askBoolFn = func(context.Context, string, bool) (bool, error) { return true, nil }

		outPath := filepath.Join(t.TempDir(), "pair.age")
		cmd := gptest.CliCtxWithFlags(ctx, t, map[string]string{
			"device": "iPhone 16",
			"out":    outPath,
		})
		require.NoError(t, env.act.Pair(ctx, cmd))
		assert.Empty(t, stdoutBuf.String(), "--out should not write QR frames to stdout")

		fi, err := os.Lstat(outPath)
		require.NoError(t, err)
		if runtime.GOOS != "windows" {
			assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
		}

		sealed, err := os.ReadFile(outPath)
		require.NoError(t, err)
		bundle, err := pair.OpenProvisionBundle(sealed, []byte(pw), pair.WithNow(func() time.Time { return env.now }))
		require.NoError(t, err)
		defer bundle.Zero()
		assert.Equal(t, "iPhone 16", bundle.DeviceName)

		// Symlink --out target must be refused.
		if runtime.GOOS != "windows" {
			target := filepath.Join(t.TempDir(), "target.age")
			require.NoError(t, os.WriteFile(target, []byte("x"), 0o600))
			link := filepath.Join(t.TempDir(), "link.age")
			require.NoError(t, os.Symlink(target, link))

			err = env.act.Pair(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{
				"device": "iPhone 16",
				"out":    link,
			}))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "symbolic link")
		}
	})

	t.Run("compact unicode half-block QR output", func(t *testing.T) {
		baseCtx, env := setupPairTestEnv(t, false)
		var stdoutBuf, stderrBuf bytes.Buffer
		ctx := out.WithWriter(baseCtx, &stdoutBuf, &stderrBuf)

		ctx = termio.WithPassPromptFunc(ctx, func(context.Context, string) (string, error) { return "qr-passphrase", nil })
		env.act.pairH.askBoolFn = func(context.Context, string, bool) (bool, error) { return true, nil }

		cmd := gptest.CliCtxWithFlags(ctx, t, map[string]string{
			"device": "Pixel 9",
		})
		require.NoError(t, env.act.Pair(ctx, cmd))

		assert.Contains(t, stderrBuf.String(), "Pairing QR Frame 1/")
		assert.True(t, strings.ContainsAny(stdoutBuf.String(), "█▀▄"), "stdout should contain compact Unicode half-block QR glyphs")
	})
}

func TestPairModeB_URIAndFile_EndToEnd(t *testing.T) {
	baseCtx, env := setupPairTestEnv(t, true)

	// Device generates its own age + Curve25519 OpenPGP + Ed25519 SSH keys locally.
	devAgeID, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	devPGPFP, devPGPPub, devPGPPriv, err := generateEphemeralOpenPGP("Fairphone 5", func() time.Time { return env.now })
	require.NoError(t, err)
	defer clear(devPGPPriv)
	devSSHPub, devSSHPriv, err := generateEphemeralSSH("Fairphone 5")
	require.NoError(t, err)
	defer clear(devSSHPriv)

	req, err := pair.NewPairRequest("Fairphone 5", devAgeID.Recipient().String(), pair.WithNow(func() time.Time { return env.now }))
	require.NoError(t, err)
	req.OpenPGPFingerprint = devPGPFP
	req.OpenPGPPubKeyB64 = base64.StdEncoding.EncodeToString(devPGPPub)
	req.SSHPubKey = devSSHPub

	uri, err := pair.EncodePairRequestURI(req)
	require.NoError(t, err)

	reqJSON, err := pair.MarshalPairRequest(req)
	require.NoError(t, err)
	reqFile := filepath.Join(t.TempDir(), "device.gopass-pair-req")
	require.NoError(t, os.WriteFile(reqFile, reqJSON, 0o600))

	for _, tc := range []struct {
		name  string
		input string
	}{
		{name: "URI input", input: uri},
		{name: "file input (re-pair idempotent)", input: reqFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdoutBuf, stderrBuf bytes.Buffer
			ctx := out.WithWriter(baseCtx, &stdoutBuf, &stderrBuf)
			env.act.pairH.askBoolFn = func(c context.Context, _ string, _ bool) (bool, error) {
				assert.False(t, ctxutil.IsAlwaysYes(c))

				return true, nil
			}

			cmd := gptest.CliCtxWithFlags(ctx, t, map[string]string{
				"request": tc.input,
				"mounts":  "root,work",
				"no-qr":   "true",
			})
			require.NoError(t, env.act.Pair(ctx, cmd))

			assert.Contains(t, stderrBuf.String(), "Fairphone 5")
			assert.Contains(t, stderrBuf.String(), devAgeID.Recipient().String())
			assert.Contains(t, stderrBuf.String(), devPGPFP)

			asm := pair.NewFrameAssembler()
			for line := range strings.SplitSeq(strings.TrimSpace(stdoutBuf.String()), "\n") {
				_, addErr := asm.Add(strings.TrimSpace(line))
				require.NoError(t, addErr)
			}
			sealed, err := asm.Bytes()
			require.NoError(t, err)

			resp, err := pair.OpenPairResponse(sealed, req.Nonce, devAgeID, pair.WithNow(func() time.Time {
				return env.now.Add(1 * time.Minute)
			}))
			require.NoError(t, err)
			defer resp.Zero()

			assert.Equal(t, req.Nonce, resp.Nonce)
			require.Len(t, resp.Mounts, 2)
			assert.True(t, strings.HasPrefix(resp.Mounts[0].RecipientPins[".age-recipients"], "v2:"))
			assert.True(t, strings.HasPrefix(resp.Mounts[1].RecipientPins[".gpg-id"], "v2:"))
		})
	}

	// Prove device's own age and OpenPGP keys can decrypt the re-encrypted stores.
	rootCipher, err := os.ReadFile(filepath.Join(env.rootDir, "foo", "bar.age"))
	require.NoError(t, err)
	r, err := age.Decrypt(bytes.NewReader(rootCipher), devAgeID)
	require.NoError(t, err)
	plainRoot, err := io.ReadAll(r)
	require.NoError(t, err)
	assert.Contains(t, string(plainRoot), "root-secret-value-42")

	devEntities, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(devPGPPriv))
	require.NoError(t, err)
	workCipher, err := os.ReadFile(filepath.Join(env.workDir, "api.gpg"))
	require.NoError(t, err)
	md, err := openpgp.ReadMessage(bytes.NewReader(workCipher), devEntities, nil, nil)
	require.NoError(t, err)
	plainWork, err := io.ReadAll(md.UnverifiedBody)
	require.NoError(t, err)
	assert.Contains(t, string(plainWork), "work-secret-value-99")
}

func TestPairSecurityInvariants(t *testing.T) {
	t.Run("always-yes never bypasses confirmation when non-interactive", func(t *testing.T) {
		baseCtx, env := setupPairTestEnv(t, false)
		var stdoutBuf, stderrBuf bytes.Buffer
		ctx := out.WithWriter(baseCtx, &stdoutBuf, &stderrBuf)
		ctx = ctxutil.WithAlwaysYes(ctx, true)
		ctx = ctxutil.WithInteractive(ctx, false)

		beforeRecps := env.act.Store.ListRecipients(ctx, "")
		err := env.act.Pair(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{
			"device": "Pixel 9",
			"no-qr":  "true",
		}))
		require.Error(t, err)
		assert.Equal(t, beforeRecps, env.act.Store.ListRecipients(ctx, ""), "recipients must not change when confirmation fails")
	})

	t.Run("always-yes never bypasses interactive confirmation when user declines", func(t *testing.T) {
		baseCtx, env := setupPairTestEnv(t, false)
		var stdoutBuf, stderrBuf bytes.Buffer
		ctx := out.WithWriter(baseCtx, &stdoutBuf, &stderrBuf)
		ctx = ctxutil.WithAlwaysYes(ctx, true)
		ctx = ctxutil.WithInteractive(ctx, true)

		var sawAlwaysYes bool
		var sawSSHPrompt bool
		var sawConfirmPrompt bool
		env.act.pairH.askBoolFn = func(c context.Context, prompt string, def bool) (bool, error) {
			if ctxutil.IsAlwaysYes(c) {
				sawAlwaysYes = true
			}
			if strings.Contains(prompt, "SSH deploy key") {
				sawSSHPrompt = true
				assert.True(t, def, "SSH deploy key prompt should default to true for SSH mounts")
			} else {
				sawConfirmPrompt = true
				assert.False(t, def, "security confirmation default must be false")
			}

			return false, nil
		}

		beforeRecps := env.act.Store.ListRecipients(ctx, "")
		err := env.act.Pair(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{
			"device": "Pixel 9",
			"no-qr":  "true",
		}))
		require.Error(t, err)
		assert.True(t, sawSSHPrompt, "SSH deploy key prompt should have been shown")
		assert.True(t, sawConfirmPrompt, "security confirmation prompt should have been shown")
		assert.False(t, sawAlwaysYes, "AlwaysYes must be cleared before asking for confirmation")
		assert.Equal(t, beforeRecps, env.act.Store.ListRecipients(ctx, ""))
	})

	t.Run("honors core.readonly from user config", func(t *testing.T) {
		baseCtx, env := setupPairTestEnv(t, false)
		require.NoError(t, env.act.cfg.Set("", "core.readonly", "true"))

		var stdoutBuf, stderrBuf bytes.Buffer
		ctx := out.WithWriter(baseCtx, &stdoutBuf, &stderrBuf)
		env.act.pairH.askBoolFn = func(context.Context, string, bool) (bool, error) {
			t.Fatal("must refuse core.readonly mount before prompting")

			return false, nil
		}

		err := env.act.Pair(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{
			"device": "Pixel 9",
		}))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "core.readonly")
	})

	t.Run("honors core.readonly on a mounted substore", func(t *testing.T) {
		baseCtx, env := setupPairTestEnv(t, true)
		require.NoError(t, env.act.cfg.Set("work", "core.readonly", "true"))

		var stdoutBuf, stderrBuf bytes.Buffer
		ctx := out.WithWriter(baseCtx, &stdoutBuf, &stderrBuf)
		env.act.pairH.askBoolFn = func(context.Context, string, bool) (bool, error) {
			t.Fatal("must refuse core.readonly substore mount before prompting")

			return false, nil
		}

		err := env.act.Pair(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{
			"device": "Pixel 9",
			"mounts": "root,work",
		}))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "core.readonly")
	})

	t.Run("rejects duplicate and unknown mounts", func(t *testing.T) {
		baseCtx, env := setupPairTestEnv(t, false)
		var stdoutBuf, stderrBuf bytes.Buffer
		ctx := out.WithWriter(baseCtx, &stdoutBuf, &stderrBuf)

		err := env.act.Pair(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{
			"device": "Pixel 9",
			"mounts": "root,root",
		}))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "duplicate")

		err = env.act.Pair(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{
			"device": "Pixel 9",
			"mounts": "nonexistent",
		}))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not found")
	})

	t.Run("mode B rejects missing OpenPGP key for gpg mount", func(t *testing.T) {
		baseCtx, env := setupPairTestEnv(t, true)
		var stdoutBuf, stderrBuf bytes.Buffer
		ctx := out.WithWriter(baseCtx, &stdoutBuf, &stderrBuf)

		devAge, err := age.GenerateX25519Identity()
		require.NoError(t, err)
		req, err := pair.NewPairRequest("AgeOnlyPhone", devAge.Recipient().String(), pair.WithNow(func() time.Time { return env.now }))
		require.NoError(t, err)
		uri, err := pair.EncodePairRequestURI(req)
		require.NoError(t, err)

		err = env.act.Pair(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{
			"request": uri,
			"mounts":  "work",
		}))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "openpgp")
	})

	t.Run("rejects plain crypto backend", func(t *testing.T) {
		u := gptest.NewUnitTester(t)
		ctx := config.NewContextInMemory()
		ctx = ctxutil.WithInteractive(ctx, true)
		act, err := newMock(ctx, u.StoreDir(""))
		require.NoError(t, err)
		ctx = act.cfg.WithConfig(ctx)

		err = act.Pair(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{
			"device": "Pixel 9",
		}))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unsupported crypto backend")
	})

	t.Run("rejects insecure http remote URL", func(t *testing.T) {
		baseCtx, env := setupPairTestEnv(t, false)
		sub, err := env.act.Store.GetSubStore("")
		require.NoError(t, err)
		require.NoError(t, sub.Storage().RemoveRemote(baseCtx, "origin"))
		require.NoError(t, sub.Storage().AddRemote(baseCtx, "origin", "http://insecure.example.com/store.git"))

		err = env.act.Pair(baseCtx, gptest.CliCtxWithFlags(baseCtx, t, map[string]string{
			"device": "Pixel 9",
		}))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not allowed")
	})

	t.Run("rejects invalid TTL and Bidi device name and empty passphrase", func(t *testing.T) {
		baseCtx, env := setupPairTestEnv(t, false)
		var stdoutBuf, stderrBuf bytes.Buffer
		ctx := out.WithWriter(baseCtx, &stdoutBuf, &stderrBuf)

		for _, badTTL := range []string{"0s", "-5m", "48h", "not-a-duration"} {
			err := env.act.Pair(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{
				"device": "Pixel 9",
				"ttl":    badTTL,
			}))
			require.Error(t, err, "ttl %q should fail", badTTL)
		}

		err := env.act.Pair(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{
			"device": "Pixel\u202e9",
		}))
		require.Error(t, err)

		// Empty passphrase must fail before adding recipient.
		beforeRecps := env.act.Store.ListRecipients(ctx, "")
		ctxEmpty := termio.WithPassPromptFunc(ctx, func(context.Context, string) (string, error) { return "", nil })
		env.act.pairH.askBoolFn = func(context.Context, string, bool) (bool, error) { return true, nil }
		err = env.act.Pair(ctxEmpty, gptest.CliCtxWithFlags(ctxEmpty, t, map[string]string{
			"device": "Pixel 9",
		}))
		require.Error(t, err)
		assert.Equal(t, beforeRecps, env.act.Store.ListRecipients(ctx, ""))
	})

	t.Run("mode B rejects --ssh, symlink request file, oversized file, and mismatched PGP fingerprint", func(t *testing.T) {
		baseCtx, env := setupPairTestEnv(t, true)
		var stdoutBuf, stderrBuf bytes.Buffer
		ctx := out.WithWriter(baseCtx, &stdoutBuf, &stderrBuf)

		// --ssh + --request rejected.
		err := env.act.Pair(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{
			"request": "gopass-pair-req://invalid",
			"ssh":     "true",
		}))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--ssh")

		// Oversized request file rejected.
		bigFile := filepath.Join(t.TempDir(), "big.gopass-pair-req")
		require.NoError(t, os.WriteFile(bigFile, bytes.Repeat([]byte("a"), pair.MaxRequestURILen+10), 0o600))
		err = env.act.Pair(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{
			"request": bigFile,
		}))
		require.Error(t, err)

		// Symlink request file rejected.
		if runtime.GOOS != "windows" {
			target := filepath.Join(t.TempDir(), "real.req")
			require.NoError(t, os.WriteFile(target, []byte("{}"), 0o600))
			link := filepath.Join(t.TempDir(), "link.req")
			require.NoError(t, os.Symlink(target, link))

			err = env.act.Pair(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{
				"request": link,
			}))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "regular file")
		}

		// Mismatched OpenPGP fingerprint in Mode B request rejected BEFORE confirmation.
		devAge, err := age.GenerateX25519Identity()
		require.NoError(t, err)
		_, devPub, devPriv, err := generateEphemeralOpenPGP("Phone", func() time.Time { return env.now })
		require.NoError(t, err)
		defer clear(devPriv)

		req, err := pair.NewPairRequest("Phone", devAge.Recipient().String(), pair.WithNow(func() time.Time { return env.now }))
		require.NoError(t, err)
		req.OpenPGPFingerprint = strings.Repeat("A", 40) // wrong fingerprint!
		req.OpenPGPPubKeyB64 = base64.StdEncoding.EncodeToString(devPub)
		badURI, err := pair.EncodePairRequestURI(req)
		require.NoError(t, err)

		env.act.pairH.askBoolFn = func(context.Context, string, bool) (bool, error) {
			t.Fatal("must reject mismatched OpenPGP fingerprint before prompting")

			return false, nil
		}
		err = env.act.Pair(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{
			"request": badURI,
			"mounts":  "work",
		}))
		require.Error(t, err)
	})
}

type staticAnyAgeProvider struct {
	ids   []age.Identity
	recps []string
}

func (p *staticAnyAgeProvider) Identities(context.Context) ([]age.Identity, error) {
	return p.ids, nil
}

func (p *staticAnyAgeProvider) Recipients(context.Context) ([]string, error) {
	return p.recps, nil
}

func (p *staticAnyAgeProvider) Lock() error { return nil }

func setupPQPairTestEnv(t *testing.T, includeClassicalMount bool) (context.Context, *Action, *age.HybridIdentity, string, time.Time) {
	t.Helper()

	home := t.TempDir()
	t.Setenv("GOPASS_HOMEDIR", home)
	t.Setenv("GOPASS_GIT_BACKEND", "gogit")

	now := time.Now().UTC().Truncate(time.Second)

	pqID, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	ids := []age.Identity{pqID}
	recps := []string{pqID.Recipient().String()}

	var legacyID *age.X25519Identity
	if includeClassicalMount {
		legacyID, err = age.GenerateX25519Identity()
		require.NoError(t, err)
		ids = append(ids, legacyID)
		recps = append(recps, legacyID.Recipient().String())
	}

	cfg := config.NewInMemory()
	rootDir := filepath.Join(home, "store-root")
	require.NoError(t, cfg.SetPath(rootDir))
	require.NoError(t, cfg.Set("", "core.autopush", "false"))

	ctx := cfg.WithConfig(t.Context())
	ctx = ctxutil.WithInteractive(ctx, true)
	ctx = ctxutil.WithTerminal(ctx, false)
	ctx = ctxutil.WithUsername(ctx, "Test User")
	ctx = ctxutil.WithEmail(ctx, "test@example.com")
	ctx = agebackend.WithIdentityProvider(ctx, &staticAnyAgeProvider{ids: ids, recps: recps})

	_, err = gogit.Init(ctx, rootDir, "Test User", "test@example.com")
	require.NoError(t, err)
	rootInitCtx := backend.WithCryptoBackend(backend.WithStorageBackend(ctx, backend.GoGit), backend.Age)
	act, err := newAction(cfg, semver.Version{}, false)
	require.NoError(t, err)
	require.NoError(t, act.Store.Init(rootInitCtx, "", rootDir, pqID.Recipient().String()))

	rootSub, err := act.Store.GetSubStore("")
	require.NoError(t, err)
	require.NoError(t, rootSub.Storage().AddRemote(ctx, "origin", "https://git.example.com/example/pass-pq.git"))

	sec := secrets.NewAKV()
	sec.SetPassword("pq-secret-value-777")
	require.NoError(t, act.Store.Set(ctx, "pq/entry", sec))

	if includeClassicalMount {
		legacyDir := filepath.Join(home, "store-legacy")
		_, err = gogit.Init(ctx, legacyDir, "Test User", "test@example.com")
		require.NoError(t, err)
		require.NoError(t, act.Store.Init(rootInitCtx, "legacy", legacyDir, legacyID.Recipient().String()))
		require.NoError(t, act.Store.AddMount(ctx, "legacy", legacyDir))

		legacySub, err := act.Store.GetSubStore("legacy")
		require.NoError(t, err)
		require.NoError(t, legacySub.Storage().AddRemote(ctx, "origin", "https://git.example.com/example/pass-legacy.git"))

		lsec := secrets.NewAKV()
		lsec.SetPassword("legacy-secret-value-111")
		require.NoError(t, act.Store.Set(ctx, "legacy/item", lsec))
	}

	act.pairH.nowFn = func() time.Time { return now }
	act.pairH.scryptWorkFactor = pair.MinScryptWorkFactor

	return ctx, act, pqID, rootDir, now
}

func TestPairModeA_PostQuantumHybrid_EndToEnd(t *testing.T) {
	baseCtx, act, desktopPQID, rootDir, now := setupPQPairTestEnv(t, false)

	var stdoutBuf, stderrBuf bytes.Buffer
	ctx := out.WithWriter(baseCtx, &stdoutBuf, &stderrBuf)
	const transferPass = "pq-one-time-passphrase"
	ctx = termio.WithPassPromptFunc(ctx, func(context.Context, string) (string, error) { return transferPass, nil })
	act.pairH.askBoolFn = func(context.Context, string, bool) (bool, error) { return true, nil }

	cmd := gptest.CliCtxWithFlags(ctx, t, map[string]string{
		"device": "Pixel 9 PQ",
		"no-qr":  "true",
	})
	require.NoError(t, act.Pair(ctx, cmd))
	assert.Contains(t, stderrBuf.String(), "post-quantum hybrid MLKEM768-X25519")

	asm := pair.NewFrameAssembler()
	for _, line := range strings.Split(strings.TrimSpace(stdoutBuf.String()), "\n") {
		_, err := asm.Add(strings.TrimSpace(line))
		require.NoError(t, err)
	}
	require.True(t, asm.Complete())

	sealed, err := asm.Bytes()
	require.NoError(t, err)

	bundle, err := pair.OpenProvisionBundle(sealed, []byte(transferPass), pair.WithNow(func() time.Time { return now.Add(time.Minute) }))
	require.NoError(t, err)
	defer bundle.Zero()

	assert.NotEqual(t, desktopPQID.String(), string(bundle.AgeIdentity))
	mobileID, err := age.ParseHybridIdentity(string(bundle.AgeIdentity))
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(mobileID.Recipient().String(), "age1pq1"))

	// Prove the freshly provisioned PQ mobile key can decrypt the re-encrypted PQ secret.
	rootCipher, err := os.ReadFile(filepath.Join(rootDir, "pq", "entry.age"))
	require.NoError(t, err)
	assert.Contains(t, string(rootCipher), "-> mlkem768x25519 ")
	r, err := age.Decrypt(bytes.NewReader(rootCipher), mobileID)
	require.NoError(t, err)
	plain, err := io.ReadAll(r)
	require.NoError(t, err)
	assert.Contains(t, string(plain), "pq-secret-value-777")
}

func TestPairModeB_PostQuantumHybrid_EndToEnd(t *testing.T) {
	baseCtx, act, _, rootDir, now := setupPQPairTestEnv(t, false)

	var stdoutBuf, stderrBuf bytes.Buffer
	ctx := out.WithWriter(baseCtx, &stdoutBuf, &stderrBuf)
	act.pairH.askBoolFn = func(context.Context, string, bool) (bool, error) { return true, nil }

	devPQID, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	req, err := pair.NewPairRequest("iPhone PQ", devPQID.Recipient().String(), pair.WithNow(func() time.Time { return now }))
	require.NoError(t, err)
	uri, err := pair.EncodePairRequestURI(req)
	require.NoError(t, err)

	cmd := gptest.CliCtxWithFlags(ctx, t, map[string]string{
		"request": uri,
		"no-qr":   "true",
	})
	require.NoError(t, act.Pair(ctx, cmd))
	assert.Contains(t, stderrBuf.String(), "post-quantum hybrid MLKEM768-X25519")

	asm := pair.NewFrameAssembler()
	for _, line := range strings.Split(strings.TrimSpace(stdoutBuf.String()), "\n") {
		_, err := asm.Add(strings.TrimSpace(line))
		require.NoError(t, err)
	}
	require.True(t, asm.Complete())
	sealed, err := asm.Bytes()
	require.NoError(t, err)

	resp, err := pair.OpenPairResponse(sealed, req.Nonce, devPQID, pair.WithNow(func() time.Time { return now.Add(time.Minute) }))
	require.NoError(t, err)
	defer resp.Zero()
	require.Len(t, resp.Mounts, 1)

	rootCipher, err := os.ReadFile(filepath.Join(rootDir, "pq", "entry.age"))
	require.NoError(t, err)
	r, err := age.Decrypt(bytes.NewReader(rootCipher), devPQID)
	require.NoError(t, err)
	plain, err := io.ReadAll(r)
	require.NoError(t, err)
	assert.Contains(t, string(plain), "pq-secret-value-777")
}

func TestPairMixedAndMismatchedPQRejections(t *testing.T) {
	baseCtx, act, _, _, now := setupPQPairTestEnv(t, true)
	var stdoutBuf, stderrBuf bytes.Buffer
	ctx := out.WithWriter(baseCtx, &stdoutBuf, &stderrBuf)

	act.pairH.askBoolFn = func(context.Context, string, bool) (bool, error) {
		t.Fatal("incompatible mounts/requests must fail closed before confirmation")

		return false, nil
	}

	// Mode A selecting both PQ root and classical legacy submount must fail upfront.
	err := act.Pair(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{
		"device": "Pixel 9",
		"mounts": "root,legacy",
		"no-qr":  "true",
	}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "migrate-pqc")

	// Mode B classical X25519 request against PQ root mount must fail upfront.
	xID, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	xReq, err := pair.NewPairRequest("OldPhone", xID.Recipient().String(), pair.WithNow(func() time.Time { return now }))
	require.NoError(t, err)
	xURI, err := pair.EncodePairRequestURI(xReq)
	require.NoError(t, err)

	err = act.Pair(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{
		"request": xURI,
		"mounts":  "root",
		"no-qr":   "true",
	}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "post-quantum")

	// Mode B PQ request against classical legacy mount must fail upfront with migrate-pqc hint.
	pqID, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	pqReq, err := pair.NewPairRequest("NewPhone", pqID.Recipient().String(), pair.WithNow(func() time.Time { return now }))
	require.NoError(t, err)
	pqURI, err := pair.EncodePairRequestURI(pqReq)
	require.NoError(t, err)

	err = act.Pair(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{
		"request": pqURI,
		"mounts":  "legacy",
		"no-qr":   "true",
	}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "migrate-pqc")
}

func TestPairResolveWantSSH(t *testing.T) {
	sshTargets := []pairMountTarget{
		{alias: "", remoteURL: "git@github.com:example/pass-root.git"},
	}
	httpsTargets := []pairMountTarget{
		{alias: "work", remoteURL: "https://git.example.com/team/work.git"},
	}

	t.Run("defaults interactive prompt to true on SSH mount", func(t *testing.T) {
		var stdoutBuf, stderrBuf bytes.Buffer
		ctx := out.WithWriter(ctxutil.WithInteractive(t.Context(), true), &stdoutBuf, &stderrBuf)
		ctx = ctxutil.WithAlwaysYes(ctx, true)

		var gotDef bool
		var sawAlwaysYes bool
		h := &pairHandler{
			askBoolFn: func(c context.Context, _ string, def bool) (bool, error) {
				gotDef = def
				sawAlwaysYes = ctxutil.IsAlwaysYes(c)

				return def, nil
			},
		}

		cmd := gptest.CliCtxWithFlags(ctx, t, map[string]string{"device": "Pixel 9"})
		want, err := h.resolveWantSSH(ctx, cmd, sshTargets)
		require.NoError(t, err)
		assert.True(t, gotDef, "interactive SSH deploy key prompt must default to true")
		assert.False(t, sawAlwaysYes, "AlwaysYes must be stripped on SSH prompt")
		assert.True(t, want)
		assert.Empty(t, stderrBuf.String())
	})

	t.Run("warns when user declines interactively on SSH mount", func(t *testing.T) {
		var stdoutBuf, stderrBuf bytes.Buffer
		ctx := out.WithWriter(ctxutil.WithInteractive(t.Context(), true), &stdoutBuf, &stderrBuf)

		var gotDef bool
		h := &pairHandler{
			askBoolFn: func(_ context.Context, _ string, def bool) (bool, error) {
				gotDef = def

				return false, nil
			},
		}

		cmd := gptest.CliCtxWithFlags(ctx, t, map[string]string{"device": "Pixel 9"})
		want, err := h.resolveWantSSH(ctx, cmd, sshTargets)
		require.NoError(t, err)
		assert.True(t, gotDef)
		assert.False(t, want)
		assert.Contains(t, stderrBuf.String(), "SSH private key")
		assert.Empty(t, stdoutBuf.String())
	})

	t.Run("honors explicit --ssh=false without prompting and warns on SSH mount", func(t *testing.T) {
		var stdoutBuf, stderrBuf bytes.Buffer
		ctx := out.WithWriter(ctxutil.WithInteractive(t.Context(), true), &stdoutBuf, &stderrBuf)

		h := &pairHandler{
			askBoolFn: func(context.Context, string, bool) (bool, error) {
				t.Fatal("must not prompt when --ssh is explicitly set")

				return false, nil
			},
		}

		cmd := gptest.CliCtxWithFlags(ctx, t, map[string]string{
			"device": "Pixel 9",
			"ssh":    "false",
		})
		want, err := h.resolveWantSSH(ctx, cmd, sshTargets)
		require.NoError(t, err)
		assert.False(t, want)
		assert.Contains(t, stderrBuf.String(), "SSH private key")
	})

	t.Run("explicit --ssh=false on HTTPS-only mount does not warn", func(t *testing.T) {
		var stdoutBuf, stderrBuf bytes.Buffer
		ctx := out.WithWriter(ctxutil.WithInteractive(t.Context(), true), &stdoutBuf, &stderrBuf)

		h := &pairHandler{}
		cmd := gptest.CliCtxWithFlags(ctx, t, map[string]string{"ssh": "false"})
		want, err := h.resolveWantSSH(ctx, cmd, httpsTargets)
		require.NoError(t, err)
		assert.False(t, want)
		assert.Empty(t, stderrBuf.String())
	})

	t.Run("HTTPS-only mount or non-interactive mode does not prompt", func(t *testing.T) {
		var stdoutBuf, stderrBuf bytes.Buffer
		h := &pairHandler{
			askBoolFn: func(context.Context, string, bool) (bool, error) {
				t.Fatal("must not prompt for HTTPS-only mounts or non-interactive mode")

				return false, nil
			},
		}

		ctxInteractive := out.WithWriter(ctxutil.WithInteractive(t.Context(), true), &stdoutBuf, &stderrBuf)
		cmd := gptest.CliCtxWithFlags(ctxInteractive, t, map[string]string{"device": "Pixel 9"})
		want, err := h.resolveWantSSH(ctxInteractive, cmd, httpsTargets)
		require.NoError(t, err)
		assert.False(t, want)

		ctxNonInteractive := out.WithWriter(ctxutil.WithInteractive(t.Context(), false), &stdoutBuf, &stderrBuf)
		want, err = h.resolveWantSSH(ctxNonInteractive, cmd, sshTargets)
		require.NoError(t, err)
		assert.False(t, want)
	})
}

func TestPairModeA_SSHDeployKeyOnboarding(t *testing.T) {
	t.Run("interactive terminal pauses before sealing and QR output and repeats key after QR", func(t *testing.T) {
		baseCtx, env := setupPairTestEnv(t, false)
		var stdoutBuf, stderrBuf bytes.Buffer
		ctx := out.WithWriter(baseCtx, &stdoutBuf, &stderrBuf)
		ctx = ctxutil.WithInteractive(ctx, true)
		ctx = ctxutil.WithTerminal(ctx, true)
		ctx = termio.WithPassPromptFunc(ctx, func(context.Context, string) (string, error) {
			return "ssh-onboarding-passphrase", nil
		})

		clock := env.now
		var pauseCalled bool
		var postPauseNowCalls int
		env.act.pairH.nowFn = func() time.Time {
			assert.True(t, pauseCalled, "s.now() must be called after SSH authorization pause so TTL starts fresh")
			postPauseNowCalls++

			return clock
		}
		env.act.pairH.askBoolFn = func(_ context.Context, prompt string, def bool) (bool, error) {
			if strings.Contains(prompt, "SSH deploy key") {
				assert.True(t, def, "SSH deploy key prompt should default to true")

				return def, nil
			}

			return true, nil
		}
		env.act.pairH.askStringFn = func(c context.Context, prompt, _ string) (string, error) {
			assert.False(t, ctxutil.IsAlwaysYes(c))
			if strings.Contains(prompt, "Press Enter to continue and display the pairing QR code") {
				pauseCalled = true
				// Before continuing, QR output must not have been emitted yet, while the
				// SSH remote list, access level, and deploy public key must already be visible.
				assert.Empty(t, stdoutBuf.String(), "QR frames must not render before user confirms SSH deploy key step")
				preStderr := stderrBuf.String()
				assert.Contains(t, preStderr, "git@github.com:example/pass-root.git")
				assert.Contains(t, preStderr, "read/write access")
				assert.Contains(t, preStderr, "GitHub/GitLab/Gitea/Forgejo")
				assert.Contains(t, preStderr, "~/.ssh/authorized_keys")
				assert.Contains(t, preStderr, "ssh-ed25519 ")

				// Simulate user taking 4 minutes to add the deploy key on GitHub.
				clock = clock.Add(4 * time.Minute)
			}

			return "", nil
		}

		cmd := gptest.CliCtxWithFlags(ctx, t, map[string]string{
			"device": "Pixel 9",
		})
		require.NoError(t, env.act.Pair(ctx, cmd))

		assert.True(t, pauseCalled, "expected interactive Enter pause before QR output")
		assert.GreaterOrEqual(t, postPauseNowCalls, 2, "expected s.now() to be called when building and sealing bundle after pause")
		assert.True(t, strings.ContainsAny(stdoutBuf.String(), "█▀▄"), "stdout should contain QR glyphs")

		stderrStr := stderrBuf.String()
		qrHeaderIdx := strings.LastIndex(stderrStr, "Pairing QR Frame ")
		require.Positive(t, qrHeaderIdx, "expected QR frame header on stderr")

		afterQR := stderrStr[qrHeaderIdx:]
		assert.Contains(t, afterQR, "ssh-ed25519 ", "SSH public key should be repeated after QR output")
		assert.Contains(t, afterQR, "gopass sync")
		assert.GreaterOrEqual(t, strings.Count(stderrStr, "ssh-ed25519 "), 2, "SSH public key should appear both before and after QR output")
	})

	t.Run("readonly flag reflected in SSH authorization instructions", func(t *testing.T) {
		baseCtx, env := setupPairTestEnv(t, false)
		var stdoutBuf, stderrBuf bytes.Buffer
		ctx := out.WithWriter(baseCtx, &stdoutBuf, &stderrBuf)
		ctx = ctxutil.WithInteractive(ctx, true)
		ctx = ctxutil.WithTerminal(ctx, true)
		ctx = termio.WithPassPromptFunc(ctx, func(context.Context, string) (string, error) {
			return "readonly-ssh-passphrase", nil
		})
		env.act.pairH.askBoolFn = func(context.Context, string, bool) (bool, error) { return true, nil }
		env.act.pairH.askStringFn = func(context.Context, string, string) (string, error) { return "", nil }

		cmd := gptest.CliCtxWithFlags(ctx, t, map[string]string{
			"device":   "Pixel 9",
			"readonly": "true",
		})
		require.NoError(t, env.act.Pair(ctx, cmd))

		assert.Contains(t, stderrBuf.String(), "read-only access")
		assert.NotContains(t, stderrBuf.String(), "read/write access")
	})

	t.Run("non-blocking for --no-qr, --out, and non-terminal", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			terminal bool
			flags    func(outDir string) map[string]string
		}{
			{
				name:     "no-qr in terminal",
				terminal: true,
				flags: func(string) map[string]string {
					return map[string]string{"device": "Pixel 9", "ssh": "true", "no-qr": "true"}
				},
			},
			{
				name:     "out file in terminal",
				terminal: true,
				flags: func(outDir string) map[string]string {
					return map[string]string{"device": "Pixel 9", "ssh": "true", "out": filepath.Join(outDir, "pair.age")}
				},
			},
			{
				name:     "QR without terminal",
				terminal: false,
				flags: func(string) map[string]string {
					return map[string]string{"device": "Pixel 9", "ssh": "true"}
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				baseCtx, env := setupPairTestEnv(t, false)
				var stdoutBuf, stderrBuf bytes.Buffer
				ctx := out.WithWriter(baseCtx, &stdoutBuf, &stderrBuf)
				ctx = ctxutil.WithInteractive(ctx, true)
				ctx = ctxutil.WithTerminal(ctx, tc.terminal)
				ctx = termio.WithPassPromptFunc(ctx, func(context.Context, string) (string, error) {
					return "nonblocking-passphrase", nil
				})
				env.act.pairH.askBoolFn = func(context.Context, string, bool) (bool, error) { return true, nil }
				env.act.pairH.askStringFn = func(_ context.Context, prompt, _ string) (string, error) {
					t.Fatalf("unexpected blocking prompt %q", prompt)

					return "", nil
				}

				require.NoError(t, env.act.Pair(ctx, gptest.CliCtxWithFlags(ctx, t, tc.flags(t.TempDir()))))
				assert.Contains(t, stderrBuf.String(), "git@github.com:example/pass-root.git")
				assert.Contains(t, stderrBuf.String(), "ssh-ed25519 ")
			})
		}
	})

	t.Run("aborting at SSH pause aborts cleanly without emitting QR", func(t *testing.T) {
		baseCtx, env := setupPairTestEnv(t, false)
		var stdoutBuf, stderrBuf bytes.Buffer
		ctx := out.WithWriter(baseCtx, &stdoutBuf, &stderrBuf)
		ctx = ctxutil.WithInteractive(ctx, true)
		ctx = ctxutil.WithTerminal(ctx, true)
		ctx = termio.WithPassPromptFunc(ctx, func(context.Context, string) (string, error) {
			return "abort-passphrase", nil
		})
		env.act.pairH.askBoolFn = func(context.Context, string, bool) (bool, error) { return true, nil }
		env.act.pairH.askStringFn = func(context.Context, string, string) (string, error) {
			return "", termio.ErrAborted
		}

		err := env.act.Pair(ctx, gptest.CliCtxWithFlags(ctx, t, map[string]string{
			"device": "Pixel 9",
			"ssh":    "true",
		}))
		require.Error(t, err)
		assert.Empty(t, stdoutBuf.String(), "aborted pairing must not emit QR frames")
	})
}

func TestPairModeB_SSHDeployKeyOnboarding(t *testing.T) {
	t.Run("interactive terminal pauses before sealing and QR output and repeats key after QR", func(t *testing.T) {
		baseCtx, env := setupPairTestEnv(t, true)
		var stdoutBuf, stderrBuf bytes.Buffer
		ctx := out.WithWriter(baseCtx, &stdoutBuf, &stderrBuf)
		ctx = ctxutil.WithInteractive(ctx, true)
		ctx = ctxutil.WithTerminal(ctx, true)

		devAgeID, err := age.GenerateX25519Identity()
		require.NoError(t, err)
		devSSHPub, devSSHPriv, err := generateEphemeralSSH("Fairphone 5")
		require.NoError(t, err)
		defer clear(devSSHPriv)

		req, err := pair.NewPairRequest("Fairphone 5", devAgeID.Recipient().String(), pair.WithNow(func() time.Time { return env.now }))
		require.NoError(t, err)
		req.SSHPubKey = devSSHPub
		uri, err := pair.EncodePairRequestURI(req)
		require.NoError(t, err)

		clock := env.now
		var pauseCalled bool
		var postPauseNowCalls int
		env.act.pairH.nowFn = func() time.Time {
			if pauseCalled {
				postPauseNowCalls++
			}

			return clock
		}
		env.act.pairH.askBoolFn = func(context.Context, string, bool) (bool, error) { return true, nil }
		env.act.pairH.askStringFn = func(c context.Context, prompt, _ string) (string, error) {
			assert.False(t, ctxutil.IsAlwaysYes(c))
			if strings.Contains(prompt, "Press Enter to continue and display the pairing QR code") {
				pauseCalled = true
				assert.Empty(t, stdoutBuf.String(), "QR frames must not render before user confirms SSH deploy key step")
				preStderr := stderrBuf.String()
				assert.Contains(t, preStderr, "git@github.com:example/pass-root.git")
				assert.Contains(t, preStderr, "read-only access")
				assert.Contains(t, preStderr, "GitHub/GitLab/Gitea/Forgejo")
				assert.Contains(t, preStderr, "~/.ssh/authorized_keys")
				assert.Contains(t, preStderr, devSSHPub)

				// Simulate user spending 5 minutes configuring their Git host.
				clock = clock.Add(5 * time.Minute)
			}

			return "", nil
		}

		cmd := gptest.CliCtxWithFlags(ctx, t, map[string]string{
			"request":  uri,
			"mounts":   "root",
			"readonly": "true",
		})
		require.NoError(t, env.act.Pair(ctx, cmd))

		assert.True(t, pauseCalled, "expected interactive Enter pause before QR output in Mode B")
		assert.GreaterOrEqual(t, postPauseNowCalls, 2, "expected s.now() to be called when building and sealing response after pause")
		assert.True(t, strings.ContainsAny(stdoutBuf.String(), "█▀▄"), "stdout should contain QR glyphs")

		stderrStr := stderrBuf.String()
		qrHeaderIdx := strings.LastIndex(stderrStr, "Pairing QR Frame ")
		require.Positive(t, qrHeaderIdx, "expected QR frame header on stderr")

		afterQR := stderrStr[qrHeaderIdx:]
		assert.Contains(t, afterQR, devSSHPub, "device SSH public key should be repeated after QR output")
		assert.Contains(t, afterQR, "gopass sync")
	})

	t.Run("HTTPS-only mount skips SSH deploy key authorization pause even when request includes SSH key", func(t *testing.T) {
		baseCtx, env := setupPairTestEnv(t, true)
		var stdoutBuf, stderrBuf bytes.Buffer
		ctx := out.WithWriter(baseCtx, &stdoutBuf, &stderrBuf)
		ctx = ctxutil.WithInteractive(ctx, true)
		ctx = ctxutil.WithTerminal(ctx, true)

		devAgeID, err := age.GenerateX25519Identity()
		require.NoError(t, err)
		devPGPFP, devPGPPub, devPGPPriv, err := generateEphemeralOpenPGP("Fairphone 5", func() time.Time { return env.now })
		require.NoError(t, err)
		defer clear(devPGPPriv)
		devSSHPub, devSSHPriv, err := generateEphemeralSSH("Fairphone 5")
		require.NoError(t, err)
		defer clear(devSSHPriv)

		req, err := pair.NewPairRequest("Fairphone 5", devAgeID.Recipient().String(), pair.WithNow(func() time.Time { return env.now }))
		require.NoError(t, err)
		req.OpenPGPFingerprint = devPGPFP
		req.OpenPGPPubKeyB64 = base64.StdEncoding.EncodeToString(devPGPPub)
		req.SSHPubKey = devSSHPub
		uri, err := pair.EncodePairRequestURI(req)
		require.NoError(t, err)

		env.act.pairH.askBoolFn = func(context.Context, string, bool) (bool, error) { return true, nil }
		env.act.pairH.askStringFn = func(_ context.Context, prompt, _ string) (string, error) {
			if strings.Contains(prompt, "Press Enter to continue and display the pairing QR code") {
				t.Fatalf("must not pause for SSH deploy key on HTTPS-only mount")
			}

			return "", nil
		}

		cmd := gptest.CliCtxWithFlags(ctx, t, map[string]string{
			"request": uri,
			"mounts":  "work",
		})
		require.NoError(t, env.act.Pair(ctx, cmd))
		assert.NotContains(t, stderrBuf.String(), "Action required: authorize the mobile SSH deploy key")
	})
}

func TestPairGuideSSHDeployKeyAuthorization_NonInteractive(t *testing.T) {
	var stdoutBuf, stderrBuf bytes.Buffer
	ctx := out.WithWriter(t.Context(), &stdoutBuf, &stderrBuf)
	ctx = ctxutil.WithInteractive(ctx, false)
	ctx = ctxutil.WithTerminal(ctx, true)
	errCtx := out.ToStderr(ctx)

	h := &pairHandler{
		askStringFn: func(_ context.Context, prompt, _ string) (string, error) {
			t.Fatalf("non-interactive mode must not block on prompt %q", prompt)

			return "", nil
		},
	}

	targets := []pairMountTarget{
		{alias: "", remoteURL: "git@github.com:example/pass-root.git"},
		{alias: "work", remoteURL: "https://git.example.com/team/work.git"},
	}

	// Include a Bidi control character to ensure untrusted display sanitization is applied.
	rawSSHPub := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITestKey \u202eevil"
	require.NoError(t, h.guideSSHDeployKeyAuthorization(ctx, errCtx, rawSSHPub, targets, false, "", false))

	assert.Empty(t, stdoutBuf.String())
	stderrStr := stderrBuf.String()
	assert.Contains(t, stderrStr, "git@github.com:example/pass-root.git")
	assert.NotContains(t, stderrStr, "https://git.example.com/team/work.git")
	assert.Contains(t, stderrStr, "read/write access")
	assert.Contains(t, stderrStr, "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITestKey")
	assert.NotContains(t, stderrStr, "\u202e")
}
