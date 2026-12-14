package gpg

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestKeyList(t *testing.T) {
	t.Parallel()

	kl := KeyList{
		genTestKey("John", "johnny", "Doe", "john.doe@example.org"),
		genTestKey("Jane", "jane", "Doe", "jane.doe@example.org", "25FF1614B8F87B52FFFF99B962AF4031C82E0019"),
		genTestKey("Jim", "jimmy", "Doe", "jim.doe@example.org", "25FF1614B8F87B52FFFF99B962AF4031C82E2019", "z", "none"),
	}
	kl[2].SubKeys = map[string]struct{}{
		"0xDEADBEEF": {},
	}

	assert.Equal(t, []string{
		"0x62AF4031C82E0019",
		"0x62AF4031C82E0039",
		"0x62AF4031C82E2019",
	}, kl.Recipients())
	assert.Equal(t, []string{
		"0x62AF4031C82E0019",
		"0x62AF4031C82E0039",
	}, kl.UseableKeys(false).Recipients())
	assert.Equal(t, []string{
		"0x62AF4031C82E2019",
	}, kl.UnusableKeys(false).Recipients())

	// search by email
	k, err := kl.FindKey("jim.doe@example.org")
	require.NoError(t, err)
	assert.Equal(t, "0x62AF4031C82E2019", k.ID())

	// search by fp
	k, err = kl.FindKey("25FF1614B8F87B52FFFF99B962AF4031C82E2019")
	require.NoError(t, err)
	assert.Equal(t, "0x62AF4031C82E2019", k.ID())

	// search by id
	k, err = kl.FindKey("0x62AF4031C82E2019")
	require.NoError(t, err)
	assert.Equal(t, "0x62AF4031C82E2019", k.ID())

	// search for non existing key
	k, err = kl.FindKey("0x62AF4091C82E2019")
	require.Error(t, err)
	assert.Empty(t, k.ID())

	// search by full name
	k, err = kl.FindKey("John Doe")
	require.NoError(t, err)
	assert.Equal(t, "0x62AF4031C82E0039", k.ID())

	// search by subkey id
	k, err = kl.FindKey("0xDEADBEEF")
	require.NoError(t, err)
	assert.Equal(t, "0x62AF4031C82E2019", k.ID())

	// search by subkey id with trailing '!' and lowercase hex
	k, err = kl.FindKey("0xdeadbeef!")
	require.NoError(t, err)
	assert.Equal(t, "0x62AF4031C82E2019", k.ID())

	// search by lowercase fingerprint and 0X-prefixed long ID
	k, err = kl.FindKey("25ff1614b8f87b52ffff99b962af4031c82e2019")
	require.NoError(t, err)
	assert.Equal(t, "0x62AF4031C82E2019", k.ID())

	k, err = kl.FindKey("0X62af4031c82e2019")
	require.NoError(t, err)
	assert.Equal(t, "0x62AF4031C82E2019", k.ID())

	// search by angle-bracketed / case-insensitive email
	k, err = kl.FindKey("<JIM.DOE@example.org>")
	require.NoError(t, err)
	assert.Equal(t, "0x62AF4031C82E2019", k.ID())

	// empty / prefix-only / degenerate IDs must not match
	for _, invalid := range []string{"", "   ", "0x", "0X", "!", "0x!", "<>"} {
		_, err = kl.FindKey(invalid)
		require.ErrorIs(t, err, ErrKeyNotFound, "id=%q", invalid)
	}
}

func TestFindKeyMatchesLikeGPG(t *testing.T) {
	t.Parallel()

	own := genTestKey("Jane", "jane", "Doe", "jane.doe@example.org", "25FF1614B8F87B52FFFF99B962AF4031C82E0019")
	other := genTestKey("Joe", "jane.doe@example.org", "Doe", "joe@example.org", "C82E001914B8F87B52FFFF99B962AF40AAAAAAAA")
	v5 := genTestKeyV5()
	v5.Identities = map[string]Identity{"v5": {Name: "Vee Five", Email: "v5@example.org"}}
	kl := KeyList{own, other, v5}

	for _, tc := range []struct {
		name string
		id   string
		want string
		err  error
	}{
		{name: "fingerprint", id: own.Fingerprint, want: own.Fingerprint},
		{name: "long key id", id: "0x62AF4031C82E0019", want: own.Fingerprint},
		{name: "short key id", id: "C82E0019", want: own.Fingerprint},
		{name: "fingerprint prefix", id: "25FF1614", err: ErrKeyNotFound},
		{name: "odd length suffix", id: "E0019", err: ErrKeyNotFound},
		{name: "v5 key id", id: "70B42A46DB33A9F2", want: v5.Fingerprint},
		{name: "v5 fingerprint suffix", id: "6324CAAC83E67468", err: ErrKeyNotFound},
		{name: "exact email", id: "<jane.doe@example.org>", want: own.Fingerprint},
		{name: "email in another user id", id: "jane.doe@example.org", err: ErrKeyAmbiguous},
		{name: "shared name", id: "Doe", err: ErrKeyAmbiguous},
	} {
		k, err := kl.FindKey(tc.id)
		require.ErrorIs(t, err, tc.err, tc.name)
		assert.Equal(t, tc.want, k.Fingerprint, "FindKey(%q)", tc.id)
	}
}
