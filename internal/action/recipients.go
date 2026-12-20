package action

import (
	"context"
	"errors"
	"fmt"

	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/cui"
	"github.com/gopasspw/gopass/internal/diff"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/tree"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/pair"
	"github.com/gopasspw/gopass/pkg/set"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/urfave/cli/v3"
)

var removalWarning = `


@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@
@   WARNING: REMOVING A USER WILL NOT REVOKE ACCESS FROM OLD REVISONS!   @
@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@
THE USER %s WILL STILL BE ABLE TO ACCESS ANY OLD COPY OF THE STORE AND
ANY OLD REVISION THEY HAD ACCESS TO.

ANY CREDENTIALS THIS USER HAD ACCESS TO NEED TO BE CONSIDERED COMPROMISED
AND SHOULD BE REVOKED.

This feature is only meant for revoking access to any added or changed
credentials.

`

// RecipientsPrint prints all recipients per store.
func (s *recipientHandler) RecipientsPrint(ctx context.Context, cmd *cli.Command) error {
	if cmd.Args().Len() > 0 {
		return exit.Error(exit.Usage, nil, "Usage: %s recipients [--pretty] [--json]", s.Name)
	}

	return s.recipientsPrint(ctx, cmd, "")
}

// RecipientsList prints recipients below an optional prefix.
func (s *recipientHandler) RecipientsList(ctx context.Context, cmd *cli.Command) error {
	return s.recipientsPrint(ctx, cmd, cmd.Args().First())
}

func (s *recipientHandler) recipientsPrint(ctx context.Context, cmd *cli.Command, prefix string) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)

	var t *tree.Root
	var err error
	if prefix == "" {
		t, err = s.Store.RecipientsTree(ctx, cmd.Bool("pretty"))
	} else {
		t, err = s.Store.RecipientsTreePrefix(ctx, cmd.Bool("pretty"), prefix)
	}
	if err != nil {
		if errors.Is(err, tree.ErrNotFound) {
			return exit.Error(exit.NotFound, nil, "Recipient subtree %q not found", prefix)
		}

		return exit.Error(exit.List, err, "failed to list recipients: %s", err)
	}

	if prefix != "" {
		t, err = t.FindFolder(prefix)
		if err != nil {
			return exit.Error(exit.NotFound, nil, "Recipient subtree %q not found", prefix)
		}
		t.SetName(prefix)
	}

	if cmd.Bool("json") {
		return jsonWrite(stdout, t.List(tree.INF))
	}

	if prefix == "" {
		out.Printf(ctx, "Hint: run 'gopass sync' to import any missing public keys")
	}

	fmt.Fprintln(stdout, t.Format(tree.INF))

	return nil
}

func (s *recipientHandler) recipientsList(ctx context.Context) []string {
	t, err := s.Store.RecipientsTree(ctxutil.WithHidden(ctx, true), false)
	if err != nil {
		debug.Log("failed to list recipients: %s", err)

		return nil
	}

	return t.List(tree.INF)
}

// RecipientsComplete will print a list of recipients for bash
// completion.
func (s *recipientHandler) RecipientsComplete(ctx context.Context, cmd *cli.Command) {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	if ok, err := s.Store.IsInitialized(ctx); err != nil || !ok {
		debug.Log("store not initialized: %v", err)

		return
	}

	for _, v := range s.recipientsList(ctx) {
		writeCompletionCandidate(v)
	}
}

// RecipientsAck reviews recipient changes across all stores (or the store
// named by --store) and updates the locally pinned recipients hashes after
// interactive confirmation.
func (s *recipientHandler) RecipientsAck(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)

	stores := append([]string{""}, s.Store.MountPoints()...)
	explicitStore := cmd.IsSet("store")
	if explicitStore {
		stores = []string{cmd.String("store")}
	}

	for _, alias := range stores {
		if err := s.recipientsAck(ctx, alias, explicitStore); err != nil {
			return err
		}
	}

	return nil
}

// recipientsAck shows the recipients of a store whose list differs from the
// acknowledged pins (root and subdirectories), and updates the local pins if
// the user accepts the changes.
func (s *recipientHandler) recipientsAck(ctx context.Context, alias string, explicitStore bool) error {
	sub, err := s.Store.GetSubStore(alias)
	if err != nil {
		return exit.Error(exit.NotFound, err, "store %q not found: %s", alias, err)
	}

	statuses, err := sub.RecipientPinStatuses(ctx)
	if err != nil {
		return exit.Error(exit.Recipients, err, "failed to read the recipients of store %q: %s", alias, err)
	}

	storeLabel := alias
	if storeLabel == "" {
		storeLabel = "<root>"
	}

	changed := false
	for _, st := range statuses {
		if !st.HasChanges {
			continue
		}
		changed = true

		allIDs := make([]string, 0, len(st.OldIDs)+len(st.NewIDs))
		allIDs = append(allIDs, st.OldIDs...)
		allIDs = append(allIDs, st.NewIDs...)
		var names map[string]string
		if sub.Crypto() != nil {
			names = sub.Crypto().FormatKeys(ctx, allIDs)
		}
		formatLine := func(prefix, id string) string {
			if name := names[id]; name != "" && name != id {
				return fmt.Sprintf("  %s %s  %s", prefix, out.Untrusted(id), out.Untrusted(name))
			}

			return fmt.Sprintf("  %s %s", prefix, out.Untrusted(id))
		}

		out.Printf(ctx, "Store:  %s (crypto: %s)", out.Untrusted(storeLabel), out.Untrusted(st.Crypto))
		out.Printf(ctx, "File:   %s", out.Untrusted(st.IDFile))
		if st.OldHash == "" {
			out.Printf(ctx, "Status: unpinned (new pin: %s)", st.NewHash)
		} else {
			out.Printf(ctx, "Old:    %s", st.OldHash)
			out.Printf(ctx, "New:    %s", st.NewHash)
		}

		if len(st.OldIDs) == 0 && st.OldHash != "" {
			out.Printf(ctx, "Recipients (no previous recipient snapshot recorded):")
			for _, id := range st.NewIDs {
				out.Printf(ctx, "%s", formatLine("+", id))
			}
		} else {
			added, removed := diff.List(st.OldIDs, st.NewIDs)
			oldSet := set.New(st.OldIDs...)
			newSet := set.New(st.NewIDs...)

			out.Printf(ctx, "Recipients diff:")
			for _, id := range removed {
				out.Printf(ctx, "%s", formatLine("-", id))
			}
			for _, id := range added {
				out.Printf(ctx, "%s", formatLine("+", id))
			}
			for _, id := range st.NewIDs {
				if oldSet.Contains(id) && newSet.Contains(id) {
					out.Printf(ctx, "%s", formatLine(" ", id))
				}
			}
		}
	}

	if !changed {
		if explicitStore {
			out.OKf(ctx, "Recipients hash is already up to date for store %q.", out.Untrusted(storeLabel))
		}

		return nil
	}

	if !termio.AskForConfirmation(ctx, fmt.Sprintf("Do you want to acknowledge and trust these recipient changes for store %q?", out.Untrusted(storeLabel))) {
		out.Warningf(ctx, "Recipients of the store %q not acknowledged", out.Untrusted(storeLabel))

		return nil
	}

	if err := sub.AckRecipients(ctxutil.WithHidden(ctx, true), statuses...); err != nil {
		return exit.Error(exit.Recipients, err, "failed to acknowledge the recipients of store %q: %s", alias, err)
	}

	out.OKf(ctx, "Updated recipients hash for store %q.", out.Untrusted(storeLabel))

	return nil
}

// RecipientsAdd adds new recipients.
func (s *recipientHandler) RecipientsAdd(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	store := cmd.String("store")
	force := cmd.Bool("force")
	added := 0

	// select store.
	if store == "" {
		store = cui.AskForStore(ctx, s.Store)
	}

	if err := s.Store.CheckRecipients(ctx, store); err != nil && !force {
		out.Errorf(ctx, "%s. Please remove expired keys or extend their validity. See https://go.gopass.pw/faq#expired-recipients", err.Error())

		return exit.Error(exit.Recipients, err, "recipients invalid: %q", err)
	}

	crypto := s.Store.Crypto(ctx, store)

	// select recipient.
	recipients := cmd.Args().Slice()
	if len(recipients) < 1 {
		out.Notice(ctx, "Fetching available recipients. Please wait...")

		debug.Log("no recipients given, asking for selection")
		r, err := s.recipientsSelectForAdd(ctx, store)
		if err != nil {
			return err
		}
		recipients = r
	}

	debug.Log("adding recipients: %+v", recipients)
	for _, r := range recipients {
		key, ok := s.recipientKeyForAdd(ctx, store, r, force)
		if !ok {
			continue
		}

		if !force && !termio.AskForConfirmation(ctx, fmt.Sprintf("Do you want to add %q (key %q) as a recipient to the store %q?", crypto.FormatKey(ctx, key, ""), key, store)) {
			continue
		}

		if err := s.Store.AddRecipient(ctx, store, r); err != nil {
			return exit.Error(exit.Recipients, err, "failed to add recipient %q: %s", r, err)
		}
		added++
	}
	if added < 1 {
		return exit.Error(exit.Unknown, nil, "no key added")
	}

	out.Printf(ctx, "\nAdded %d recipients", added)
	out.Printf(ctx, "You need to run 'gopass sync' to push these changes")

	return nil
}

// recipientKeyForAdd returns the key that r selects, by its fingerprint if the
// backend knows one, so that the user confirms the key that gets added. It
// returns false if r selects no usable key or more than one. An r that names
// a set of keys is returned as it is, after its keys are printed.
func (s *recipientHandler) recipientKeyForAdd(ctx context.Context, store, r string, force bool) (string, bool) {
	crypto := s.Store.Crypto(ctx, store)

	keys, err := crypto.FindRecipients(ctx, r)
	if err != nil {
		out.Warningf(ctx, "Failed to list public key %q: %s", out.Untrusted(r), err)
		if imported := s.importRecipientKey(ctx, store, r); !imported && !force {
			return "", false
		}
		keys = []string{r}
	}
	if backend.NamesKeySet(crypto, r) {
		out.Printf(ctx, "%s selects %d keys at the moment:", out.Untrusted(r), len(keys))
		for _, k := range keys {
			out.Printf(ctx, "  %s", out.Untrusted(k))
		}

		return r, true
	}
	if len(keys) > 1 {
		out.Errorf(ctx, "%q matches %d keys. Add the one you mean by its fingerprint:", out.Untrusted(r), len(keys))
		for _, k := range keys {
			out.Printf(ctx, "  %s  %s", crypto.Fingerprint(ctx, k), out.Untrusted(crypto.FormatKey(ctx, k, "")))
		}

		return "", false
	}
	if len(keys) < 1 && !force && crypto.Name() == "gpgcli" {
		out.Printf(ctx, "Warning: No matching valid key found. If the key is in your keyring you may need to validate it.")
		out.Printf(ctx, "If this is your key: gpg --edit-key %s; trust (set to ultimate); quit", out.Untrusted(r))
		out.Printf(ctx, "If this is not your key: gpg --edit-key %s; lsign; trust; save; quit", out.Untrusted(r))
		out.Printf(ctx, "You may need to run 'gpg --update-trustdb' afterwards")

		return "", false
	}

	debug.Log("found recipients for %q: %+v", r, keys)

	key := r
	if len(keys) == 1 {
		key = keys[0]
	}
	if fp := crypto.Fingerprint(ctx, key); fp != "" {
		key = fp
	}

	return key, true
}

// importRecipientKey imports the key the store holds for r and reports
// whether the keyring has a usable key for r afterwards.
func (s *recipientHandler) importRecipientKey(ctx context.Context, store, r string) bool {
	sub, err := s.Store.GetSubStore(store)
	if err != nil {
		return false
	}

	ctx = config.WithMount(ctx, store)
	if err := sub.ImportMissingPublicKeys(ctx, r); err != nil {
		out.Warningf(ctx, "Failed to import missing public keys: %s", err)
	}

	// ImportMissingPublicKeys only logs keys it could not import, so look the
	// key up again to see whether it is in the keyring now.
	found, err := sub.Crypto().FindRecipients(ctx, r)

	return err == nil && len(found) > 0
}

// RecipientsRemove removes recipients.
func (s *recipientHandler) RecipientsRemove(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	store := cmd.String("store")
	force := cmd.Bool("force")
	removed := 0

	// select store if none is given.
	if !cmd.IsSet("store") {
		store = cui.AskForStore(ctx, s.Store)
	}

	// get the crypto backend from the store so we can perform the correct
	// recipient checks.
	crypto := s.Store.Crypto(ctx, store)

	// ask to select a recipient if none are given.
	recipients := cmd.Args().Slice()
	if len(recipients) < 1 {
		rs, err := s.recipientsSelectForRemoval(ctx, store)
		if err != nil {
			return err
		}
		recipients = rs
	}

	// try to remove all given recipients.
	for _, r := range recipients {
		knownRecipients := s.Store.ListRecipients(ctx, store)
		if !force && len(knownRecipients) <= 1 {
			return exit.Error(exit.Recipients, nil, "refusing to remove the last remaining recipient from store %q (use --force to override)", out.Untrusted(store))
		}

		// check and warn if the user is trying to remove themselves
		kl, err := crypto.FindIdentities(ctx, r)
		if err == nil && len(kl) > 0 {
			if !termio.AskForConfirmation(ctx, fmt.Sprintf("Do you want to remove yourself (%s) from the recipients?", out.Untrusted(r))) {
				continue
			}
		}

		// if a literal recipient (e.g. ID) is given just remove that w/o any kind of lookups.
		if set.Contains(knownRecipients, r) {
			debug.Log("Removing %q from %q (direct)", r, store)
			if err := s.Store.RemoveRecipient(ctx, store, r); err != nil {
				return exit.Error(exit.Recipients, err, "failed to remove recipient %q: %s", out.Untrusted(r), err)
			}

			fmt.Fprintf(stdout, removalWarning, out.Untrusted(r))
			removed++

			continue
		}

		recp, skip, err := s.resolveRecipientForRemove(ctx, crypto, r, force)
		if err != nil {
			return err
		}
		if skip {
			continue
		}

		debug.Log("Removing %q from %q (indirect)", recp, store)
		if err := s.Store.RemoveRecipient(ctx, store, recp); err != nil {
			return exit.Error(exit.Recipients, err, "failed to remove recipient %q: %s", out.Untrusted(recp), err)
		}

		fmt.Fprintf(stdout, removalWarning, out.Untrusted(r))
		removed++
	}

	if removed < 1 {
		return exit.Error(exit.Unknown, nil, "no key removed")
	}

	out.Printf(ctx, "\nRemoved %d recipients", removed)
	out.Printf(ctx, "You need to run 'gopass sync' to push these changes")

	return nil
}

func (s *recipientHandler) resolveRecipientForRemove(ctx context.Context, crypto backend.Crypto, r string, force bool) (string, bool, error) {
	// look up the full key ID of the given recipient (could be email or any kind of short ID)
	keys, err := crypto.FindRecipients(ctx, r)
	if err != nil {
		out.Printf(ctx, "WARNING: Failed to list public key %q: %s", out.Untrusted(r), err)
		out.Printf(ctx, "Hint: You can use `--force` to remove unknown keys.")
		if !force {
			return "", true, nil
		}

		keys = []string{r}
	}
	debug.Log("FindRecipients translated %q into %v", r, keys)

	if len(keys) < 1 && !force {
		out.Printf(ctx, "Warning: No matching valid key found. If the key is in your keyring you may need to validate it.")
		out.Printf(ctx, "If this is your key: gpg --edit-key %s; trust (set to ultimate); quit", out.Untrusted(r))
		out.Printf(ctx, "If this is not your key: gpg --edit-key %s; lsign; trust; save; quit", out.Untrusted(r))
		out.Printf(ctx, "You may need to run 'gpg --update-trustdb' afterwards")

		return "", true, nil
	}

	if len(keys) > 1 {
		out.Errorf(ctx, "Ambiguous recipient %q matches %d keys; please specify a full fingerprint:", out.Untrusted(r), len(keys))
		for _, k := range keys {
			out.Printf(ctx, "  - %s (%s)", out.Untrusted(k), out.Untrusted(crypto.FormatKey(ctx, k, "")))
		}

		return "", false, exit.Error(exit.Recipients, nil, "ambiguous recipient %q", out.Untrusted(r))
	}

	recp := r
	if len(keys) == 1 {
		if nr := crypto.Fingerprint(ctx, keys[0]); nr != "" {
			debug.Log("Fingerprint translated %q into %q", keys[0], nr)
			recp = nr
		}
	}

	return recp, false, nil
}

func (s *recipientHandler) recipientsSelectForRemoval(ctx context.Context, store string) ([]string, error) {
	crypto := s.Store.Crypto(ctx, store)

	ids := s.Store.ListRecipients(ctx, store)
	choices := make([]string, 0, len(ids))
	formatted := crypto.FormatKeys(ctx, ids)
	for _, id := range ids {
		choices = append(choices, out.Untrusted(formatted[id]).String())
	}

	if len(choices) < 1 {
		return nil, nil
	}

	act, sel := cui.GetSelection(ctx, "Remove recipient -", choices)
	switch act {
	case "default":
		fallthrough
	case "show":
		return []string{ids[sel]}, nil
	default:
		return nil, exit.Error(exit.Aborted, nil, "user aborted")
	}
}

func (s *recipientHandler) recipientsSelectForAdd(ctx context.Context, store string) ([]string, error) {
	crypto := s.Store.Crypto(ctx, store)

	kl, _ := crypto.FindRecipients(ctx)
	choices := make([]string, 0, len(kl))
	formatted := crypto.FormatKeys(ctx, kl)
	for _, key := range kl {
		choices = append(choices, out.Untrusted(formatted[key]).String())
	}

	if len(choices) < 1 {
		return nil, nil
	}

	act, sel := cui.GetSelection(ctx, "Add Recipient -", choices)
	switch act {
	case "default":
		fallthrough
	case "show":
		return []string{kl[sel]}, nil
	default:
		return nil, exit.Error(exit.Aborted, nil, "user aborted")
	}
}

// RecipientsCanonicalize rewrites the .gpg-id of the given store so that every
// recipient ID is in its canonical (full-fingerprint) form and renames the
// corresponding .public-keys/ files to match. This migration does not require
// re-encryption. After running this command, use 'gopass sync' to publish the
// changes to other team members.
func (s *recipientHandler) RecipientsCanonicalize(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)

	store := cmd.String("store")
	if store == "" {
		store = cui.AskForStore(ctx, s.Store)
	}

	out.Printf(ctx, "Canonicalizing recipient IDs for store %q ...", store)

	if err := s.Store.CanonicalizeRecipients(ctx, store); err != nil {
		return exit.Error(exit.Recipients, err, "failed to canonicalize recipients: %s", err)
	}

	out.OKf(ctx, "Done. You may want to run 'gopass sync' to push changes.")

	return nil
}

// RecipientsUpdate re-exports the named recipients' public keys from the
// local keyring into .public-keys/, overwriting stale copies. This is the
// 'gopass recipients update' command (Stage 4 / GH-1430). If no IDs are
// given, the current user's own identity is updated.
func (s *recipientHandler) RecipientsUpdate(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)

	store := cmd.String("store")
	if store == "" {
		store = cui.AskForStore(ctx, s.Store)
	}

	ids := cmd.Args().Slice()

	out.Printf(ctx, "Refreshing public keys in store %q ...", store)

	if err := s.Store.UpdateRecipientKeys(ctx, store, ids); err != nil {
		return exit.Error(exit.Recipients, err, "failed to update recipient keys: %s", err)
	}

	out.OKf(ctx, "Done. You may want to run 'gopass sync' to push the updated keys.")

	return nil
}

// RecipientsMigratePQC transitions a classical age store (X25519 / SSH /
// classical plugins) to post-quantum hybrid (MLKEM768-X25519) age recipients
// and re-encrypts all secrets in the store.
func (s *recipientHandler) RecipientsMigratePQC(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)

	storeName := cmd.String("store")
	if storeName == "" {
		storeName = cui.AskForStore(ctx, s.Store)
	}

	sub, err := s.Store.GetSubStore(storeName)
	if err != nil || sub == nil {
		return exit.Error(exit.NotFound, err, "store %q not found", out.Untrusted(storeName))
	}

	storeLabel := storeName
	if storeLabel == "" {
		storeLabel = "<root>"
	}

	if err := validateMigratePQCStore(ctx, storeName, storeLabel, sub.Crypto()); err != nil {
		return err
	}

	oldRs, err := sub.GetRecipients(ctx, "")
	if err != nil {
		return exit.Error(exit.Recipients, err, "failed to read recipients for store %q: %s", out.Untrusted(storeLabel), err)
	}
	oldIDs := oldRs.IDs()

	extraArgs := cmd.Args().Slice()
	hasPQ, hasClassical := classifyAgeRecipients(oldIDs)
	if hasPQ && !hasClassical && len(extraArgs) == 0 && !cmd.Bool("generate") {
		out.OKf(ctx, "Store %q already uses post-quantum age recipients.", out.Untrusted(storeLabel))

		return nil
	}

	targetRecps, err := buildMigratePQCTargets(ctx, sub.Crypto(), oldIDs, extraArgs, cmd.Bool("generate"), cmd.Bool("force"))
	if err != nil {
		return err
	}
	if len(targetRecps) == 0 {
		return exit.Error(exit.Recipients, nil, "no post-quantum recipients selected for store %q", out.Untrusted(storeLabel))
	}

	printPQCMigrationPlan(ctx, storeLabel, oldIDs, targetRecps, sub.RecipientsTree(ctx))

	if !termio.AskForConfirmation(ctx, fmt.Sprintf("Replace classical recipients in store %q with post-quantum age recipients and re-encrypt all secrets?", out.Untrusted(storeLabel))) {
		return exit.Error(exit.Aborted, nil, "post-quantum migration aborted by user")
	}

	if err := s.Store.MigrateAgeToPQC(ctx, storeName, targetRecps); err != nil {
		return exit.Error(exit.Recipients, err, "failed to migrate store %q to post-quantum age recipients: %s", out.Untrusted(storeLabel), err)
	}

	out.OKf(ctx, "Migrated store %q to post-quantum hybrid age recipients and re-encrypted all secrets.", out.Untrusted(storeLabel))
	out.Notice(ctx, "Your previous classical age identity was kept in your keyring so older Git history remains decryptable.")
	out.Notice(ctx, "Run 'gopass sync' if autopush is disabled, and re-pair any mobile devices with 'gopass pair'.")

	return nil
}

func validateMigratePQCStore(ctx context.Context, storeName, storeLabel string, crypto backend.Crypto) error {
	if config.UserOrStoreBool(config.WithMount(ctx, storeName), "core.readonly") {
		return exit.Error(exit.Recipients, nil, "store %q is read-only (core.readonly is enabled); refusing to migrate recipients", out.Untrusted(storeLabel))
	}
	if crypto == nil || crypto.Name() != "age" {
		cryptoName := "<none>"
		if crypto != nil {
			cryptoName = crypto.Name()
		}

		return exit.Error(exit.Unsupported, nil, "post-quantum migration is only supported for age stores (store %q uses %q)", out.Untrusted(storeLabel), out.Untrusted(cryptoName))
	}

	return nil
}

func buildMigratePQCTargets(ctx context.Context, crypto backend.Crypto, oldIDs, extraArgs []string, forceGenerate, forceNoLocal bool) ([]string, error) {
	targetSet := make(map[string]struct{}, len(extraArgs)+len(oldIDs)+1)
	targetRecps := make([]string, 0, len(extraArgs)+len(oldIDs)+1)
	addTarget := func(r string) {
		if _, dup := targetSet[r]; dup {
			return
		}
		targetSet[r] = struct{}{}
		targetRecps = append(targetRecps, r)
	}

	for _, id := range oldIDs {
		if pair.IsPostQuantumAgeRecipient(id) {
			addTarget(id)
		}
	}

	for _, raw := range extraArgs {
		if !pair.IsPostQuantumAgeRecipient(raw) {
			return nil, exit.Error(exit.Usage, nil, "recipient %q is not a post-quantum age recipient (expected age1pq1... or age1tagpq1...)", out.Untrusted(raw))
		}
		found, findErr := crypto.FindRecipients(ctx, raw)
		if findErr != nil || len(found) == 0 {
			return nil, exit.Error(exit.Recipients, findErr, "invalid post-quantum age recipient %q", out.Untrusted(raw))
		}
		addTarget(found[0])
	}

	ownPQ, err := resolveLocalPQIdentity(ctx, crypto, targetSet, forceGenerate, forceNoLocal)
	if err != nil {
		return nil, err
	}
	if ownPQ != "" {
		addTarget(ownPQ)
	}

	return targetRecps, nil
}

func resolveLocalPQIdentity(ctx context.Context, crypto backend.Crypto, targetSet map[string]struct{}, forceGenerate, forceNoLocal bool) (string, error) {
	localIDs, err := crypto.ListIdentities(ctx)
	if err != nil {
		return "", exit.Error(exit.Recipients, err, "failed to list local age identities: %s", err)
	}

	var firstLocalPQ string
	if !forceGenerate {
		for _, id := range localIDs {
			if !pair.IsPostQuantumAgeRecipient(id) {
				continue
			}
			if _, inTargets := targetSet[id]; inTargets {
				return id, nil
			}
			if firstLocalPQ == "" {
				firstLocalPQ = id
			}
		}
		if firstLocalPQ != "" {
			return firstLocalPQ, nil
		}
	}

	if forceNoLocal {
		return "", nil
	}

	out.Noticef(ctx, "Generating a new post-quantum hybrid (MLKEM768-X25519) age identity (your existing identity will be kept in your keyring so old revisions stay decryptable)...")
	genRec, genErr := crypto.GenerateIdentity(ctx, "", "", ctxutil.GetAgePassphrase(ctx))
	if genErr != nil {
		return "", exit.Error(exit.Recipients, genErr, "failed to generate post-quantum age identity: %s", genErr)
	}
	out.OKf(ctx, "Created post-quantum age identity: %s", out.Untrusted(pair.FormatAgeRecipientShort(genRec)))

	return genRec, nil
}

func printPQCMigrationPlan(ctx context.Context, storeLabel string, oldIDs, targetRecps []string, recpTree map[string][]string) {
	var removedClassical []string
	for _, id := range oldIDs {
		if !pair.IsPostQuantumAgeRecipient(id) {
			removedClassical = append(removedClassical, id)
		}
	}

	out.Printf(ctx, "Post-quantum age migration plan for store %q:", out.Untrusted(storeLabel))
	for _, id := range removedClassical {
		out.Printf(ctx, "  - %s (classical)", out.Untrusted(pair.FormatAgeRecipientShort(id)))
	}
	for _, id := range targetRecps {
		out.Printf(ctx, "  + %s (post-quantum hybrid)", out.Untrusted(pair.FormatAgeRecipientShort(id)))
	}

	if len(removedClassical) > 1 {
		out.Warningf(ctx, "Removing %d classical recipients. Any teammates or paired mobile devices must provide an age1pq1... key (or be re-paired with 'gopass pair') to decrypt updated secrets.", len(removedClassical))
	}

	for dir, dirRecps := range recpTree {
		if dir == "" {
			continue
		}
		if _, dirClassical := classifyAgeRecipients(dirRecps); dirClassical {
			out.Warningf(ctx, "Subdirectory %q has its own .age-recipients file containing classical recipients; it will not be modified automatically.", out.Untrusted(dir))
		}
	}
}
