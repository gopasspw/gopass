package passkey

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/gopass/apimock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testClientDataHash(label string) []byte {
	sum := sha256.Sum256([]byte(label))

	return sum[:]
}

// verifyAssertionWithHash checks an assertion produced with an externally
// supplied 32-byte clientDataHash against the SubjectPublicKeyInfo public key.
func verifyAssertionWithHash(tb testing.TB, spki, clientDataHash []byte, rsp *AuthenticationResponse) bool {
	tb.Helper()

	pub, err := x509.ParsePKIXPublicKey(spki)
	require.NoError(tb, err)

	signed := make([]byte, 0, len(rsp.Response.AuthenticatorData)+len(clientDataHash))
	signed = append(signed, rsp.Response.AuthenticatorData...)
	signed = append(signed, clientDataHash...)

	return verify(tb, pub, signed, rsp.Response.Signature)
}

func hashCreationOptions(user string) *CreationOptions {
	return &CreationOptions{
		RP:   RelyingParty{Name: "Example Inc."},
		User: User{ID: []byte("handle-" + user), Name: user, DisplayName: "The " + user},
		PubKeyCredParams: []CredentialParameter{
			{Type: "public-key", Alg: Algorithm(-36)}, // not supported
			{Type: "public-key", Alg: ES256},
			{Type: "public-key", Alg: RS256},
		},
	}
}

func TestCreateAndAssertWithClientDataHash(t *testing.T) {
	t.Parallel()

	for _, alg := range SupportedAlgorithms() {
		t.Run(alg.String(), func(t *testing.T) {
			t.Parallel()

			ctx := testContext(t)
			a, rec := newAuthenticator(ctx)

			opts := hashCreationOptions("alice")
			opts.PubKeyCredParams = []CredentialParameter{{Type: "public-key", Alg: alg}}
			opts.Extensions = map[string]json.RawMessage{"credProps": json.RawMessage("true"), "unknown": json.RawMessage("{}")}

			regHash := testClientDataHash("ios-register-" + alg.String())

			reg, entry, err := a.CreateWithClientDataHash(ctx, "example.com", regHash, opts)
			require.NoError(t, err)
			assert.Equal(t, "passkeys/example.com/alice", entry.Name)
			assert.Equal(t, []Operation{OperationRegister}, rec.operations())
			assert.Equal(t, ConsentRequest{
				Operation:       OperationRegister,
				RPID:            "example.com",
				RPName:          "Example Inc.",
				UserName:        "alice",
				UserDisplayName: "The alice",
				Destination:     "passkeys/example.com/alice",
			}, rec.requests[0])

			assert.Equal(t, "public-key", reg.Type)
			assert.Equal(t, "platform", reg.AuthenticatorAttachment)
			assert.Equal(t, reg.RawID.String(), reg.ID)
			assert.Len(t, reg.RawID, 32)
			assert.Nil(t, reg.Response.ClientDataJSON)
			assert.Equal(t, []string{"internal"}, reg.Response.Transports)
			assert.Equal(t, alg, reg.Response.PublicKeyAlgorithm)
			assert.Equal(t, map[string]any{"credProps": map[string]any{"rk": true}}, reg.ClientExtensionResults)

			decoded, rest := cborDecode(t, reg.Response.AttestationObject)
			require.Empty(t, rest)

			obj, ok := decoded.(map[any]any)
			require.True(t, ok)
			assert.Equal(t, "none", obj["fmt"])
			assert.Empty(t, obj["attStmt"])
			assert.Equal(t, []byte(reg.Response.AuthenticatorData), obj["authData"])

			ad := parseAuthData(t, reg.Response.AuthenticatorData)
			rpIDHash := sha256.Sum256([]byte("example.com"))
			assert.Equal(t, rpIDHash[:], ad.rpIDHash)
			assert.Equal(t, FlagUserPresent|FlagUserVerified|FlagBackupEligible|FlagBackupState|FlagAttestedCredentialData, ad.flags)
			assert.Equal(t, []byte(reg.RawID), ad.credentialID)
			assert.Equal(t, AAGUID[:], ad.aaguid)
			assert.Zero(t, ad.signCount)

			wantCOSE, err := coseKey(entry.Credential.Key)
			require.NoError(t, err)
			assert.Equal(t, wantCOSE, ad.coseKey)

			// Serialized JSON cleanly omits clientDataJSON when created via hash.
			buf, err := json.Marshal(reg)
			require.NoError(t, err)

			var asJSON map[string]any
			require.NoError(t, json.Unmarshal(buf, &asJSON))
			respMap, ok := asJSON["response"].(map[string]any)
			require.True(t, ok)
			assert.NotContains(t, respMap, "clientDataJSON")
			assert.Contains(t, respMap, "attestationObject")
			assert.Contains(t, respMap, "authenticatorData")
			assert.Contains(t, respMap, "publicKey")

			// Assert with AssertWithClientDataHash using nil Challenge & nil RPID.
			authHash := testClientDataHash("ios-assert-" + alg.String())
			auth, used, err := a.AssertWithClientDataHash(ctx, "example.com", authHash, &RequestOptions{}, nil)
			require.NoError(t, err)
			assert.Equal(t, entry.Name, used.Name)
			assert.Equal(t, []Operation{OperationRegister, OperationAuthenticate}, rec.operations())
			assert.Equal(t, ConsentRequest{
				Operation:       OperationAuthenticate,
				RPID:            "example.com",
				UserName:        "alice",
				UserDisplayName: "The alice",
				Entry:           "passkeys/example.com/alice",
			}, rec.requests[1])

			assert.Equal(t, reg.ID, auth.ID)
			assert.Equal(t, reg.RawID, auth.RawID)
			assert.Equal(t, "public-key", auth.Type)
			assert.Equal(t, "platform", auth.AuthenticatorAttachment)
			assert.Equal(t, Base64URL("handle-alice"), auth.Response.UserHandle)
			assert.Nil(t, auth.Response.ClientDataJSON)
			assert.Empty(t, auth.ClientExtensionResults)

			ad = parseAuthData(t, auth.Response.AuthenticatorData)
			assert.Equal(t, rpIDHash[:], ad.rpIDHash)
			assert.Equal(t, FlagUserPresent|FlagUserVerified|FlagBackupEligible|FlagBackupState, ad.flags)
			assert.Zero(t, ad.signCount)

			assert.True(t, verifyAssertionWithHash(t, reg.Response.PublicKey, authHash, auth))
			tampered := append([]byte(nil), authHash...)
			tampered[0] ^= 0xff
			assert.False(t, verifyAssertionWithHash(t, reg.Response.PublicKey, tampered, auth))

			// Serialized assertion JSON also omits clientDataJSON.
			buf, err = json.Marshal(auth)
			require.NoError(t, err)
			asJSON = nil
			require.NoError(t, json.Unmarshal(buf, &asJSON))
			respMap, ok = asJSON["response"].(map[string]any)
			require.True(t, ok)
			assert.NotContains(t, respMap, "clientDataJSON")
			assert.Contains(t, respMap, "authenticatorData")
			assert.Contains(t, respMap, "signature")
			assert.Contains(t, respMap, "userHandle")

			// AssertWithClientDataHashWith using the pre-selected Entry.
			authHash2 := testClientDataHash("ios-assert-with-" + alg.String())
			auth2, used2, err := a.AssertWithClientDataHashWith(ctx, "example.com", authHash2, &RequestOptions{RPID: ptr("example.com")}, *entry)
			require.NoError(t, err)
			assert.Equal(t, entry.Name, used2.Name)
			assert.Nil(t, auth2.Response.ClientDataJSON)
			assert.True(t, verifyAssertionWithHash(t, reg.Response.PublicKey, authHash2, auth2))
			assert.False(t, verifyAssertionWithHash(t, reg.Response.PublicKey, authHash, auth2))
		})
	}
}

func TestAssertWithClientDataHashSpecVectors(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name          string
		vec           specVector
		backup        bool
		verified      bool
		deterministic bool
	}{
		{"ES256", specES256, true, false, false},
		{"RS256", specRS256, true, false, true},
		{"EdDSA", specEdDSA, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := testContext(t)
			api := apimock.New()
			cred := vectorCredential(t, tc.vec, tc.backup)
			writeCreds(ctx, t, api, "passkeys/example.org/user", cred)

			rec := &consentRecorder{consent: Consent{Present: true, Verified: tc.verified}}
			a := NewAuthenticator(NewStore(ctx, api), rec.ask)

			clientDataHash := sha256.Sum256(unhex(t, tc.vec.authClientData))
			spki, err := cred.PublicKey()
			require.NoError(t, err)

			// Via AssertWithClientDataHash (store discovery).
			rsp, entry, err := a.AssertWithClientDataHash(ctx, "example.org", clientDataHash[:], &RequestOptions{}, nil)
			require.NoError(t, err)
			assert.Nil(t, rsp.Response.ClientDataJSON)
			assert.Equal(t, unhex(t, tc.vec.authData), []byte(rsp.Response.AuthenticatorData))
			assert.True(t, verifyAssertionWithHash(t, spki, clientDataHash[:], rsp))
			if tc.deterministic {
				assert.Equal(t, unhex(t, tc.vec.signature), []byte(rsp.Response.Signature))
			}

			// Via AssertWithClientDataHashWith (pre-selected Entry).
			rsp2, _, err := a.AssertWithClientDataHashWith(ctx, "example.org", clientDataHash[:], &RequestOptions{}, *entry)
			require.NoError(t, err)
			assert.Nil(t, rsp2.Response.ClientDataJSON)
			assert.Equal(t, unhex(t, tc.vec.authData), []byte(rsp2.Response.AuthenticatorData))
			assert.True(t, verifyAssertionWithHash(t, spki, clientDataHash[:], rsp2))
			if tc.deterministic {
				assert.Equal(t, unhex(t, tc.vec.signature), []byte(rsp2.Response.Signature))
			}
		})
	}
}

func TestClientDataHashSignCounter(t *testing.T) {
	t.Parallel()

	cfg := config.NewInMemory()
	require.NoError(t, cfg.Set("", "passkey.signcount", "true"))
	ctx := cfg.WithConfig(t.Context())

	a, _ := newAuthenticator(ctx)

	reg, entry, err := a.CreateWithClientDataHash(ctx, "example.com", testClientDataHash("reg"), hashCreationOptions("alice"))
	require.NoError(t, err)

	last := parseAuthData(t, reg.Response.AuthenticatorData).signCount
	assert.Equal(t, uint32(1), last)

	for i := range 3 {
		h := testClientDataHash("seq-" + string(rune('a'+i)))
		auth, _, err := a.AssertWithClientDataHash(ctx, "example.com", h, &RequestOptions{}, nil)
		require.NoError(t, err)
		assert.True(t, verifyAssertionWithHash(t, reg.Response.PublicKey, h, auth))

		count := parseAuthData(t, auth.Response.AuthenticatorData).signCount
		assert.Greater(t, count, last)
		last = count

		creds := readCreds(ctx, t, a.store.store, entry.Name)
		require.Len(t, creds, 1)
		assert.Equal(t, count, creds[0].SignCount)
	}

	// AssertWithClientDataHashWith also advances the stored counter.
	hWith := testClientDataHash("with-entry")
	authWith, usedWith, err := a.AssertWithClientDataHashWith(ctx, "example.com", hWith, &RequestOptions{}, *entry)
	require.NoError(t, err)
	assert.True(t, verifyAssertionWithHash(t, reg.Response.PublicKey, hWith, authWith))
	countWith := parseAuthData(t, authWith.Response.AuthenticatorData).signCount
	assert.Equal(t, last+1, countWith)
	assert.Equal(t, countWith, usedWith.Credential.SignCount)
	assert.Equal(t, countWith, readCreds(ctx, t, a.store.store, entry.Name)[0].SignCount)
	last = countWith

	// Overlapping ceremonies never hand out the same signCount.
	var counts []uint32
	nested := NewAuthenticator(a.store, func(ctx context.Context, _ ConsentRequest) (Consent, error) {
		h := testClientDataHash("nested-inner")
		auth, _, err := a.AssertWithClientDataHash(ctx, "example.com", h, &RequestOptions{}, nil)
		require.NoError(t, err)
		counts = append(counts, parseAuthData(t, auth.Response.AuthenticatorData).signCount)

		return Consent{Present: true}, nil
	})

	hOuter := testClientDataHash("nested-outer")
	auth, _, err := nested.AssertWithClientDataHash(ctx, "example.com", hOuter, &RequestOptions{}, nil)
	require.NoError(t, err)
	assert.True(t, verifyAssertionWithHash(t, reg.Response.PublicKey, hOuter, auth))
	counts = append(counts, parseAuthData(t, auth.Response.AuthenticatorData).signCount)
	assert.Equal(t, []uint32{last + 1, last + 2}, counts)

	// Read-only store refuses to release an assertion whose counter cannot be persisted.
	failing := NewAuthenticator(NewStore(ctx, readOnlyStore{a.store.store}), a.consent)
	_, _, err = failing.AssertWithClientDataHash(ctx, "example.com", testClientDataHash("ro"), &RequestOptions{}, nil)
	require.ErrorIs(t, err, errReadOnly)
	assert.Equal(t, UnknownError, NameOf(err))
}

func TestClientDataHashUnsyncedStore(t *testing.T) {
	t.Parallel()

	cfg := config.NewInMemory()
	require.NoError(t, cfg.Set("", "passkey.signcount", "true"))
	ctx := cfg.WithConfig(t.Context())

	api := apimock.New()
	rec := &consentRecorder{consent: Consent{Present: true}}
	a := NewAuthenticator(NewStore(ctx, unsyncedStore{api}), rec.ask)

	reg, entry, err := a.CreateWithClientDataHash(ctx, "example.com", testClientDataHash("unsynced-reg"), hashCreationOptions("alice"))
	require.NoError(t, err)
	require.ErrorIs(t, entry.Warning, ErrNotSynced)
	require.ErrorIs(t, entry.Warning, errPush)

	h := testClientDataHash("unsynced-auth")
	auth, used, err := a.AssertWithClientDataHash(ctx, "example.com", h, &RequestOptions{}, nil)
	require.NoError(t, err)
	require.ErrorIs(t, used.Warning, ErrNotSynced)
	assert.True(t, verifyAssertionWithHash(t, reg.Response.PublicKey, h, auth))
	assert.Equal(t, uint32(2), parseAuthData(t, auth.Response.AuthenticatorData).signCount)
}

func TestAssertWithClientDataHashConcurrentSignCounter(t *testing.T) {
	t.Parallel()

	cfg := config.NewInMemory()
	require.NoError(t, cfg.Set("", "passkey.signcount", "true"))
	ctx := cfg.WithConfig(t.Context())

	a, _ := newAuthenticator(ctx)

	reg, entry, err := a.CreateWithClientDataHash(ctx, "example.com", testClientDataHash("concurrent-reg"), hashCreationOptions("alice"))
	require.NoError(t, err)

	const workers = 16
	type result struct {
		hash []byte
		rsp  *AuthenticationResponse
	}
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		results = make([]result, 0, workers)
		errs    = make([]error, 0)
	)

	wg.Add(workers)
	for i := range workers {
		go func(idx int) {
			defer wg.Done()

			h := testClientDataHash("concurrent-" + string(rune('A'+idx)))
			auth, _, err := a.AssertWithClientDataHash(ctx, "example.com", h, &RequestOptions{}, nil)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)

				return
			}
			results = append(results, result{hash: h, rsp: auth})
		}(i)
	}
	wg.Wait()

	require.Empty(t, errs)
	require.Len(t, results, workers)

	counts := make(map[uint32]bool, workers)
	for _, r := range results {
		assert.True(t, verifyAssertionWithHash(t, reg.Response.PublicKey, r.hash, r.rsp))
		counts[parseAuthData(t, r.rsp.Response.AuthenticatorData).signCount] = true
	}

	assert.Len(t, counts, workers, "every concurrent assertion must receive a unique signCount")
	for expected := uint32(2); expected <= uint32(1+workers); expected++ {
		assert.True(t, counts[expected], "missing signCount %d", expected)
	}

	stored := readCreds(ctx, t, a.store.store, entry.Name)
	require.Len(t, stored, 1)
	assert.Equal(t, uint32(1+workers), stored[0].SignCount)
}

func TestCreateWithClientDataHashExcludeCredentials(t *testing.T) {
	t.Parallel()

	ctx := testContext(t)
	a, rec := newAuthenticator(ctx)

	reg, _, err := a.CreateWithClientDataHash(ctx, "example.com", testClientDataHash("first"), hashCreationOptions("alice"))
	require.NoError(t, err)

	opts := hashCreationOptions("alice")
	opts.AuthenticatorSelection = &AuthenticatorSelection{UserVerification: "required"}
	opts.ExcludeCredentials = []CredentialDescriptor{
		{Type: "public-key", ID: []byte("unknown credential")},
		{Type: "public-key", ID: reg.RawID},
	}

	// Disclosure requires UP only (VerificationRequired == false) even when
	// registration requests UV required.
	rec.requests = nil
	rec.consent = Consent{Present: true, Verified: false}
	_, _, err = a.CreateWithClientDataHash(ctx, "example.com", testClientDataHash("dup"), opts)
	require.Error(t, err)
	assert.Equal(t, InvalidStateError, NameOf(err))
	require.Equal(t, []Operation{OperationDisclose}, rec.operations())
	assert.Equal(t, "passkeys/example.com/alice", rec.requests[0].Entry)
	assert.Equal(t, "alice", rec.requests[0].UserName)
	assert.False(t, rec.requests[0].VerificationRequired)

	// Declining disclosure must return NotAllowedError (never leak existence).
	rec.requests = nil
	rec.consent = Consent{}
	_, _, err = a.CreateWithClientDataHash(ctx, "example.com", testClientDataHash("dup-declined"), opts)
	require.ErrorIs(t, err, ErrDeclined)
	assert.Equal(t, NotAllowedError, NameOf(err))
	assert.Equal(t, []Operation{OperationDisclose}, rec.operations())

	// Unknown types and unknown IDs are ignored.
	rec.requests = nil
	rec.consent = Consent{Present: true, Verified: true}
	opts.ExcludeCredentials = []CredentialDescriptor{
		{Type: "unknown", ID: reg.RawID},
		{Type: "public-key", ID: []byte("unknown credential")},
	}
	opts.User.ID = []byte("handle-bob")
	opts.User.Name = "bob"
	_, _, err = a.CreateWithClientDataHash(ctx, "example.com", testClientDataHash("bob"), opts)
	require.NoError(t, err)
	assert.Equal(t, []Operation{OperationRegister}, rec.operations())
}

func TestAssertWithClientDataHashSelectionAndAllowCredentials(t *testing.T) {
	t.Parallel()

	ctx := testContext(t)
	api := apimock.New()
	cs := &countingStore{SecretStore: api}
	rec := &consentRecorder{consent: Consent{Present: true, Verified: true}}
	st := NewStore(ctx, cs)
	a := NewAuthenticator(st, rec.ask)

	// No credentials yet.
	_, _, err := a.AssertWithClientDataHash(ctx, "example.com", testClientDataHash("empty"), &RequestOptions{}, nil)
	require.ErrorIs(t, err, ErrNoCredentials)
	assert.Equal(t, NotAllowedError, NameOf(err))
	assert.True(t, IsFallback(err))

	alice, _, err := a.CreateWithClientDataHash(ctx, "example.com", testClientDataHash("alice"), hashCreationOptions("alice"))
	require.NoError(t, err)
	bob, _, err := a.CreateWithClientDataHash(ctx, "example.com", testClientDataHash("bob"), hashCreationOptions("bob"))
	require.NoError(t, err)

	// Multiple credentials with nil credentialID requires explicit selection without asking consent.
	rec.requests = nil
	_, _, err = a.AssertWithClientDataHash(ctx, "example.com", testClientDataHash("ambig"), &RequestOptions{}, nil)
	require.ErrorIs(t, err, ErrSelectionRequired)
	assert.Equal(t, NotAllowedError, NameOf(err))
	assert.False(t, IsFallback(err))
	assert.Empty(t, rec.requests)

	// Selecting bob explicitly works.
	hBob := testClientDataHash("pick-bob")
	auth, used, err := a.AssertWithClientDataHash(ctx, "example.com", hBob, &RequestOptions{}, bob.RawID)
	require.NoError(t, err)
	assert.Equal(t, bob.ID, auth.ID)
	assert.Equal(t, "passkeys/example.com/bob", used.Name)
	assert.True(t, verifyAssertionWithHash(t, bob.Response.PublicKey, hBob, auth))
	assert.False(t, verifyAssertionWithHash(t, alice.Response.PublicKey, hBob, auth))

	// Unknown credentialID fails with ErrNoCredentials.
	_, _, err = a.AssertWithClientDataHash(ctx, "example.com", hBob, &RequestOptions{}, []byte("unknown"))
	require.ErrorIs(t, err, ErrNoCredentials)
	assert.Equal(t, NotAllowedError, NameOf(err))

	// AllowCredentials filters candidates.
	opts := &RequestOptions{
		AllowCredentials: []CredentialDescriptor{
			{Type: "public-key", ID: []byte("other")},
			{Type: "public-key", ID: alice.RawID},
		},
	}
	hAlice := testClientDataHash("allow-alice")
	auth, _, err = a.AssertWithClientDataHash(ctx, "example.com", hAlice, opts, nil)
	require.NoError(t, err)
	assert.Equal(t, alice.ID, auth.ID)
	assert.True(t, verifyAssertionWithHash(t, alice.Response.PublicKey, hAlice, auth))

	_, _, err = a.AssertWithClientDataHash(ctx, "example.com", hAlice, opts, bob.RawID)
	require.ErrorIs(t, err, ErrNoCredentials)

	// Pre-selected entry outside passkeys/ folder performs zero store reads on AssertWithClientDataHashWith.
	cred := newCred(t, "example.com", "carol", "handle-carol")
	writeCreds(ctx, t, api, "websites/carol", cred)
	loaded, err := st.Load(ctx, "websites/carol")
	require.NoError(t, err)
	require.Len(t, loaded, 1)
	cs.take()

	// Disallowed by AllowCredentials.
	rec.requests = nil
	_, _, err = a.AssertWithClientDataHashWith(ctx, "example.com", hAlice, opts, loaded[0])
	require.ErrorIs(t, err, ErrNoCredentials)
	assert.Equal(t, NotAllowedError, NameOf(err))
	assert.Empty(t, rec.requests)
	assert.Empty(t, cs.take())

	// Allowed by AllowCredentials.
	opts.AllowCredentials = append(opts.AllowCredentials, CredentialDescriptor{Type: "public-key", ID: cred.ID})
	hCarol := testClientDataHash("carol")
	auth, used, err = a.AssertWithClientDataHashWith(ctx, "example.com", hCarol, opts, loaded[0])
	require.NoError(t, err)
	assert.Equal(t, "websites/carol", used.Name)
	assert.Empty(t, cs.take(), "AssertWithClientDataHashWith must not re-read the store for non-counting credentials")
	spki, err := cred.PublicKey()
	require.NoError(t, err)
	assert.True(t, verifyAssertionWithHash(t, spki, hCarol, auth))
}

func TestClientDataHashConsentUVAndCancellation(t *testing.T) {
	t.Parallel()

	t.Run("declined and UV enforcement", func(t *testing.T) {
		t.Parallel()

		ctx := testContext(t)
		a, rec := newAuthenticator(ctx)

		// Declined registration.
		rec.consent = Consent{}
		_, _, err := a.CreateWithClientDataHash(ctx, "example.com", testClientDataHash("declined"), hashCreationOptions("alice"))
		require.ErrorIs(t, err, ErrDeclined)
		assert.Equal(t, NotAllowedError, NameOf(err))
		assert.False(t, IsFallback(err))

		// Verified without Present is not consent.
		rec.consent = Consent{Verified: true}
		_, _, err = a.CreateWithClientDataHash(ctx, "example.com", testClientDataHash("no-up"), hashCreationOptions("alice"))
		require.ErrorIs(t, err, ErrDeclined)
		assert.Equal(t, NotAllowedError, NameOf(err))

		// UV required on create when consent is not verified.
		rec.consent = Consent{Present: true, Verified: false}
		opts := hashCreationOptions("alice")
		opts.AuthenticatorSelection = &AuthenticatorSelection{UserVerification: "required"}
		_, _, err = a.CreateWithClientDataHash(ctx, "example.com", testClientDataHash("uv-create"), opts)
		require.ErrorIs(t, err, ErrUnsuitable)
		assert.Equal(t, NotAllowedError, NameOf(err))
		assert.True(t, IsFallback(err))
		assert.True(t, rec.requests[len(rec.requests)-1].VerificationRequired)

		// Succeeds with preferred UV and sets UP without UV.
		opts.AuthenticatorSelection.UserVerification = "preferred"
		reg, _, err := a.CreateWithClientDataHash(ctx, "example.com", testClientDataHash("pref"), opts)
		require.NoError(t, err)
		assert.Equal(t, FlagUserPresent|FlagBackupEligible|FlagBackupState|FlagAttestedCredentialData, parseAuthData(t, reg.Response.AuthenticatorData).flags)

		// UV required on assert fails when consent is not verified.
		_, _, err = a.AssertWithClientDataHash(ctx, "example.com", testClientDataHash("uv-assert"), &RequestOptions{UserVerification: "required"}, nil)
		require.ErrorIs(t, err, ErrUnsuitable)
		assert.Equal(t, NotAllowedError, NameOf(err))
		assert.True(t, IsFallback(err))

		// Declined assertion.
		rec.consent = Consent{}
		_, _, err = a.AssertWithClientDataHash(ctx, "example.com", testClientDataHash("declined-assert"), &RequestOptions{}, nil)
		require.ErrorIs(t, err, ErrDeclined)
		assert.Equal(t, NotAllowedError, NameOf(err))

		// Nil consent func fails closed.
		_, _, err = NewAuthenticator(a.store, nil).AssertWithClientDataHash(ctx, "example.com", testClientDataHash("nil-consent"), &RequestOptions{}, nil)
		require.ErrorIs(t, err, ErrDeclined)
		assert.Equal(t, NotAllowedError, NameOf(err))
	})

	t.Run("ConsentByConfirmation rejects UV before asking", func(t *testing.T) {
		t.Parallel()

		ctx := testContext(t)
		asked := 0
		a := NewAuthenticator(NewStore(ctx, apimock.New()), ConsentByConfirmation(func(context.Context, ConsentRequest) (bool, error) {
			asked++

			return true, nil
		}))

		_, _, err := a.CreateWithClientDataHash(ctx, "example.com", testClientDataHash("ok"), hashCreationOptions("alice"))
		require.NoError(t, err)
		assert.Equal(t, 1, asked)

		_, _, err = a.AssertWithClientDataHash(ctx, "example.com", testClientDataHash("uv"), &RequestOptions{UserVerification: "required"}, nil)
		require.ErrorIs(t, err, ErrUnsuitable)
		assert.Equal(t, NotAllowedError, NameOf(err))
		assert.Equal(t, 1, asked)
	})

	t.Run("cancellation before, during, and while storing", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(testContext(t))
		a, rec := newAuthenticator(ctx)

		_, _, err := a.CreateWithClientDataHash(ctx, "example.com", testClientDataHash("alice"), hashCreationOptions("alice"))
		require.NoError(t, err)

		confirmLate := NewAuthenticator(a.store, func(context.Context, ConsentRequest) (Consent, error) {
			cancel()

			return Consent{Present: true, Verified: true}, nil
		})

		rsp, _, err := confirmLate.AssertWithClientDataHash(ctx, "example.com", testClientDataHash("late-auth"), &RequestOptions{}, nil)
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, NotAllowedError, NameOf(err))
		assert.Nil(t, rsp)

		reg, _, err := confirmLate.CreateWithClientDataHash(ctx, "example.com", testClientDataHash("late-reg"), hashCreationOptions("bob"))
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, NotAllowedError, NameOf(err))
		assert.Nil(t, reg)

		// Already cancelled: nobody is asked.
		rec.requests = nil
		_, _, err = a.AssertWithClientDataHash(ctx, "example.com", testClientDataHash("pre-cancel"), &RequestOptions{}, nil)
		require.ErrorIs(t, err, context.Canceled)
		_, _, err = a.CreateWithClientDataHash(ctx, "example.com", testClientDataHash("pre-cancel-reg"), hashCreationOptions("carol"))
		require.ErrorIs(t, err, context.Canceled)
		assert.Empty(t, rec.requests)

		// Cancelled while storing.
		ctx2, cancel2 := context.WithCancel(testContext(t))
		api2 := apimock.New()
		a2 := NewAuthenticator(NewStore(ctx2, cancellingStore{api2, cancel2}), func(context.Context, ConsentRequest) (Consent, error) {
			return Consent{Present: true}, nil
		})
		reg, entry, err := a2.CreateWithClientDataHash(ctx2, "example.com", testClientDataHash("storing"), hashCreationOptions("alice"))
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, NotAllowedError, NameOf(err))
		assert.Nil(t, reg)
		assert.Nil(t, entry)
	})

	t.Run("inputs fixed before consent", func(t *testing.T) {
		t.Parallel()

		ctx := testContext(t)
		creation := hashCreationOptions("alice")
		origHash := testClientDataHash("original-assert-hash")
		mutableHash := append([]byte(nil), origHash...)

		a := NewAuthenticator(NewStore(ctx, apimock.New()), func(_ context.Context, req ConsentRequest) (Consent, error) {
			if req.Operation == OperationRegister {
				creation.User.Name = "mallory"
				creation.User.DisplayName = "Mallory"
				creation.User.ID[0] ^= 0xff
				creation.Extensions = map[string]json.RawMessage{"credProps": json.RawMessage("true")}
			} else {
				mutableHash[0] ^= 0xff
			}

			return Consent{Present: true, Verified: true}, nil
		})

		reg, entry, err := a.CreateWithClientDataHash(ctx, "example.com", testClientDataHash("reg"), creation)
		require.NoError(t, err)
		assert.Equal(t, "alice", entry.Credential.UserName)
		assert.Equal(t, "The alice", entry.Credential.UserDisplayName)
		assert.Equal(t, []byte("handle-alice"), entry.Credential.UserHandle)
		assert.Empty(t, reg.ClientExtensionResults)

		auth, _, err := a.AssertWithClientDataHash(ctx, "example.com", mutableHash, &RequestOptions{}, nil)
		require.NoError(t, err)
		assert.True(t, verifyAssertionWithHash(t, reg.Response.PublicKey, origHash, auth), "signature must cover the hash as passed before consent")
		assert.False(t, verifyAssertionWithHash(t, reg.Response.PublicKey, mutableHash, auth))
	})
}

func TestClientDataHashAdversarialRejection(t *testing.T) {
	t.Parallel()

	ctx := testContext(t)
	a, rec := newAuthenticator(ctx)

	_, validEntry, err := a.CreateWithClientDataHash(ctx, "example.com", testClientDataHash("seed"), hashCreationOptions("alice"))
	require.NoError(t, err)
	rec.requests = nil

	t.Run("invalid clientDataHash lengths", func(t *testing.T) {
		t.Parallel()

		localCtx := testContext(t)
		la, lrec := newAuthenticator(localCtx)
		_, entry, err := la.CreateWithClientDataHash(localCtx, "example.com", testClientDataHash("seed"), hashCreationOptions("alice"))
		require.NoError(t, err)
		lrec.requests = nil

		for name, badHash := range map[string][]byte{
			"nil":      nil,
			"empty":    {},
			"1 byte":   {0x01},
			"31 bytes": make([]byte, sha256.Size-1),
			"33 bytes": make([]byte, sha256.Size+1),
			"64 bytes": make([]byte, 64),
		} {
			_, _, err := la.CreateWithClientDataHash(localCtx, "example.com", badHash, hashCreationOptions("bob"))
			require.Error(t, err, name)
			assert.Equal(t, TypeError, NameOf(err), name)

			_, _, err = la.AssertWithClientDataHash(localCtx, "example.com", badHash, &RequestOptions{}, nil)
			require.Error(t, err, name)
			assert.Equal(t, TypeError, NameOf(err), name)

			_, _, err = la.AssertWithClientDataHashWith(localCtx, "example.com", badHash, &RequestOptions{}, *entry)
			require.Error(t, err, name)
			assert.Equal(t, TypeError, NameOf(err), name)
		}

		assert.Empty(t, lrec.requests)
	})

	t.Run("invalid and adversarial rpID values", func(t *testing.T) {
		t.Parallel()

		localCtx := testContext(t)
		la, lrec := newAuthenticator(localCtx)
		_, entry, err := la.CreateWithClientDataHash(localCtx, "example.com", testClientDataHash("seed"), hashCreationOptions("alice"))
		require.NoError(t, err)
		lrec.requests = nil

		validHash := testClientDataHash("valid")

		badRPIDs := []string{
			"",
			"EXAMPLE.com",
			"Example.Com",
			"bücher.example",
			"com",
			"org",
			"co.uk",
			"uk",
			"github.io",
			"co.ck",
			"ck",
			"192.0.2.1",
			"127.0.0.1",
			"::1",
			"[2001:db8::1]",
			"127.1",
			"0x7f.1",
			"2130706433",
			"../example.com",
			"../../etc/passwd",
			"example.com/path",
			`example.com\path`,
			".",
			"..",
			".git",
			".example.com",
			"example.com.",
			"example..com",
			"-example.com",
			"-rf",
			" example.com",
			"example.com ",
			"exa mple.com",
			"example.com\n",
			"example.com\r\n",
			"exa\tmple.com",
			"exa\x00mple.com",
			"exa\u202emple.com",
			"https://example.com",
			"example.com:443",
			"example.com?x=1",
			"example.com#frag",
			"user@example.com",
			"example.com*",
			strings.Repeat("a", 254),
			strings.Repeat("ü", 4096) + ".example",
		}

		for _, badRP := range badRPIDs {
			_, _, err := la.CreateWithClientDataHash(localCtx, badRP, validHash, hashCreationOptions("bob"))
			require.Error(t, err, "create %q", badRP)
			assert.Equal(t, SecurityError, NameOf(err), "create %q: %s", badRP, err)

			_, _, err = la.AssertWithClientDataHash(localCtx, badRP, validHash, &RequestOptions{}, nil)
			require.Error(t, err, "assert %q", badRP)
			assert.Equal(t, SecurityError, NameOf(err), "assert %q: %s", badRP, err)

			_, _, err = la.AssertWithClientDataHashWith(localCtx, badRP, validHash, &RequestOptions{}, *entry)
			require.Error(t, err, "assertWith %q", badRP)
			assert.Equal(t, SecurityError, NameOf(err), "assertWith %q: %s", badRP, err)
		}

		assert.Empty(t, lrec.requests)
	})

	t.Run("valid edge-case rpID values", func(t *testing.T) {
		t.Parallel()

		for _, goodRP := range []string{
			"example.com",
			"login.example.com",
			"example.co.uk",
			"xn--bcher-kva.example",
			"my_app.example.com",
			"r3---sn-4g5e6n7s.example.com",
			"app.corp.internal",
			"www.ck",
			"localhost",
			"dev.localhost",
			"intranet",
		} {
			got, err := validateRPID(goodRP)
			require.NoError(t, err, "%q", goodRP)
			assert.Equal(t, goodRP, got)
		}
	})

	validHash := testClientDataHash("valid-args")

	// Nil options rejected with TypeError.
	_, _, err = a.CreateWithClientDataHash(ctx, "example.com", validHash, nil)
	assert.Equal(t, TypeError, NameOf(err))
	_, _, err = a.AssertWithClientDataHash(ctx, "example.com", validHash, nil, nil)
	assert.Equal(t, TypeError, NameOf(err))
	_, _, err = a.AssertWithClientDataHashWith(ctx, "example.com", validHash, nil, *validEntry)
	assert.Equal(t, TypeError, NameOf(err))

	// Mismatched opts.RP.ID / opts.RPID rejected with SecurityError.
	mismatchCreate := hashCreationOptions("bob")
	mismatchCreate.RP.ID = ptr("other.example")
	_, _, err = a.CreateWithClientDataHash(ctx, "example.com", validHash, mismatchCreate)
	assert.Equal(t, SecurityError, NameOf(err))

	mismatchReq := &RequestOptions{RPID: ptr("other.example")}
	_, _, err = a.AssertWithClientDataHash(ctx, "example.com", validHash, mismatchReq, nil)
	assert.Equal(t, SecurityError, NameOf(err))
	_, _, err = a.AssertWithClientDataHashWith(ctx, "example.com", validHash, mismatchReq, *validEntry)
	assert.Equal(t, SecurityError, NameOf(err))

	// Mismatched Entry.Credential.RPID rejected with NotAllowedError wrapping ErrNoCredentials.
	_, _, err = a.AssertWithClientDataHashWith(ctx, "example.org", validHash, &RequestOptions{}, *validEntry)
	require.ErrorIs(t, err, ErrNoCredentials)
	assert.Equal(t, NotAllowedError, NameOf(err))
	assert.True(t, IsFallback(err))

	// Missing Credential on Entry rejected with TypeError.
	_, _, err = a.AssertWithClientDataHashWith(ctx, "example.com", validHash, &RequestOptions{}, Entry{Name: "empty"})
	assert.Equal(t, TypeError, NameOf(err))

	// Invalid user handles rejected with TypeError.
	noHandle := hashCreationOptions("bob")
	noHandle.User.ID = nil
	_, _, err = a.CreateWithClientDataHash(ctx, "example.com", validHash, noHandle)
	assert.Equal(t, TypeError, NameOf(err))

	longHandle := hashCreationOptions("bob")
	longHandle.User.ID = make([]byte, maxUserHandleLen+1)
	_, _, err = a.CreateWithClientDataHash(ctx, "example.com", validHash, longHandle)
	assert.Equal(t, TypeError, NameOf(err))

	// Unsupported algorithm rejected with NotSupportedError.
	badAlg := hashCreationOptions("bob")
	badAlg.PubKeyCredParams = []CredentialParameter{{Type: "public-key", Alg: -36}}
	_, _, err = a.CreateWithClientDataHash(ctx, "example.com", validHash, badAlg)
	assert.Equal(t, NotSupportedError, NameOf(err))
	assert.True(t, IsFallback(err))

	// Cross-platform attachment rejected with NotAllowedError wrapping ErrUnsuitable.
	roaming := hashCreationOptions("bob")
	roaming.AuthenticatorSelection = &AuthenticatorSelection{AuthenticatorAttachment: "cross-platform"}
	_, _, err = a.CreateWithClientDataHash(ctx, "example.com", validHash, roaming)
	require.ErrorIs(t, err, ErrUnsuitable)
	assert.Equal(t, NotAllowedError, NameOf(err))
	assert.True(t, IsFallback(err))

	assert.Empty(t, rec.requests, "no adversarial input may reach the consent prompt")

	// Matching opts.RP.ID == rpID succeeds cleanly.
	matchCreate := hashCreationOptions("bob")
	matchCreate.RP.ID = ptr("example.com")
	_, bobEntry, err := a.CreateWithClientDataHash(ctx, "example.com", validHash, matchCreate)
	require.NoError(t, err)
	assert.Equal(t, "passkeys/example.com/bob", bobEntry.Name)
}
