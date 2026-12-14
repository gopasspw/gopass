package age

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"

	"filippo.io/age"
	"filippo.io/age/tag"
	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

func testValidSSHPubKey(t *testing.T) string {
	t.Helper()

	pub, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	sshPub, err := ssh.NewPublicKey(pub)
	require.NoError(t, err)

	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))
}

func TestFindRecipients(t *testing.T) {
	ctx := t.Context()
	validSSH := testValidSSHPubKey(t)
	x25519ID, err := age.GenerateX25519Identity()
	require.NoError(t, err)
	validAge := x25519ID.Recipient().String()
	hybridID, err := age.GenerateHybridIdentity()
	require.NoError(t, err)
	validHybrid := hybridID.Recipient().String()

	a := &Age{
		ghCache: &mockGHCache{keys: []string{validSSH}},
	}

	tests := []struct {
		name     string
		search   []string
		expected []string
	}{
		{
			name:     "github key",
			search:   []string{"github:username"},
			expected: []string{validSSH},
		},
		{
			name:     "valid ssh key",
			search:   []string{validSSH},
			expected: []string{validSSH},
		},
		{
			name:     "valid age key",
			search:   []string{validAge},
			expected: []string{validAge},
		},
		{
			name:     "valid hybrid pq key",
			search:   []string{validHybrid},
			expected: []string{validHybrid},
		},
		{
			name:     "malformed age key rejected",
			search:   []string{"age1qxy2z..."},
			expected: []string{},
		},
		{
			name:     "malformed ssh key rejected",
			search:   []string{"ssh-rsa AAAAB3Nza..."},
			expected: []string{},
		},
		{
			name:     "unknown key",
			search:   []string{"unknown:key"},
			expected: []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recipients, err := a.FindRecipients(ctx, tt.search...)
			require.NoError(t, err)
			assert.ElementsMatch(t, tt.expected, recipients)
		})
	}
}

func TestParseRecipients(t *testing.T) {
	ctx := t.Context()
	validSSH := testValidSSHPubKey(t)
	a := &Age{
		ghCache: &mockGHCache{keys: []string{validSSH}},
	}

	hybridID, err := age.GenerateHybridIdentity()
	require.NoError(t, err)

	p256Key, err := ecdh.P256().GenerateKey(rand.Reader)
	require.NoError(t, err)
	uncompressed := p256Key.PublicKey().Bytes()
	compressed := append([]byte{0x02 | (uncompressed[64] & 1)}, uncompressed[1:33]...)
	tagRec, err := tag.NewClassicRecipient(compressed)
	require.NoError(t, err)

	// both age and ssh keys are valid, throw away keys generated for this test case.
	tests := []struct {
		name     string
		input    []string
		expected int
		wantErr  bool
	}{
		{
			name:     "valid age key",
			input:    []string{"age1zf3t7aw2rv39fmcddc469nhtj6lm22kn5kh0gy4fv3a7ds3r29rsr69l89"},
			expected: 1,
		},
		{
			name:     "valid x25519 key with age1pq prefix",
			input:    []string{"age1pqv6rcekrltr2pn59fc2z2lxdjqaaxd3wj676kc24zrr3ezp29mqte5yp2"},
			expected: 1,
		},
		{
			name:     "valid x25519 key with age1tag prefix",
			input:    []string{"age1tagy0nwqamzmsldj9w3swaryquxcwwu3hwc0evuhckv403v77axqcv6rce"},
			expected: 1,
		},
		{
			name:     "valid hybrid pq key",
			input:    []string{hybridID.Recipient().String()},
			expected: 1,
		},
		{
			name:     "valid tag key",
			input:    []string{tagRec.String()},
			expected: 1,
		},
		{
			name:     "valid plugin key",
			input:    []string{"age1yubikey1qt2r3tfk7wvlykudm7ew28dqqm3h8ln9zfsxsq4lcd2w8rh4n4hhz46ur24"},
			expected: 1,
		},
		{
			name:     "valid ssh key",
			input:    []string{"ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQDHnOMnKBLlwDOHWh0EEk8r/VdeLaPe7hOwdS/040YVU04PXG7U0YFoXRe1GP6KtM0SrIOIl2S3QrCc7m1cwZSBBPE3rVprrCShaIG2Wn57nTPv2kb9Qtqlc8nMXBOKITCfLmtuzN39n7E7T0EZGrThocrvcNCsPLdrc8Nd0I+eVidgN215DeWhDB4X0pJmScMRSWOmFgnPEPBpDcHvly9wTT+Iv8V7mvGiVKYBHFBA73lCpLS1+LWa+7GXJkKsLbZtBgOQKj9txmwRMkQCecrBAN3z5skdAQc1XPTc3Nihzw6FnPAe69hmjgVl8YTSdmojxbpaJwLvpkR9/Gv5w9ZH/VYM2lhmhCoXTVTLWDGIbxEG3tjEhB7dfVVEcLRod33X2f1LIzhC5lW+dIwVV9IprJooCAtNnHy06DNpQNE/2YTTjCtUSx+DX+ZLEHaGQ2QXlaARXnUfNgM+ct8VAGRL/UkQnqGDE7NgQ4U6JfsohWfR8QXrEkAvLzctmw2AHc8="},
			expected: 1,
		},
		{
			name:    "malformed age key fails",
			input:   []string{"age1notavalidkey"},
			wantErr: true,
		},
		{
			name:    "malformed ssh key fails",
			input:   []string{"ssh-rsa AAAAB3Nza..."},
			wantErr: true,
		},
		{
			name:    "unknown key fails",
			input:   []string{"unknown:key"},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recipients, err := a.parseRecipients(ctx, tt.input)
			if tt.wantErr {
				require.Error(t, err)

				return
			}
			require.NoError(t, err)
			assert.Len(t, recipients, tt.expected)
		})
	}
}

type mockGHCache struct {
	keys []string
}

func (m *mockGHCache) ListKeys(_ context.Context, _ string) ([]string, error) {
	return m.keys, nil
}

func (m *mockGHCache) Refresh() {}

func (m *mockGHCache) String() string {
	return "mockGHCache"
}

func TestNamesKeySet(t *testing.T) {
	t.Parallel()

	a := &Age{}
	for id, want := range map[string]bool{
		"github:alice":       true,
		"ssh-ed25519 AAAA":   false,
		"age1qqqqqqqqqqqqqq": false,
	} {
		assert.Equal(t, want, backend.NamesKeySet(a, id), "NamesKeySet(%q)", id)
	}
}

func TestConfirmGitHubKeysStripsControlCharacters(t *testing.T) {
	oldOutput, oldInput := termio.Stderr, termio.Stdin
	var output bytes.Buffer
	termio.Stderr = &output
	termio.Stdin = strings.NewReader("y\n")
	t.Cleanup(func() { termio.Stderr, termio.Stdin = oldOutput, oldInput })

	ctx := ctxutil.WithInteractive(t.Context(), true)
	keys := []string{"ssh-ed25519 AAAA1 one\x1b[2K\u202e", "ssh-ed25519 AAAA2\rtwo"}

	assert.True(t, confirmGitHubKeys(ctx, "alice\x1b[1A", keys))
	assert.Contains(t, output.String(), "for alice[1A:\nssh-ed25519 AAAA1 one[2K\nssh-ed25519 AAAA2two\nEncrypt")
}
