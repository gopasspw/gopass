package age

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"filippo.io/age"
	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/backend/crypto/age/agent"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/appdir"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/urfave/cli/v3"
)

//nolint:cyclop
func (l loader) Commands() []*cli.Command {
	return []*cli.Command{
		{
			Name:   name,
			Hidden: false,
			Usage:  "age commands",
			Description: "" +
				"Built-in commands for the age backend.\n" +
				"These allow limited interactions with the gopass specific age identities.\n " +
				"Added identities are automatically added as recipient to your secrets when encrypting, but not to" +
				"your recipients, make sure to keep your recipients and identities in sync as you want to.\n" +
				"All age identities, including plugin ones should be supported. We also still support github" +
				"identities despite them being deprecated by age, we do so by falling back to the ssh identities" +
				"for these and keeping a local cache of ssh keys for a given github identity.",
			Flags: []cli.Flag{
				&cli.BoolFlag{
					Name:  "age-sshkeys",
					Usage: "Load SSH keys from default SSH directory",
				},
				&cli.StringFlag{
					Name:    "age-ssh-key-path",
					Usage:   "Custom path to additional SSH key or directory of keys for age backend",
					Sources: cli.EnvVars("GOPASS_SSH_DIR"),
				},
			},
			Commands: []*cli.Command{
				{
					Name:  "agent",
					Usage: "Manage the age agent",
					Description: "Manage the age agent, this will start a background process that will cache your age identities in memory and provide them to gopass on demand. " +
						"This is optional, but recommended if you use age identities that require a password or are managed by a plugin.",
					Action: func(ctx context.Context, cmd *cli.Command) error {
						if err := cli.ShowSubcommandHelp(cmd); err != nil {
							return exit.Error(exit.Unknown, err, "failed to show help")
						}

						return exit.Error(exit.Usage, nil, "Please specify a subcommand")
					},
					Commands: []*cli.Command{
						{
							Name:        "start",
							Usage:       "Start the age agent",
							Description: "Start the age agent",
							Action: func(ctx context.Context, _ *cli.Command) error {
								// main may cancel the CLI context before the agent handles the same signal.
								err := agent.Serve(ctx)
								if errors.Is(err, context.Canceled) {
									return nil
								}

								return err
							},
						},
						{
							Name:        "stop",
							Usage:       "Stop the age agent",
							Description: "Stop the age agent",
							Action: func(ctx context.Context, cmd *cli.Command) error {
								ctx = ctxutil.WithGlobalFlags(ctx, cmd)
								client := agent.NewClient()
								if err := client.Quit(); err != nil {
									return exit.Error(exit.Unknown, err, "failed to stop agent: %s", err)
								}
								out.Printf(ctx, "Age agent asked to stop")

								return nil
							},
						},
						{
							Name:        "status",
							Usage:       "Check if the age agent is running and report the time left until it auto-locks, this will return 0 if the agent is running and 1 otherwise",
							Description: "Check if the age agent is running and report the time left until it auto-locks, this will return 0 if the agent is running and 1 otherwise",
							Action:      l.agentStatus,
						},
						{
							Name:        "unlock",
							Usage:       "Unlock the age agent",
							Description: "Unlock the age agent and reload identities (will prompt for PIN)",
							Action: func(ctx context.Context, cmd *cli.Command) error {
								ctx = ctxutil.WithGlobalFlags(ctx, cmd)
								loadSSHKeys := config.UserBool(ctx, "age.sshkeys")
								if bv := cmd.Bool("age-sshkeys"); bv {
									loadSSHKeys = bv
								}
								sshKeyPath := config.UserString(ctx, "age.ssh-key-path")
								if sv := cmd.String("age-ssh-key-path"); sv != "" {
									sshKeyPath = sv
								}
								a, err := New(ctx, loadSSHKeys, sshKeyPath)
								if err != nil {
									return exit.Error(exit.Unknown, err, "failed to create age backend")
								}

								client := agent.NewClient()
								if err := client.Lock(); err != nil {
									return exit.Error(exit.Unknown, err, "failed to lock age agent before reload")
								}
								session, err := a.usesKeyringSession(ctx)
								if err != nil {
									return exit.Error(exit.Unknown, err, "failed to inspect identity keyring")
								}
								if session {
									if _, err := a.unlockSession(ctx, client); err != nil {
										return exit.Error(exit.Unknown, err, "failed to unlock age keyring session")
									}
									out.Printf(ctx, "Age agent unlocked and identities reloaded")

									return nil
								}
								// Reads the identities first (will prompt for PIN if needed).
								if err := a.loadAgent(ctx, client); err != nil {
									return exit.Error(exit.Unknown, err, "failed to unlock agent: %s", err)
								}

								out.Printf(ctx, "Age agent unlocked and identities reloaded")

								return nil
							},
						},
						{
							Name:        "lock",
							Usage:       "Lock the age agent",
							Description: "Lock the age agent",
							Action:      l.lock,
						},
					},
				},
				{
					Name:  "identities",
					Usage: "List age identities used for decryption and encryption",
					Description: "" +
						"List identities",
					Action: func(ctx context.Context, cmd *cli.Command) error {
						ctx = ctxutil.WithGlobalFlags(ctx, cmd)
						loadSSHKeys := config.UserBool(ctx, "age.sshkeys")
						if bv := cmd.Bool("age-sshkeys"); bv {
							loadSSHKeys = bv
						}
						sshKeyPath := config.UserString(ctx, "age.ssh-key-path")
						if sv := cmd.String("age-ssh-key-path"); sv != "" {
							sshKeyPath = sv
						}
						a, err := New(ctx, loadSSHKeys, sshKeyPath)
						if err != nil {
							return exit.Error(exit.Unknown, err, "failed to create age backend")
						}

						ids, err := a.IdentityRecipients(ctx)
						if err != nil {
							return exit.Error(exit.Unknown, err, "failed to get age identities")
						}

						if len(ids) < 1 {
							out.Notice(ctx, "No identities found")
						}

						for _, id := range recipientsToString(ids) {
							out.Print(ctx, out.Secret(id))
						}

						return nil
					},
					Commands: []*cli.Command{
						{
							Name:  "add",
							Usage: "Add an existing age identity",
							Description: "" +
								"Add an existing age identity, interactively. " +
								"With --file the identity is read from a file instead, for example the output of age-keygen " +
								"(use - for stdin), and the only argument is the optional recipient of a plugin identity.",
							Flags: []cli.Flag{
								&cli.StringFlag{
									Name:  "file",
									Usage: "Read the identity from this file (e.g. age-keygen output). Use - for stdin. Lines starting with # are ignored",
								},
							},
							Action: func(ctx context.Context, cmd *cli.Command) error {
								ctx = ctxutil.WithGlobalFlags(ctx, cmd)
								loadSSHKeys := config.UserBool(ctx, "age.sshkeys")
								if bv := cmd.Bool("age-sshkeys"); bv {
									loadSSHKeys = bv
								}
								sshKeyPath := config.UserString(ctx, "age.ssh-key-path")
								if sv := cmd.String("age-ssh-key-path"); sv != "" {
									sshKeyPath = sv
								}
								a, err := New(ctx, loadSSHKeys, sshKeyPath)
								if err != nil {
									return exit.Error(exit.Unknown, err, "failed to create age backend")
								}

								idS, recEncm := cmd.Args().Get(0), cmd.Args().Get(1)
								if fn := cmd.String("file"); fn != "" {
									if cmd.Args().Len() > 1 {
										return exit.Error(exit.Usage, nil, "with --file, pass at most the recipient as an argument")
									}
									idS, err = readIdentityFile(fn, os.Stdin)
									if err != nil {
										return exit.Error(exit.Usage, err, "failed to read age identity from %s: %s", fn, err)
									}
									recEncm = cmd.Args().Get(0)
								} else if len(idS) > 0 {
									out.Warning(ctx, argvWarning("age identity", "leave it out to be prompted for it, or use --file"))
								}

								if len(idS) < 1 {
									idS, err = termio.AskForPassword(ctx, "the age identity starting in AGE-", false)
									if err != nil {
										return exit.Error(exit.Unknown, err, "failed to read age identity")
									}
								}
								if len(recEncm) < 1 && !isNativeAgeIdentity(idS) {
									recEncm, err = termio.AskForString(ctx, "Provide the corresponding age recipient", "")
									if err != nil {
										return exit.Error(exit.Unknown, err, "failed to read corresponding age recipient")
									}
									if recEncm == "" {
										return exit.Error(exit.Usage, nil, "recipient must not be empty for plugin identities")
									}
								}
								if isIdentityEncoding(recEncm) {
									out.Warning(ctx, "You have provided an identity as a recipient, recipients should start in 'age1'. This might not be properly supported, and gopass must read the identity keyring whenever it needs your recipients")
								}

								if err := lockKeyringAgent(); err != nil {
									return exit.Error(exit.Unknown, err, "failed to lock age agent before changing identities")
								}
								id, err := a.addIdentitySpec(ctx, idS, recEncm)
								if err != nil {
									return exit.Error(exit.Unknown, err, "failed to save age identity: %s", err)
								}

								rec := IdentityToRecipient(id)
								out.Noticef(ctx, "New age identities are not automatically added to your recipient list, consider adding it using 'gopass recipients add %s'", rec)
								out.Warning(ctx, "If you do not add this recipient to the recipient list, make sure to re-encrypt using 'gopass fsck --decrypt' to properly support this identity")

								return nil
							},
						},
						{
							Name:  "keygen",
							Usage: "Generate a new age identity",
							Description: "" +
								"Generate a new age identity",
							Flags: []cli.Flag{
								&cli.StringFlag{
									Name:  "password",
									Usage: "Password for the new key. Other users of this machine can read command line arguments; prefer the prompt or GOPASS_AGE_PASSWORD",
								},
								&cli.BoolFlag{
									Name:  "pq",
									Usage: "Generate a post-quantum hybrid (MLKEM768-X25519) identity",
								},
							},
							Action: func(ctx context.Context, cmd *cli.Command) error {
								ctx = ctxutil.WithGlobalFlags(ctx, cmd)
								loadSSHKeys := config.UserBool(ctx, "age.sshkeys")
								if bv := cmd.Bool("age-sshkeys"); bv {
									loadSSHKeys = bv
								}
								sshKeyPath := config.UserString(ctx, "age.ssh-key-path")
								if sv := cmd.String("age-ssh-key-path"); sv != "" {
									sshKeyPath = sv
								}
								a, err := New(ctx, loadSSHKeys, sshKeyPath)
								if err != nil {
									return exit.Error(exit.Unknown, err, "failed to create age backend")
								}

								if err := lockKeyringAgent(); err != nil {
									return exit.Error(exit.Unknown, err, "failed to lock age agent before changing identities")
								}
								pw := cmd.String("password")
								if pw != "" {
									out.Warning(ctx, argvWarning("password", "leave out --password to be prompted for it, or set GOPASS_AGE_PASSWORD"))
								} else {
									pw = ctxutil.GetAgePassphrase(ctx)
								}
								if pw == "" && config.UserString(ctx, "age.keyring-recipients") == "" {
									pw, err = termio.AskForPassword(ctx, "Enter password for new key", true)
									if err != nil {
										return err
									}
								}
								var rec string
								if cmd.Bool("pq") {
									rec, err = a.GenerateHybridIdentity(ctx, pw)
								} else {
									rec, err = a.GenerateIdentity(ctx, "", "", pw)
								}
								if err != nil {
									return exit.Error(exit.Unknown, err, "failed to generate age identity")
								}

								out.Printf(ctx, "New age identity created: %s", rec)
								out.Notice(ctx, "New age identities are not automatically added to your recipient list, consider adding it using 'gopass recipients add age1...'")
								out.Warning(ctx, "If you do not add this recipient to the recipient list, make sure to re-encrypt using 'gopass fsck --decrypt' to properly support this identity")

								return nil
							},
						},
						{
							Name:        "reencrypt",
							Usage:       "Re-encrypt the age identity keyring",
							Description: "Re-encrypt the existing identity keyring using age.keyring-recipients; store entries and recipients are unchanged",
							Action:      l.reencryptKeyring,
						},
						{
							Name:    "remove",
							Aliases: []string{"rm"},
							Usage:   "Remove an identity",
							Description: "" +
								"Remove all identity matching the argument",
							Action: func(ctx context.Context, cmd *cli.Command) error {
								ctx = ctxutil.WithGlobalFlags(ctx, cmd)
								loadSSHKeys := config.UserBool(ctx, "age.sshkeys")
								if bv := cmd.Bool("age-sshkeys"); bv {
									loadSSHKeys = bv
								}
								sshKeyPath := config.UserString(ctx, "age.ssh-key-path")
								if sv := cmd.String("age-ssh-key-path"); sv != "" {
									sshKeyPath = sv
								}
								a, err := New(ctx, loadSSHKeys, sshKeyPath)
								if err != nil {
									return exit.Error(exit.Unknown, err, "failed to create age backend")
								}
								victim := cmd.Args().First()
								if len(victim) == 0 {
									return exit.Error(exit.Usage, err, "missing argument to remove")
								}
								if isIdentityEncoding(victim) {
									out.Warning(ctx, argvWarning("age identity", "name the identity by its recipient"))
								}

								if err := lockKeyringAgent(); err != nil {
									return exit.Error(exit.Unknown, err, "failed to lock age agent before changing identities")
								}
								removed, err := a.removeIdentity(ctx, victim)
								if err != nil {
									return exit.Error(exit.Unknown, err, "failed to remove identity: %s", err)
								}
								if removed {
									out.Warning(ctx, "Make sure to run 'gopass fsck --decrypt' to re-encrypt your secrets without including that identity if it's not in your recipient list.")
								} else {
									out.Notice(ctx, "no matching identity found in list")
								}

								return nil
							},
						},
						{
							Name:  "sort",
							Usage: "Configure the preferred order of age identities for decryption",
							Description: "" +
								"Interactively configure the order in which your age identities are tried for decryption.\n" +
								"The order is persisted in the age.identities config option and used to deterministically\n" +
								"sort your identities before handing them to age (see issue #3393).",
							Action: func(ctx context.Context, cmd *cli.Command) error {
								ctx = ctxutil.WithGlobalFlags(ctx, cmd)
								loadSSHKeys := config.UserBool(ctx, "age.sshkeys")
								if bv := cmd.Bool("age-sshkeys"); bv {
									loadSSHKeys = bv
								}
								sshKeyPath := config.UserString(ctx, "age.ssh-key-path")
								if sv := cmd.String("age-ssh-key-path"); sv != "" {
									sshKeyPath = sv
								}
								a, err := New(ctx, loadSSHKeys, sshKeyPath)
								if err != nil {
									return exit.Error(exit.Unknown, err, "failed to create age backend")
								}

								ids, err := a.getAllIdentities(ctx)
								if err != nil {
									return exit.Error(exit.Unknown, err, "failed to get age identities: %s", err)
								}

								if len(ids) < 1 {
									out.Notice(ctx, "No identities found")

									return nil
								}

								// present the identities in their current effective order.
								// Only public recipient strings are shown and stored, never
								// secret key material.
								ordered := orderedIdentities(ctx, ids)
								items := make([]string, 0, len(ordered))
								for _, id := range ordered {
									if r := recipientOf(id); r != "" {
										items = append(items, r)
									} else {
										items = append(items, fmt.Sprintf("%T", id))
									}
								}

								sorted, res, err := termio.SortList(ctx, "Preferred order of age identities (tried top to bottom for decryption):", items)
								if err != nil {
									return exit.Error(exit.Unknown, err, "failed to sort identities: %s", err)
								}
								if res != termio.SortListSaved {
									out.Notice(ctx, "Aborted, no changes saved")

									return nil
								}

								cfg, _ := config.FromContext(ctx)
								if err := cfg.Set("", "age.identities", strings.Join(sorted, ",")); err != nil {
									return exit.Error(exit.Unknown, err, "failed to save config: %s", err)
								}

								out.Notice(ctx, "Saved preferred identity order to age.identities (recipients only, no secret key material)")

								return nil
							},
						},
					},
				},
				{
					Name:        "lock",
					Usage:       "Lock the age agent",
					Description: "Lock the age agent, this will remove all cached identities from memory and require you to re-enter any passwords for your identities when decrypting",
					Action:      l.lock,
					Hidden:      true,
				},
			},
		},
	}
}

// agentStatus reports whether the age agent is running and, best effort,
// its auto-lock countdown and capabilities via the hello negotiation, all
// fetched over a single connection.
func (l loader) agentStatus(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	client := agent.NewClient()
	info, err := client.Info()
	if err != nil {
		out.Printf(ctx, "Age agent is not running")

		return exit.Error(exit.Unknown, err, "agent not running")
	}
	out.Printf(ctx, "Age agent is running")
	if info.Status == "locked" {
		out.Printf(ctx, " (locked)")
	}

	caps := info.Capabilities
	// The auto-lock countdown is only meaningful while unlocked and only
	// when the agent advertises the lock-in query. A legacy agent answers
	// ERR to lock-in and reports -1, which must not be shown as "auto-lock
	// disabled" - we simply cannot know.
	if info.Status != "locked" && caps != nil && caps.Has("lock-in") {
		if info.LockInSeconds >= 0 {
			out.Printf(ctx, " (auto-locks in %s)", (time.Duration(info.LockInSeconds) * time.Second).String())
		} else {
			out.Printf(ctx, " (auto-lock disabled)")
		}
	}

	// The hello exchange must not change the output semantics above nor the
	// return value: any hello failure (including a legacy agent's ERR) just
	// means negotiation is unavailable.
	if caps != nil {
		// The hello payload comes from the process that owns the agent socket,
		// so treat it as untrusted and truncate it before echoing it back.
		if v, ok := caps.Value("version"); ok {
			out.Printf(ctx, " (agent version %s)", out.Truncated{V: out.Untrusted(v), N: 64})
		}
		out.Printf(ctx, "Capabilities: %s", out.Truncated{V: out.Untrusted(caps.Raw()), N: 256})
	} else {
		out.Printf(ctx, " (legacy agent, no capability negotiation)")
	}

	return nil
}

func isNativeAgeIdentity(id string) bool {
	return strings.HasPrefix(id, "AGE-SECRET-KEY-1") || strings.HasPrefix(id, "AGE-SECRET-KEY-PQ-1")
}

func (a *Age) addIdentitySpec(ctx context.Context, idS, recEncm string) (age.Identity, error) {
	if strings.ContainsAny(idS, "\r\n\x00 \t") {
		return nil, fmt.Errorf("age identity must not contain whitespace or control characters")
	}
	if strings.ContainsAny(recEncm, "\r\n\x00 \t") {
		return nil, fmt.Errorf("age recipient must not contain whitespace or control characters")
	}
	if recEncm != "" {
		if _, err := a.parseRecipients(ctx, []string{recEncm}); err != nil {
			return nil, fmt.Errorf("invalid age recipient: %w", err)
		}
	}

	raw := idS
	if recEncm != "" {
		raw = idS + "|" + recEncm
	}
	id, err := parseIdentity(raw)
	if err != nil {
		return nil, fmt.Errorf("failed to parse age identity: %w", err)
	}
	if err := a.addIdentity(ctx, id); err != nil {
		return nil, err
	}

	return id, nil
}

func (a *Age) removeIdentity(ctx context.Context, victim string) (bool, error) {
	ids, err := a.Identities(ctx)
	if err != nil {
		return false, fmt.Errorf("failed to read identities: %w", err)
	}
	newIds := make([]string, 0, len(ids))

	debug.Log("ranging over %d age identities", len(ids))
	for _, id := range ids {
		// We only manage native X25519, post-quantum hybrid, and plugin/wrapped
		// identities here; SSH identities are external and managed by ssh-keygen.
		switch x := id.(type) {
		case *age.X25519Identity:
			if x.Recipient().String() == victim || x.String() == victim {
				debug.Log("will remove X25519Identity %s", x.Recipient())

				continue
			}
		case *age.HybridIdentity:
			if x.Recipient().String() == victim || x.String() == victim {
				debug.Log("will remove HybridIdentity %s", x.Recipient())

				continue
			}
		case *wrappedIdentity:
			skip := false
			// to avoid fuzzy matching, let's match on entire parts
			for part := range strings.SplitSeq(x.String(), "|") {
				if part == victim {
					skip = true
				}
			}
			if skip {
				debug.Log("will remove Plugin Identity %s", x.SafeStr())

				continue
			}
		}

		newIds = append(newIds, fmt.Sprintf("%s", id))
	}
	if len(newIds) == len(ids) {
		return false, nil
	}

	// Invalidate our recipient id cache only when an identity was actually removed.
	if err := a.recpCache.Remove(idRecpCacheKey); err != nil {
		debug.Log("error invalidating age id recipient cache: %s", err)
	}

	return true, a.saveIdentities(ctx, newIds, false)
}

func (l loader) lock(ctx context.Context, cmd *cli.Command) error {
	if cmd != nil {
		ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	}
	// The agent is not the only cache: age.usekeychain keeps passphrases in the OS keyring
	// and may also cache them via pinentry external password cache.
	newAskPass(ctx).Lock()
	if config.UserBool(ctx, "age.usekeychain") {
		clearPinentryCache(filepath.Join(appdir.UserConfig(), "age", "identities"))
	}

	client := agent.NewClient()
	if err := client.Lock(); err != nil {
		return exit.Error(exit.Unknown, err, "failed to lock agent: %s", err)
	}

	return nil
}

// lockKeyringAgent invalidates cached credentials before an explicit mutation.
func lockKeyringAgent() error {
	client := agent.NewClient()
	if err := client.Ping(); err != nil {
		return nil
	}

	return client.Lock()
}

func (l loader) reencryptKeyring(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	a, err := New(ctx, false, "")
	if err != nil {
		return exit.Error(exit.Unknown, err, "failed to create age backend")
	}
	if err := lockKeyringAgent(); err != nil {
		return exit.Error(exit.Unknown, err, "failed to lock age agent before changing identities")
	}
	if err := a.reencryptIdentities(ctx); err != nil {
		return exit.Error(exit.Unknown, err, "failed to re-encrypt identity keyring: %s", err)
	}
	out.Notice(ctx, "Age identity keyring re-encrypted; agent credentials cleared")

	return nil
}

// argvWarning tells the user that a value given on the command line is visible
// in the process list, and what to do instead.
func argvWarning(what, instead string) string {
	return fmt.Sprintf("The %s was given on the command line, where other users of this machine can read it from the process list. Next time, %s.", what, instead)
}
