package action

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/fatih/color"
	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/backend/crypto/age"
	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	gpgcli "github.com/gopasspw/gopass/internal/backend/crypto/gpg/cli"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/fsutil"
	"github.com/gopasspw/gopass/pkg/pwgen/xkcdgen"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/urfave/cli/v3"
)

// Setup will invoke the onboarding / setup wizard.
func (s *setupHandler) Setup(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	remote := cmd.String("remote")
	team := cmd.String("team")
	create := cmd.Bool("create-team")

	ctx, err := initParseContext(ctx, cmd)
	if err != nil {
		return err
	}

	out.Printf(ctx, logo)
	out.Printf(ctx, "🌟 Welcome to gopass!")
	out.Printf(ctx, "🌟 Initializing a new password store ...")
	if backend.HasCryptoBackend(ctx) {
		out.Printf(ctx, "🔐 Using crypto backend: %s", backend.GetCryptoBackend(ctx))
	}
	if backend.HasStorageBackend(ctx) {
		out.Printf(ctx, "💾 Using storage backend: %s", backend.GetStorageBackend(ctx))
	}

	if name := termio.DetectName(ctx, cmd); name != "" {
		ctx = ctxutil.WithUsername(ctx, name)
	}

	if email := termio.DetectEmail(ctx, cmd); email != "" {
		ctx = ctxutil.WithEmail(ctx, email)
	}

	// age: only native keys
	// "[ssh] types should only be used for compatibility with existing keys,
	// and native X25519 keys should be preferred otherwise."
	// https://pkg.go.dev/filippo.io/age@v1.0.0/agessh#pkg-overview.
	ctx = age.WithOnlyNative(ctx, true)
	// gpg: only trusted keys
	// only list "usable" / properly trused and signed GPG keys by requesting
	// always trust is false. Ignored for other backends. See
	// https://www.gnupg.org/gph/en/manual/r1554.html.
	ctx = gpg.WithAlwaysTrust(ctx, false)

	// need to re-initialize the root store or it's already initialized
	// and won't properly set up crypto according to our context.
	s.Store = s.Store.Reopen()
	inited, err := s.Store.IsInitialized(ctx)
	if err != nil {
		return exit.Error(exit.Unknown, err, "Failed to check store status: %s", err)
	}

	if inited {
		out.Errorf(ctx, "Store is already initialized. Aborting wizard to avoid overwriting existing data.")

		return nil
	}

	debug.Log("Starting Onboarding Wizard - remote: %s - team: %s - create: %t - name: %s - email: %s", backend.RedactURL(remote), team, create, ctxutil.GetUsername(ctx), ctxutil.GetEmail(ctx))

	crypto := s.getCryptoFor(ctx, team)
	if crypto == nil {
		return fmt.Errorf("can not continue without crypto")
	}
	debug.Log("Crypto Backend initialized as: %s", crypto.Name())

	if err := s.initCheckPrivateKeys(ctx, crypto); err != nil {
		return fmt.Errorf("failed to check private keys: %w", err)
	}

	switch {
	case create:
		// interactive runs fall through to initCreateTeam, which prompts for
		// a missing team name; non-interactive/unattended runs must fail fast.
		if team == "" && (!ctxutil.IsInteractive(ctx) || ctxutil.IsAlwaysYes(ctx)) {
			return fmt.Errorf("can not create a team without a team name; use --team to provide one, or run interactively to be prompted")
		}

		return s.initCreateTeam(ctx, team, remote)
	case remote != "" && team != "":
		// a git remote and a team name are given, attempt unattended team join.
		return s.initJoinTeam(ctx, team, remote)
	case remote != "" && team == "":
		// only a git remote is given, clone it and initialize in-place if the remote is empty.
		return s.initRemote(ctx, remote)
	default:
		// assume local setup by default, remotes can be added easily later.
		if err := s.initLocal(ctx, remote); err != nil {
			debug.Log("Setup failed. initLocal error: %s", err)

			return err
		}

		debug.Log("Setup finished. All systems go. 🚀")

		return nil
	}
}

func (s *setupHandler) initCheckPrivateKeys(ctx context.Context, crypto backend.Crypto) error {
	// check for existing GPG/Age keypairs (private/secret keys). We need at least
	// one useable key pair. If none exists try to create one.
	ok, err := s.initHasUseablePrivateKeys(ctx, crypto)
	if err != nil {
		return err
	}
	if !ok {
		out.Printf(ctx, "🔐 No useable cryptographic keys. Generating new key pair")
		if crypto.Name() == "gpgcli" {
			out.Printf(ctx, "🕰 Key generation may take up to a few minutes")
		}
		if err := s.initGenerateIdentity(ctx, crypto, ctxutil.GetUsername(ctx), ctxutil.GetEmail(ctx)); err != nil {
			return fmt.Errorf("failed to create new private key: %w", err)
		}
		out.Printf(ctx, "🔐 Cryptographic keys generated")
	}

	debug.V(1).Log("We have useable private keys")

	return nil
}

func (s *setupHandler) initGenerateIdentity(ctx context.Context, crypto backend.Crypto, name, email string) error {
	out.Printf(ctx, "🧪 Creating cryptographic key pair (%s) ...", crypto.Name())

	if crypto.Name() == gpgcli.Name {
		var err error

		out.Printf(ctx, "🎩 Gathering information for the %s key pair ...", crypto.Name())
		name, err = termio.AskForString(ctx, "🚶 What is your name?", name)
		if err != nil {
			return err
		}

		email, err = termio.AskForString(ctx, "📧 What is your email?", email)
		if err != nil {
			return err
		}
		if strings.TrimSpace(email) == "" {
			return fmt.Errorf("⛔️ Please enter a valid email address to proceed")
		}
	}

	passphrase := xkcdgen.Random()
	pwGenerated := true
	// support fully automated setup (e.g. for tests or CI via GOPASS_AGE_PASSWORD)
	//nolint:nestif
	if ap := ctxutil.GetAgePassphrase(ctx); ap != "" {
		passphrase = ap
		pwGenerated = false
	} else {
		want, err := termio.AskForBool(ctx, "⚠ Do you want to enter a passphrase? (otherwise we generate one for you)", false)
		if err != nil {
			return err
		}
		if want {
			pwGenerated = false
			sv, err := termio.AskForPassword(ctx, "passphrase for your new keypair", true)
			if err != nil {
				return fmt.Errorf("failed to read passphrase: %w", err)
			}
			passphrase = sv
		}
	}

	if crypto.Name() == "gpgcli" {
		// Note: This issue shouldn't matter much past Linux Kernel 5.6,
		// eventually we might want to remove this notice. Only applies to
		// GPG.
		out.Printf(ctx, "⏳ This can take a long time. If you get impatient see https://go.gopass.pw/entropy")
		if want, err := termio.AskForBool(ctx, "Continue?", true); err != nil || !want {
			return fmt.Errorf("user aborted: %w", err)
		}
	}

	if pwGenerated {
		out.Printf(ctx, "%s%s", color.MagentaString("Passphrase: "), out.Secret(passphrase))
		out.Noticef(ctx, "You need to remember this very well!")

		// Prompt to confirm that the user noted their passphrase
		if want, err := termio.AskForBool(ctx, "Did you save your passphrase?", true); err != nil || !want {
			return fmt.Errorf("user did not confirm saving the passphrase: %w", err)
		}
	}

	if _, err := crypto.GenerateIdentity(ctx, name, email, passphrase); err != nil {
		return fmt.Errorf("failed to create new private key: %w", err)
	}

	out.OKf(ctx, "Key pair for %s generated", crypto.Name())

	if shouldPrintUnlockNotice(ctx, crypto) {
		if pwGenerated {
			out.Notice(ctx, "🔐 We need to unlock your newly created private key now! Please enter the passphrase you just generated.")
		} else {
			out.Notice(ctx, "🔐 We need to unlock your newly created private key now! Please enter your passphrase.")
		}
	}

	// avoid the gpg cache or we won't find the newly created key
	kl, err := crypto.ListIdentities(gpg.WithUseCache(ctx, false))
	if err != nil {
		return fmt.Errorf("failed to list private keys: %w", err)
	}

	if len(kl) > 1 {
		out.Notice(ctx, "More than one private key detected. Make sure to use the correct one!")
	}

	if len(kl) < 1 {
		return fmt.Errorf("failed to create a usable key pair")
	}

	// we can export the generated key to the current directory for convenience.
	if err := s.initExportPublicKey(ctx, crypto, kl[0]); err != nil {
		return err
	}
	out.OKf(ctx, "Key pair %s validated", kl[0])

	return nil
}

// shouldPrintUnlockNotice reports whether the subsequent ListIdentities call
// will prompt the user to enter a passphrase to unlock the newly created key.
// Only the age backend with a passphrase-protected keyring and no pre-supplied
// passphrase/callback decrypts its keyring during ListIdentities; gpgcli only
// lists secret keys and never prompts to unlock them.
func shouldPrintUnlockNotice(ctx context.Context, crypto backend.Crypto) bool {
	if crypto.Name() != "age" {
		return false
	}
	if ctxutil.GetAgePassphrase(ctx) != "" || ctxutil.HasPasswordCallback(ctx) {
		return false
	}

	return strings.TrimSpace(config.UserString(ctx, "age.keyring-recipients")) == ""
}

type keyExporter interface {
	ExportPublicKey(ctx context.Context, id string) ([]byte, error)
}

func (s *setupHandler) initExportPublicKey(ctx context.Context, crypto backend.Crypto, key string) error {
	exp, ok := crypto.(keyExporter)
	if !ok {
		debug.Log("crypto backend %T can not export public keys", crypto)

		return nil
	}

	baseKey := filepath.Base(strings.ReplaceAll(key, "\\", "/"))
	if baseKey == "" || baseKey == "." || baseKey == ".." {
		return fmt.Errorf("invalid public key identifier %q", out.Untrusted(key))
	}
	fn := baseKey + ".pub.key"
	want, err := termio.AskForBool(ctx, fmt.Sprintf("Do you want to export your public key to %q?", fn), false)
	if err != nil {
		return err
	}

	if !want {
		return nil
	}

	pk, err := exp.ExportPublicKey(ctx, key)
	if err != nil {
		return fmt.Errorf("failed to export public key: %w", err)
	}

	f, err := os.OpenFile(fn, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		out.Errorf(ctx, "❌ Failed to export public key %q: %q", fn, err)

		return err
	}
	if _, err := f.Write(pk); err != nil {
		_ = f.Close()
		_ = os.Remove(fn)
		out.Errorf(ctx, "❌ Failed to export public key %q: %q", fn, err)

		return err
	}
	if err := f.Close(); err != nil {
		out.Errorf(ctx, "❌ Failed to export public key %q: %q", fn, err)

		return err
	}
	out.Printf(ctx, "✴ Public key exported to %q", fn)

	return nil
}

// initHasUseablePrivateKeys reports an error from ListIdentities instead of
// treating it as "no keys": a keyring that exists but cannot be unlocked must
// not lead to a new identity being generated and added to it.
func (s *setupHandler) initHasUseablePrivateKeys(ctx context.Context, crypto backend.Crypto) (bool, error) {
	debug.Log("checking for existing, usable identities / private keys for %s", crypto.Name())
	kl, err := crypto.ListIdentities(ctx)
	if err != nil {
		return false, fmt.Errorf("failed to list existing %s identities: %w", crypto.Name(), err)
	}

	debug.Log("available private keys: %q for %s", kl, crypto.Name())

	return len(kl) > 0, nil
}

type remoteBranchLister interface {
	ListRemoteBranches(ctx context.Context, remote string) ([]string, error)
}

func nonEmptyRemoteError(binName, team, remote string, branches []string) error {
	if binName == "" {
		binName = "gopass"
	}
	safeRemote := backend.RedactURL(remote)
	if team != "" {
		return fmt.Errorf(
			"git remote %q is not empty (found branch(es): %s); refusing to push unrelated history. "+
				"To join an existing team store, run `%s clone %s %s` or `%s setup --remote %s --team %s` (without --create-team) instead",
			safeRemote, strings.Join(branches, ", "), binName, safeRemote, team, binName, safeRemote, team,
		)
	}

	return fmt.Errorf(
		"git remote %q is not empty (found branch(es): %s); refusing to push unrelated history. "+
			"To use an existing password store, remove the newly initialized local store and run `%s clone %s` instead",
		safeRemote, strings.Join(branches, ", "), binName, safeRemote,
	)
}

func (s *setupHandler) initRemote(ctx context.Context, remote string) error {
	path := ""
	if s.Store != nil {
		path = s.Store.Path()
	}
	if path == "" {
		path = config.PwStoreDir("")
	}

	safeRemote := backend.RedactURL(remote)
	if err := s.clone(ctx, remote, "", path); err != nil {
		return fmt.Errorf("failed to clone remote %q: %w", safeRemote, err)
	}

	// Re-instantiate the root store to detect whether the cloned repository
	// already contains an initialized password store.
	s.Store = s.Store.Reopen()
	inited, err := s.Store.IsInitialized(ctx)
	if err != nil {
		return exit.Error(exit.Unknown, err, "Failed to check store status: %s", err)
	}
	if inited {
		return nil
	}

	// The cloned remote does not contain an initialized password store yet
	// (e.g. a brand-new empty repository). Initialize the store in-place on
	// the cloned repository's branch and push it.
	if err := s.init(ctxutil.WithHidden(ctx, true), "", path); err != nil {
		return fmt.Errorf("failed to init store for remote %q: %w", safeRemote, err)
	}
	if err := s.Store.RCSPush(ctxutil.WithHidden(ctx, true), "", "origin", ""); err != nil {
		return fmt.Errorf("failed to push to git remote: %w", err)
	}

	return nil
}

func (s *setupHandler) initSetupGitRemote(ctx context.Context, team, remote string) error {
	var err error
	remote, err = termio.AskForString(ctx, "Please enter the git remote for your shared store", remote)
	if err != nil {
		return fmt.Errorf("failed to read user input: %w", err)
	}
	remote = strings.TrimSpace(remote)
	if remote == "" {
		return fmt.Errorf("git remote URL must not be empty")
	}
	if err := backend.ValidateRCSArg("remote", remote); err != nil {
		return fmt.Errorf("invalid git remote URL: %w", err)
	}

	// omit RCS output.
	ctx = ctxutil.WithHidden(ctx, true)
	if err := s.Store.RCSAddRemote(ctx, team, "origin", remote); err != nil {
		return fmt.Errorf("failed to add git remote: %w", err)
	}

	if lister, ok := s.Store.Storage(ctx, team).(remoteBranchLister); ok {
		return s.pushToEmptyGitRemote(ctx, lister, team, remote)
	}

	// initial pull, in case the remote is non-empty.
	if err := s.Store.RCSPull(ctx, team, "origin", ""); err != nil {
		debug.Log("Initial git pull failed: %s", err)
	}
	if err := s.Store.RCSPush(ctx, team, "origin", ""); err != nil {
		return fmt.Errorf("failed to push to git remote: %w", err)
	}

	return nil
}

func (s *setupHandler) pushToEmptyGitRemote(ctx context.Context, lister remoteBranchLister, team, remote string) error {
	branches, err := lister.ListRemoteBranches(ctx, "origin")
	if err != nil {
		_ = s.Store.RCSRemoveRemote(ctx, team, "origin")

		return fmt.Errorf("failed to inspect git remote %q: %w", backend.RedactURL(remote), err)
	}
	if len(branches) > 0 {
		_ = s.Store.RCSRemoveRemote(ctx, team, "origin")

		return nonEmptyRemoteError(s.Name, team, remote, branches)
	}
	if err := s.Store.RCSPush(ctx, team, "origin", ""); err != nil {
		return fmt.Errorf("failed to push to git remote: %w", err)
	}

	return nil
}

// initLocal will initialize a local store, useful for local-only setups or as
// part of team setups to create the root store.
func (s *setupHandler) initLocal(ctx context.Context, remote string) error {
	path := ""
	if s.Store != nil {
		path = s.Store.Path()
	}

	out.Printf(ctx, "🌟 Configuring your password store ...")
	if remote != "" {
		ctx = ctxutil.WithSetupRemote(ctx, remote)
	}
	if err := s.init(ctxutil.WithHidden(ctx, true), "", path); err != nil {
		return fmt.Errorf("failed to init local store: %w", err)
	}

	if be := backend.GetStorageBackend(ctx); be == backend.GitFS || be == backend.GoGit {
		debug.Log("configuring git remotes")
		if want, err := termio.AskForBool(ctx, "❓ Do you want to add a git remote?", false); (err == nil && want) || remote != "" {
			out.Printf(ctx, "Configuring the git remote ...")
			if err := s.initSetupGitRemote(ctx, "", remote); err != nil {
				return fmt.Errorf("failed to setup git remote: %w", err)
			}
		}
	}
	// TODO remotes for fossil, etc.

	// detect and add mount a for passage
	if err := s.initDetectPassage(ctx); err != nil {
		out.Warningf(ctx, "Failed to add passage mount: %s", err)
	}

	out.OKf(ctx, "Configuration written")

	return nil
}

func (s *setupHandler) initDetectPassage(ctx context.Context) error {
	pIds := age.PassageIDFile()
	if !fsutil.IsFile(pIds) {
		debug.Log("no passage identities found at %s", pIds)

		return nil
	}

	pDir := filepath.Join(filepath.Dir(pIds), "store")
	if !fsutil.IsDir(pDir) {
		debug.Log("no passage store directory found at %s", pDir)

		return nil
	}

	want, err := termio.AskForBool(ctx, fmt.Sprintf("Detected passage store at %q. Mount it below passage/?", pDir), false)
	if err != nil || !want {
		return err
	}

	if err := s.Store.AddMount(ctx, "passage", pDir); err != nil {
		return fmt.Errorf("failed to mount passage dir: %w", err)
	}

	out.OKf(ctx, "Detected passage store at %s. Mounted below passage/.", pDir)

	return nil
}

// initCreateTeam will create a local root store and a shared team store.
func (s *setupHandler) initCreateTeam(ctx context.Context, team, remote string) error {
	var err error

	out.Printf(ctx, "Creating a new team ...")
	if err := s.initLocal(ctx, ""); err != nil {
		return fmt.Errorf("failed to create local store: %w", err)
	}

	// name of the new team.
	team, err = termio.AskForString(ctx, out.Prefix(ctx)+"Please enter the name of your team (may contain slashes)", team)
	if err != nil {
		return fmt.Errorf("failed to read user input: %w", err)
	}
	ctx = out.AddPrefix(ctx, "["+team+"] ")

	out.Printf(ctx, "Initializing your shared store ...")
	if err := s.init(ctxutil.WithHidden(ctx, true), team, ""); err != nil {
		return fmt.Errorf("failed to init shared store: %w", err)
	}
	out.OKf(ctx, "Done. Initialized the store.")

	out.Printf(ctx, "Configuring the git remote ...")
	if err := s.initSetupGitRemote(ctx, team, remote); err != nil {
		return fmt.Errorf("failed to setup git remote: %w", err)
	}
	out.OKf(ctx, "Done. Created Team %q", team)

	return nil
}

// initJoinTeam will create a local root store and clone an existing store to
// a mount.
func (s *setupHandler) initJoinTeam(ctx context.Context, team, remote string) error {
	var err error

	out.Printf(ctx, "Joining existing team ...")
	if err := s.initLocal(ctx, ""); err != nil {
		return fmt.Errorf("failed to create local store: %w", err)
	}

	// name of the existing team.
	team, err = termio.AskForString(ctx, out.Prefix(ctx)+"Please enter the name of your team (may contain slashes)", team)
	if err != nil {
		return err
	}
	ctx = out.AddPrefix(ctx, "["+team+"]")

	out.Printf(ctx, "Configuring git remote ...")
	remote, err = termio.AskForString(ctx, out.Prefix(ctx)+"Please enter the git remote for your shared store", remote)
	if err != nil {
		return err
	}

	out.Printf(ctx, "Cloning from the git remote ...")
	if err := s.clone(ctxutil.WithHidden(ctx, true), remote, team, ""); err != nil {
		return fmt.Errorf("failed to clone repo: %w", err)
	}
	out.OKf(ctx, "Done. Joined Team %q", team)
	out.Noticef(ctx, "You still need to request access to decrypt secrets!")

	return nil
}
