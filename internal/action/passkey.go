package action

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"unicode"

	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/cui"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store/root"
	"github.com/gopasspw/gopass/internal/tree"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/gopass"
	"github.com/gopasspw/gopass/pkg/passkey"
	"github.com/gopasspw/gopass/pkg/set"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/urfave/cli/v3"
)

// passkeySecretStore adapts the root store to the interface the passkey
// package expects, which is the one of the public gopass API.
type passkeySecretStore struct {
	rs *root.Store
}

func (p passkeySecretStore) List(ctx context.Context) ([]string, error) {
	return p.rs.List(ctx, tree.INF) //nolint:wrapcheck
}

func (p passkeySecretStore) Get(ctx context.Context, name, _ string) (gopass.Secret, error) {
	return p.rs.Get(ctx, name) //nolint:wrapcheck
}

func (p passkeySecretStore) Set(ctx context.Context, name string, sec gopass.Byter) error {
	return p.rs.Set(ctx, name, sec) //nolint:wrapcheck
}

func (p passkeySecretStore) SameRecipientScope(ctx context.Context, a, b string) bool {
	return p.rs.SameRecipientScope(ctx, a, b)
}

func (p passkeySecretStore) Exists(ctx context.Context, name string) bool {
	return p.rs.Exists(ctx, name)
}

func (p passkeySecretStore) Path() string {
	return p.rs.Path()
}

var errPasskeyImportPreflight = errors.New("passkey import preflight failed")

// passkeyImportStore uses the ordinary write and stage path, with commits
// deferred until the end of the import.
type passkeyImportStore struct {
	passkeySecretStore
	checked set.Set[string]
	written set.Set[string]
	mounts  set.Set[string]
	blocked set.Set[string]
}

func (p *passkeyImportStore) Set(ctx context.Context, name string, sec gopass.Byter) error {
	if err := p.check(ctx, name); err != nil {
		return err
	}
	if err := p.passkeySecretStore.Set(ctx, name, sec); err != nil {
		// The backend may have staged part of the write before failing.
		// Don't commit an index whose state we no longer know.
		p.blocked.Add(p.rs.MountPoint(name))

		return err
	}
	p.written.Add(name)
	p.mounts.Add(p.rs.MountPoint(name))

	return nil
}

func (p *passkeyImportStore) check(ctx context.Context, name string) error {
	if p.written[name] {
		return nil
	}
	mount := p.rs.MountPoint(name)
	if err := p.rs.CheckImport(ctx, name, !p.checked[mount]); err != nil {
		p.blocked.Add(mount)

		return fmt.Errorf("%w for %q: %w; inspect the destination store and resolve pending changes before retrying", errPasskeyImportPreflight, name, err)
	}
	p.checked.Add(mount)

	return nil
}

func (p *passkeyImportStore) commit(ctx context.Context) error {
	var errs []error

	for _, mount := range p.mounts.Elements() {
		if p.blocked[mount] {
			continue
		}
		label := mount
		if label == "" {
			label = "<root>"
		}

		storage := p.rs.Storage(ctx, mount)
		if storage == nil {
			errs = append(errs, fmt.Errorf("storage not available for %q", label))

			continue
		}
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)

			break
		}
		if err := storage.TryCommit(ctx, "Import passkeys"); err != nil {
			errs = append(errs, fmt.Errorf("failed to commit imported passkeys in %q: %w; inspect and resolve pending changes before retrying", label, err))

			continue
		}

		if config.Bool(config.WithMount(ctx, mount), "core.autopush") {
			if err := storage.TryPush(ctx, "", ""); err != nil {
				out.Warningf(ctx, "Imported passkeys were committed in %q but could not be pushed: %s", label, err)
			}
		}
	}

	return errors.Join(errs...)
}

func (s *passkeyHandler) store(ctx context.Context) *passkey.Store {
	return passkey.NewStore(ctx, passkeySecretStore{rs: s.Store})
}

// maxConfirmUserLen matches passkey.Credential.Label's 64-rune cap so an
// attacker-controlled Relying Party username cannot scroll consent context off
// the terminal viewport.
const maxConfirmUserLen = 64

// printableUser reduces a user label to printable single-spaced characters and
// caps its length to maxConfirmUserLen runes.
func printableUser(s string) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || !unicode.IsPrint(r)
	}), " ")
	if r := []rune(s); len(r) > maxConfirmUserLen {
		s = string(r[:maxConfirmUserLen]) + "…"
	}

	return s
}

func isUnderPasskeyPrefix(entry, prefix string) bool {
	if entry == "" || prefix == "" {
		return true
	}

	return strings.HasPrefix(entry, prefix+"/")
}

// confirm asks the user on the terminal to approve a ceremony.
func (s *passkeyHandler) confirm(ctx context.Context, req passkey.ConsentRequest) (bool, error) {
	return s.confirmWithPrefix(ctx, s.store(ctx).Prefix(), req)
}

func (s *passkeyHandler) confirmWithPrefix(ctx context.Context, prefix string, req passkey.ConsentRequest) (bool, error) {
	user := req.UserName
	if user == "" {
		user = req.UserDisplayName
	}
	user = printableUser(user)

	site := printablePath(req.RPID)
	if req.Origin != "" && req.Origin != "https://"+req.RPID {
		site += fmt.Sprintf(" (origin %s)", printablePath(req.Origin))
	}
	if req.TopOrigin != "" {
		site += fmt.Sprintf(" (embedded in %s)", printablePath(req.TopOrigin))
	}

	externalNotice := ""
	if req.Entry != "" && !isUnderPasskeyPrefix(req.Entry, prefix) {
		externalNotice = fmt.Sprintf(" [shared/external store outside %q]", prefix)
	}

	var question string

	switch req.Operation {
	case passkey.OperationRegister:
		question = fmt.Sprintf("Create a passkey for %q at %s in %q?", user, site, req.Destination)
		if req.Entry != "" {
			question = fmt.Sprintf("Create another passkey for %q at %s? The account already has one in %q.", user, site, req.Entry)
		}
	case passkey.OperationAuthenticate:
		question = fmt.Sprintf("Sign in to %s as %q with the passkey in %q%s?", site, user, req.Entry, externalNotice)
	case passkey.OperationDisclose:
		question = fmt.Sprintf("A passkey for %q at %s is already stored in %q%s. Tell the site about it?", user, site, req.Entry, externalNotice)
	default:
		return false, fmt.Errorf("unknown operation %s", req.Operation)
	}

	return termio.AskForConfirmation(ctx, question), nil
}

// authenticator returns the authenticator that uses the passkeys in st and
// asks for confirmation on the terminal.
func (s *passkeyHandler) authenticator(st *passkey.Store) *passkey.Authenticator {
	prefix := st.Prefix()

	return passkey.NewAuthenticator(st, passkey.ConsentByConfirmation(func(ctx context.Context, req passkey.ConsentRequest) (bool, error) {
		return s.confirmWithPrefix(ctx, prefix, req)
	}))
}

// passkeyError maps a failed ceremony to an exit code.
func passkeyError(err error) error {
	switch {
	case errors.Is(err, passkey.ErrDeclined):
		return exit.Error(exit.Aborted, err, "Aborted: %s", err)
	case errors.Is(err, passkey.ErrNoCredentials):
		return exit.Error(exit.NotFound, err, "%s", err)
	case errors.Is(err, passkey.ErrSelectionRequired):
		return exit.Error(exit.Usage, err, "%s. Use --credential to select one", err)
	case passkey.NameOf(err) == passkey.SecurityError, passkey.NameOf(err) == passkey.TypeError:
		return exit.Error(exit.Usage, err, "%s", err)
	case passkey.NameOf(err) == passkey.NotSupportedError:
		return exit.Error(exit.Unsupported, err, "%s", err)
	default:
		return exit.Error(exit.Unknown, err, "%s", err)
	}
}

// printJSON writes v as indented JSON to stdout.
func printJSON(ctx context.Context, v any) error {
	var buf bytes.Buffer

	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)

	if err := enc.Encode(v); err != nil {
		return exit.Error(exit.Unknown, err, "failed to encode response: %s", err)
	}

	out.Print(ctx, string(bytes.TrimRight(buf.Bytes(), "\n")))

	return nil
}

// decodeFlag decodes the base64url value of a flag. If the flag is not set
// n random bytes are returned.
func decodeFlag(cmd *cli.Command, name string, n int) ([]byte, error) {
	if cmd.IsSet(name) {
		// A flag that is given without a value is a mistake, not a request
		// for the default.
		if cmd.String(name) == "" {
			return nil, exit.Error(exit.Usage, nil, "--%s must not be empty", name)
		}

		buf, err := passkey.ParseBase64URL(cmd.String(name))
		if err != nil {
			return nil, exit.Error(exit.Usage, err, "invalid --%s: %s", name, err)
		}

		return buf, nil
	}

	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return nil, exit.Error(exit.Unknown, err, "failed to generate random --%s: %s", name, err)
	}

	return buf, nil
}

// originFlag returns the origin a ceremony is performed for. It defaults to
// the HTTPS origin of the RP ID. The origin must be one that is allowed to
// use the RP ID.
func originFlag(cmd *cli.Command, rpID string) (passkey.Origin, error) {
	origin := passkey.Origin{Origin: "https://" + rpID}
	if cmd.IsSet("origin") {
		origin.Origin = cmd.String("origin")
	}

	if _, err := passkey.ResolveRPID(origin.Origin, &rpID); err != nil {
		return origin, exit.Error(exit.Usage, err, "%s", err)
	}

	return origin, nil
}

// PasskeyList prints the stored passkeys.
func (s *passkeyHandler) PasskeyList(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)

	// RP IDs are domain names in lower case.
	rpID := strings.ToLower(cmd.Args().First())

	entries, err := s.store(ctx).List(ctx, rpID)
	if err != nil {
		if len(entries) == 0 {
			return exit.Error(exit.List, err, "failed to list passkeys: %s", printablePath(err.Error()))
		}
		out.Warningf(ctx, "Some passkeys could not be read: %s", printablePath(err.Error()))
	}

	if len(entries) == 0 {
		if rpID != "" {
			return exit.Error(exit.NotFound, nil, "No passkeys found for %q", rpID)
		}
		out.Noticef(ctx, "No passkeys found. Create one with '%s passkey create'", s.Name)

		return nil
	}

	var buf bytes.Buffer

	w := tabwriter.NewWriter(&buf, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "SECRET\tRP ID\tUSER\tALGORITHM\tCREATED\tCREDENTIAL ID")

	for _, e := range entries {
		created := "-"
		if !e.Credential.Created.IsZero() {
			created = e.Credential.Created.UTC().Format("2006-01-02")
		}

		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n",
			printablePath(e.Name),
			e.Credential.RPID,
			e.Credential.Label(),
			e.Credential.Algorithm(),
			created,
			passkey.Base64URL(e.Credential.ID),
		)
	}

	if err := w.Flush(); err != nil {
		return exit.Error(exit.IO, err, "failed to print passkeys: %s", err)
	}

	out.Print(ctx, string(bytes.TrimRight(buf.Bytes(), "\n")))

	return nil
}

// PasskeyCreate creates a new passkey and prints the registration response.
func (s *passkeyHandler) PasskeyCreate(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)

	rpID := strings.ToLower(cmd.Args().Get(0))
	user := cmd.Args().Get(1)

	if rpID == "" || user == "" {
		return exit.Error(exit.Usage, nil, "Usage: %s passkey create <rp-id> <user>", s.Name)
	}

	alg, err := passkey.ParseAlgorithm(cmd.String("algorithm"))
	if err != nil {
		return exit.Error(exit.Usage, err, "%s", err)
	}

	origin, err := originFlag(cmd, rpID)
	if err != nil {
		return err
	}

	st := s.store(ctx)

	handle, err := decodeFlag(cmd, "user-handle", 32)
	if err != nil {
		return err
	}

	if !cmd.IsSet("user-handle") {
		// The user handle is what identifies an account. Without one, a
		// passkey for a user that already has one is meant for the same
		// account.
		if cred, found := st.FindUser(ctx, rpID, user); found {
			handle = cred.UserHandle
		}
	}

	challenge, err := decodeFlag(cmd, "challenge", 32)
	if err != nil {
		return err
	}

	displayName := cmd.String("display-name")
	if displayName == "" {
		displayName = user
	}

	opts := &passkey.CreationOptions{
		RP:               passkey.RelyingParty{ID: &rpID, Name: rpID},
		User:             passkey.User{ID: handle, Name: user, DisplayName: displayName},
		Challenge:        challenge,
		PubKeyCredParams: []passkey.CredentialParameter{{Type: "public-key", Alg: alg}},
	}

	rsp, entry, err := s.authenticator(st).Register(ctx, origin, opts)
	if err != nil {
		return passkeyError(err)
	}

	if entry.Warning != nil {
		out.Warningf(ctx, "%s", printablePath(entry.Warning.Error()))
	}

	// Standard output carries the response. It must stay parseable if it is
	// not read by a human.
	if ctxutil.IsTerminal(ctx) {
		out.OKf(ctx, "Stored passkey for %q at %s in %q", printableUser(user), entry.Credential.RPID, entry.Name)
	}

	return printJSON(ctx, rsp)
}

// PasskeyAssert signs a challenge with a passkey and prints the
// authentication response.
func (s *passkeyHandler) PasskeyAssert(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)

	name := cmd.Args().First()
	if name == "" {
		return exit.Error(exit.Usage, nil, "Usage: %s passkey assert <rp-id|secret> --challenge <challenge>", s.Name)
	}

	if !cmd.IsSet("challenge") {
		return exit.Error(exit.Usage, nil, "--challenge is required")
	}

	challenge, err := decodeFlag(cmd, "challenge", 0)
	if err != nil {
		return err
	}

	credentialID, err := credentialFlag(cmd)
	if err != nil {
		return err
	}

	verification := cmd.String("user-verification")
	if !slices.Contains([]string{"", "required", "preferred", "discouraged"}, verification) {
		return exit.Error(exit.Usage, nil, "invalid --user-verification %q, use one of required, preferred or discouraged", verification)
	}

	request := func(rpID string) *passkey.RequestOptions {
		return &passkey.RequestOptions{
			Challenge:        challenge,
			RPID:             &rpID,
			UserVerification: verification,
		}
	}

	st := s.store(ctx)
	auth := s.authenticator(st)

	// The argument is the name of a secret with passkeys or an RP ID. Each
	// secret is read once: the passkey that is used is one of those read.
	entries, err := s.passkeysOf(ctx, st, name)
	if err != nil {
		return err
	}

	if entries == nil {
		rpID := strings.ToLower(name)

		origin, err := originFlag(cmd, rpID)
		if err != nil {
			return err
		}

		entries, err = auth.Candidates(ctx, origin, request(rpID))
		if err != nil {
			return passkeyError(err)
		}
	}

	entry, err := s.passkeySelect(ctx, entries, credentialID, "Please select the passkey to sign in with")
	if err != nil {
		return err
	}

	rpID := entry.Credential.RPID

	origin, err := originFlag(cmd, rpID)
	if err != nil {
		return err
	}

	rsp, used, err := auth.AuthenticateWith(ctx, origin, request(rpID), entry)
	if err != nil {
		return passkeyError(err)
	}

	if used.Warning != nil {
		out.Warningf(ctx, "%s", printablePath(used.Warning.Error()))
	}

	return printJSON(ctx, rsp)
}

// credentialFlag returns the value of --credential, or nil if it is not set.
func credentialFlag(cmd *cli.Command) ([]byte, error) {
	if !cmd.IsSet("credential") {
		return nil, nil
	}

	return decodeFlag(cmd, "credential", 0)
}

// passkeysOf returns the passkeys in the secret with the given name. It
// returns nil if the name is meant as an RP ID: if there is no such secret,
// or if it holds no passkeys and the name could be a domain. A domain never
// contains a "/", but a secret named like one ("example.com") is common.
func (s *passkeyHandler) passkeysOf(ctx context.Context, st *passkey.Store, name string) ([]passkey.Entry, error) {
	if !s.Store.Exists(ctx, name) {
		return nil, nil
	}

	entries, err := st.Load(ctx, name)
	if err != nil {
		if len(entries) == 0 {
			if errors.Is(err, passkey.ErrInvalidCredential) {
				return nil, exit.Error(exit.Unknown, err, "failed to parse the passkeys in %q: %s", name, printablePath(err.Error()))
			}

			return nil, exit.Error(exit.Decrypt, err, "%s", printablePath(err.Error()))
		}
		out.Warningf(ctx, "Some passkeys in %q could not be parsed: %s", name, printablePath(err.Error()))
	}

	if len(entries) > 0 {
		return entries, nil
	}

	if strings.Contains(name, "/") {
		return nil, exit.Error(exit.NotFound, nil, "No passkeys found in %q", name)
	}

	debug.Log("%s holds no passkeys, using it as an RP ID", name)

	return nil, nil
}

// passkeySelect picks the passkey to use among entries: the one with the
// given ID, the only one, or the one the user selects.
func (s *passkeyHandler) passkeySelect(ctx context.Context, entries []passkey.Entry, credentialID []byte, prompt string) (passkey.Entry, error) {
	if len(credentialID) > 0 {
		entries = slices.DeleteFunc(slices.Clone(entries), func(e passkey.Entry) bool {
			return !bytes.Equal(e.Credential.ID, credentialID)
		})
	}

	switch len(entries) {
	case 0:
		return passkey.Entry{}, exit.Error(exit.NotFound, passkey.ErrNoCredentials, "No matching passkey found")
	case 1:
		return entries[0], nil
	}

	if len(credentialID) > 0 && !slices.ContainsFunc(entries, func(e passkey.Entry) bool { return e.Name != entries[0].Name }) {
		// A line that was copied within a secret is the same passkey.
		return entries[0], nil
	}

	if !ctxutil.IsInteractive(ctx) || !ctxutil.IsTerminal(ctx) || ctxutil.IsAlwaysYes(ctx) {
		if len(credentialID) > 0 {
			return passkey.Entry{}, exit.Error(exit.Usage, nil, "The passkey is stored in more than one secret. Name the secret to select one")
		}

		return passkey.Entry{}, exit.Error(exit.Usage, passkey.ErrSelectionRequired, "%d passkeys match. Use --credential to select one", len(entries))
	}

	choices := make([]string, 0, len(entries))
	for _, e := range entries {
		choices = append(choices, passkeyChoice(e))
	}

	act, sel := cui.GetSelection(ctx, prompt, choices)
	if act != "default" || sel < 0 || sel >= len(entries) {
		return passkey.Entry{}, exit.Error(exit.Aborted, nil, "user aborted")
	}

	return entries[sel], nil
}

// passkeyChoice describes a passkey in a selection. Passkeys of the same
// account, e.g. one that works and one the site never accepted, have the
// same label and are stored in the same secret. They are told apart by when
// they were created and by the start of their ID, as printed by list.
func passkeyChoice(e passkey.Entry) string {
	details := make([]string, 0, 2)
	if !e.Credential.Created.IsZero() {
		details = append(details, "created "+e.Credential.Created.UTC().Format("2006-01-02"))
	}

	id := passkey.Base64URL(e.Credential.ID).String()
	if len(id) > 8 {
		id = id[:8] + "…"
	}
	details = append(details, "ID "+id)

	return fmt.Sprintf("%s - %s (%s)", e.Credential.Label(), printablePath(e.Name), strings.Join(details, ", "))
}

// printablePath strips control and non-printable runes from a secret name
// before writing it to a terminal, so a name in a shared store cannot inject
// escape sequences or extra table rows.
func printablePath(name string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}

		return r
	}, name)
}

// PasskeyRemove removes a passkey from the secret holding it.
func (s *passkeyHandler) PasskeyRemove(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)

	name := cmd.Args().First()
	if name == "" {
		return exit.Error(exit.Usage, nil, "Usage: %s passkey remove <rp-id|secret> [--credential <id>]", s.Name)
	}

	credentialID, err := credentialFlag(cmd)
	if err != nil {
		return err
	}

	st := s.store(ctx)

	entries, err := s.passkeysOf(ctx, st, name)
	if err != nil {
		return err
	}

	if entries == nil {
		rpID := strings.ToLower(name)

		entries, err = st.List(ctx, rpID)
		if err != nil {
			if len(entries) == 0 {
				return exit.Error(exit.List, err, "failed to list passkeys: %s", printablePath(err.Error()))
			}
			out.Warningf(ctx, "Some passkeys could not be read: %s", printablePath(err.Error()))
		}

		if len(entries) == 0 {
			return exit.Error(exit.NotFound, passkey.ErrNoCredentials, "No passkeys found for %q", rpID)
		}
	}

	entry, err := s.passkeySelect(ctx, entries, credentialID, "Please select the passkey to remove")
	if err != nil {
		return err
	}

	cred := entry.Credential

	if !cmd.Bool("force") {
		question := fmt.Sprintf("Remove the passkey for %q at %s (%s) from %q?", cred.Label(), cred.RPID, passkey.Base64URL(cred.ID), entry.Name)
		if !termio.AskForConfirmation(ctx, question) {
			return exit.Error(exit.Aborted, nil, "Aborted: the passkey was not removed")
		}
	}

	left, err := st.Remove(ctx, entry.Name, cred.ID)
	if err != nil {
		if !errors.Is(err, passkey.ErrNotSynced) {
			return exit.Error(exit.Encrypt, err, "failed to remove the passkey from %q: %s", entry.Name, printablePath(err.Error()))
		}
		out.Warningf(ctx, "%s", printablePath(err.Error()))
	}

	out.OKf(ctx, "Removed the passkey for %q at %s from %q", cred.Label(), cred.RPID, entry.Name)
	out.Noticef(ctx, "The site still lists it. Remove it there as well if you no longer use it")

	if left == 0 {
		out.Noticef(ctx, "%s holds no passkeys anymore. Remove it with '%s rm %q' if it is no longer needed", printablePath(entry.Name), s.Name, entry.Name)
	}

	return nil
}

// PasskeyImport imports the passkeys of a Credential Exchange Format file.
func (s *passkeyHandler) PasskeyImport(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)

	file := cmd.Args().First()
	if file == "" {
		return exit.Error(exit.Usage, nil, "Usage: %s passkey import <file>", s.Name)
	}

	in := stdin

	if file != "-" {
		fh, err := os.Open(file) //nolint:gosec
		if err != nil {
			return exit.Error(exit.IO, err, "failed to open %q: %s", file, printablePath(err.Error()))
		}
		defer fh.Close() //nolint:errcheck

		fi, err := fh.Stat()
		if err != nil {
			return exit.Error(exit.IO, err, "failed to stat %q: %s", file, printablePath(err.Error()))
		}
		if !fi.Mode().IsRegular() {
			return exit.Error(exit.IO, nil, "refusing to import non-regular file %q", file)
		}

		in = fh
	}

	creds, err := passkey.ImportCXF(in)
	if err != nil {
		if len(creds) == 0 {
			return exit.Error(exit.Unknown, err, "failed to import %q: %s", file, printablePath(err.Error()))
		}
		out.Warningf(ctx, "Some passkeys could not be imported: %s", printablePath(err.Error()))
	}

	batch := &passkeyImportStore{passkeySecretStore: passkeySecretStore{rs: s.Store}}
	st := passkey.NewStore(ctx, batch)
	overwrite := cmd.Bool("overwrite")
	// Each write stages synchronously; no background commit can contend
	// with the next add in the same repository.
	stageCtx := ctxutil.WithGitCommit(ctx, false)
	var importErr error
	for _, cred := range creds {
		var (
			name string
			err  error
		)
		if overwrite {
			name, err = st.PutOverwrite(stageCtx, cred)
		} else {
			name, err = st.Put(stageCtx, cred)
		}
		if err != nil {
			switch {
			case errors.Is(err, errPasskeyImportPreflight):
				importErr = exit.Error(exit.Git, err, "%s", printablePath(err.Error()))
			case errors.Is(err, passkey.ErrNotSynced):
				importErr = exit.Error(exit.Git, err, "%s; inspect and resolve pending changes before retrying", printablePath(err.Error()))
			default:
				importErr = exit.Error(exit.Encrypt, err, "failed to store the passkey for %q at %s: %s", cred.Label(), cred.RPID, printablePath(err.Error()))
			}

			break
		}
		// An unchanged credential does not call Set. Don't silently
		// succeed if a prior import left it staged or untracked.
		if err := batch.check(stageCtx, name); err != nil {
			importErr = exit.Error(exit.Git, err, "%s", printablePath(err.Error()))

			break
		}
		out.Printf(ctx, "Imported passkey for %q at %s into %q", cred.Label(), cred.RPID, name)
	}

	// Finish committing the earlier writes even if a later credential failed.
	if ctxutil.IsGitCommit(ctx) {
		if err := batch.commit(ctx); err != nil {
			if importErr == nil {
				return exit.Error(exit.Git, err, "%s", printablePath(err.Error()))
			}
			out.Warningf(ctx, "%s", printablePath(err.Error()))
		}
	}
	if importErr != nil {
		return importErr
	}

	out.OKf(ctx, "Imported %d passkeys", len(creds))

	return nil
}

// PasskeyExport exports passkeys as a Credential Exchange Format document.
func (s *passkeyHandler) PasskeyExport(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)

	rpID := strings.ToLower(cmd.Args().First())

	entries, err := s.store(ctx).List(ctx, rpID)
	if err != nil {
		// An export that silently lacks passkeys is worse than none.
		return exit.Error(exit.List, err, "failed to read all passkeys: %s", printablePath(err.Error()))
	}

	if len(entries) == 0 {
		return exit.Error(exit.NotFound, nil, "No passkeys found")
	}

	var buf bytes.Buffer
	defer func() {
		clear(buf.Bytes())
	}()

	exported, skipped, err := passkey.ExportCXF(&buf, entries)
	if err != nil {
		return exit.Error(exit.Unknown, err, "failed to export passkeys: %s", printablePath(err.Error()))
	}

	for _, e := range skipped {
		out.Warningf(ctx, "Not exported, the format does not support signature counters: %q (%s)", e.Name, e.Credential.Label())
	}

	if len(exported) == 0 {
		return exit.Error(exit.Unsupported, nil, "None of the passkeys can be exported")
	}

	file := cmd.String("output")
	if cmd.IsSet("output") && file == "" {
		return exit.Error(exit.Usage, nil, "--output must not be empty")
	}

	out.Warningf(ctx, "The export contains the private keys of %d passkeys and is not encrypted", len(exported))

	if !cmd.Bool("force") && !ctxutil.IsAlwaysYes(ctx) {
		dest := "standard output"
		if file != "" && file != "-" {
			dest = fmt.Sprintf("%q", printablePath(file))
		}
		question := fmt.Sprintf("Export %d unencrypted passkey private keys to %s?", len(exported), dest)
		if !termio.AskForConfirmation(ctx, question) {
			return exit.Error(exit.Aborted, nil, "Aborted: no passkeys were exported")
		}
	}

	if file == "" || file == "-" {
		// The document holds private keys. It is printed, but not logged.
		out.Print(ctx, out.Secret(bytes.TrimRight(buf.Bytes(), "\n")))

		return nil
	}

	if err := writeNewFile(file, buf.Bytes()); err != nil {
		return exit.Error(exit.IO, err, "failed to write %q: %s", file, printablePath(err.Error()))
	}

	out.OKf(ctx, "Exported %d passkeys to %q", len(exported), file)

	return nil
}

// writeNewFile writes data to a new file that only the user can read. A file
// that is already there is not replaced, and none is left behind if writing
// fails: the data is a set of private keys.
func writeNewFile(name string, data []byte) error {
	fh, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec
	if err != nil {
		return err //nolint:wrapcheck
	}

	_, err = fh.Write(data)
	if cerr := fh.Close(); err == nil {
		err = cerr
	}

	if err != nil {
		_ = os.Remove(name)

		return err //nolint:wrapcheck
	}

	return nil
}
