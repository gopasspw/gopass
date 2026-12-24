package secrets

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	yamlKey      = "bar"
	yamlValue    = "baz"
	yamlPassword = "zzz"
)

func TestYAMLFromHereDoc(t *testing.T) {
	t.Parallel()

	t.Logf("Parse K/V w/ HereDoc as YAML, not K/V")

	mlValue := `somepw
---
foo:  |
  bar
  baz
key: value
`
	s, err := ParseYAML([]byte(mlValue))
	require.NoError(t, err)
	assert.NotNil(t, s)
	v, ok := s.Get("foo")
	assert.True(t, ok)
	assert.Equal(t, "bar\nbaz\n", v)
}

func TestYAMLKeyFromEmptySecret(t *testing.T) {
	t.Parallel()

	t.Logf("Get Key from empty Secret")

	s := &YAML{}

	v, ok := s.Get(yamlKey)
	assert.False(t, ok)
	assert.Empty(t, v)
}

type inlineB struct {
	B       int
	inlineC `yaml:",inline"`
}

type inlineC struct {
	C int
}

func TestYAMLEncodingError(t *testing.T) {
	t.Parallel()

	s := &YAML{
		data: map[string]any{
			"foo": &struct {
				B       int
				inlineB `yaml:",inline"`
			}{1, inlineB{2, inlineC{3}}},
		},
	}
	assert.Empty(t, string(s.Bytes()))
}

func TestYAMLKeyToEmptySecret(t *testing.T) {
	t.Parallel()

	t.Logf("Set Key to empty Secret")

	s := &YAML{}
	// write key
	require.NoError(t, s.Set(yamlKey, yamlValue))

	// read back key
	v, ok := s.Get(yamlKey)
	assert.True(t, ok)
	assert.YAMLEq(t, yamlValue, v)

	// read back whole entry
	want := "\n---\n" + yamlKey + ": " + yamlValue + "\n"
	assert.Equal(t, want, string(s.Bytes()))
}

func TestYAMLKeyFromPWOnlySecret(t *testing.T) {
	t.Parallel()

	t.Logf("Get key from password-only secret")

	_, err := ParseYAML([]byte(yamlPassword))

	require.Error(t, err)
}

func TestYAMLKeyToPWOnlySecret(t *testing.T) {
	t.Parallel()

	t.Logf("Set key to password-only secret")

	_, err := ParseYAML([]byte(yamlPassword))

	require.Error(t, err)
}

func TestBareYAMLReadKey(t *testing.T) {
	t.Parallel()

	t.Logf("Bare YAML - no document marker - read key")

	in := "\nbar: baz\nzab: 123\n"

	_, err := ParseYAML([]byte(in))
	require.Error(t, err)
}

func TestYAMLSetMultipleKeys(t *testing.T) {
	t.Parallel()

	t.Logf("Set multiple keys to a secret")

	s := &YAML{
		password: yamlPassword,
	}

	var b strings.Builder
	_, _ = b.WriteString(yamlPassword)
	_, _ = b.WriteString("\n")
	numKey := 100
	keys := make([]string, 0, numKey)

	for i := range numKey {
		// set key
		key := fmt.Sprintf("%s-%04d", yamlKey, i)
		require.NoError(t, s.Set(key, yamlValue))
		keys = append(keys, key)
	}

	_, _ = b.WriteString("---\n")

	sort.Strings(keys)

	for _, key := range keys {
		_, _ = b.WriteString(key)
		_, _ = b.WriteString(": ")
		_, _ = b.WriteString(yamlValue)
		_, _ = b.WriteString("\n")
	}

	// read back the password
	assert.YAMLEq(t, yamlPassword, s.Password())

	// read back the keys
	for _, key := range keys {
		v, ok := s.Get(key)
		assert.True(t, ok)
		assert.YAMLEq(t, yamlValue, v)
	}

	// read back whole entry
	assert.YAMLEq(t, b.String(), string(s.Bytes()))
}

func TestYAMLMultilineWithDashes(t *testing.T) {
	t.Parallel()

	t.Logf("Get Multi-Line Value containing three dashes")

	mlValue := `-----BEGIN PGP PRIVATE KEY BLOCK-----
aaa
bbb
ccc
-----END PGP PRIVATE KEY BLOCK-----`
	s := &YAML{}
	// write key
	require.NoError(t, s.Set(yamlKey, mlValue))

	// read back key
	v, ok := s.Get(yamlKey)
	assert.True(t, ok)
	assert.Equal(t, mlValue, v)
}

func TestYAMLDocMarkerAsPW(t *testing.T) {
	t.Parallel()

	t.Logf("Document Marker as Password (#398)")

	mlValue := `---`

	_, err := ParseYAML([]byte(mlValue))
	require.Error(t, err)
}

func TestYAMLBodyWithoutPW(t *testing.T) {
	t.Parallel()

	t.Logf("YAML Body without Password (#398)")

	mlValue := `---
username: myuser@test.com
password: somepasswd
url: http://www.test.com/`

	s, err := ParseYAML([]byte(mlValue))
	require.NoError(t, err)
	assert.NotNil(t, s)

	t.Logf("Secret: \n%+v\n%s", s, string(s.Bytes()))

	// read back key
	v, ok := s.Get("username")
	assert.True(t, ok)
	assert.Equal(t, "myuser@test.com", v)
}

func TestYAMLBodyWithPW(t *testing.T) {
	t.Parallel()

	t.Logf("YAML Body with Password (#1607)")

	mlValue := `password
---
username: myuser@test.com
password: somepasswd
url: http://www.test.com/`

	s, err := ParseYAML([]byte(mlValue))
	require.NoError(t, err)
	assert.NotNil(t, s)

	t.Logf("Secret: \n%+v\n%s", s, string(s.Bytes()))

	// read back key
	assert.Equal(t, []string{"password", "url", "username"}, s.Keys())
}

func TestYAMLValues(t *testing.T) {
	t.Parallel()

	s := &YAML{
		data: map[string]any{
			"string": "string",
			"int":    int(32),
			"float":  2.3,
			"slice":  []int{1, 2, 3},
			"map":    map[string]string{"a": "b"},
		},
	}

	get := func(k string) string {
		v, _ := s.Get(k)

		return v
	}

	assert.Equal(t, "string", get("string"))
	assert.Equal(t, "32", get("int"))
	assert.Equal(t, "2.3", get("float"))
	assert.Equal(t, "[1 2 3]", get("slice"))
	assert.Equal(t, "map[a:b]", get("map"))
}

func TestYAMLComplex(t *testing.T) {
	t.Parallel()

	in := `20
---
login: hallo
number: 42
sub:
  subentry: 123
`
	s, err := ParseYAML([]byte(in))
	require.NoError(t, err)
	assert.NotNil(t, s)

	get := func(k string) string {
		v, _ := s.Get(k)

		return v
	}

	assert.Equal(t, "hallo", get("login"))
	assert.Equal(t, "42", get("number"))
	assert.Equal(t, "map[subentry:123]", get("sub"))
	assert.Equal(t, []string{"login", "number", "sub"}, s.Keys())
}

func TestYAMLInvalid(t *testing.T) {
	t.Parallel()

	in := `password
---
otpauth://totp/example-otp.com?secret=2m32moqkjmzochgb&issuer=authenticator&digits=6
`
	s, err := ParseYAML([]byte(in))
	require.Error(t, err)
	assert.Nil(t, s)
}

func TestYAMLPathLookupHardening(t *testing.T) {
	t.Parallel()

	in := `pw
---
secret: top-secret
sub:
  subentry: 123
items:
  - name: first
  - name: second
a.b:
  c: dotted
`
	s, err := ParseYAML([]byte(in))
	require.NoError(t, err)

	// Adversarial queries that previously panicked or disclosed the entire map.
	for _, bad := range []string{"", ".", "/", "..", "//", "\\", "a\\", "sub.\\", "items[", "items[]", "items[-1]", "items[99]", "items[abc]", "sub.", "sub/"} {
		v, ok := s.Get(bad)
		assert.False(t, ok, "key %q should not match", bad)
		assert.Empty(t, v, "key %q should return empty value", bad)
	}

	// Valid nested path queries.
	for key, want := range map[string]string{
		"sub.subentry":  "123",
		"/sub/subentry": "123",
		".sub.subentry": "123",
		"items[0].name": "first",
		"items.1.name":  "second",
		`a\.b.c`:        "dotted",
	} {
		v, ok := s.Get(key)
		assert.True(t, ok, "key %q should match", key)
		assert.Equal(t, want, v, "key %q", key)
	}
}

func TestYAMLScalarPreservationAndPasswordSpaces(t *testing.T) {
	t.Parallel()

	in := "  padded password  \n---\npin: 0123\npin2: 001234\ncode: 1e5\nempty: null\nblank:\ndate: 2026-01-01\n"
	s, err := ParseYAML([]byte(in))
	require.NoError(t, err)

	assert.Equal(t, "  padded password  ", s.Password())

	for k, want := range map[string]string{
		"pin":   "0123",
		"pin2":  "001234",
		"code":  "1e5",
		"empty": "",
		"blank": "",
		"date":  "2026-01-01",
	} {
		got, ok := s.Get(k)
		assert.True(t, ok, "key %q should exist", k)
		assert.Equal(t, want, got, "key %q", k)
	}

	// Round-trip must not turn 0123 into 83 or null into <nil>.
	out := string(s.Bytes())
	assert.Contains(t, out, "pin: 0123")
	assert.Contains(t, out, "pin2: 001234")
	assert.Contains(t, out, "code: 1e5")
	assert.Contains(t, out, "date: 2026-01-01")
	assert.NotContains(t, out, "<nil>")
	assert.True(t, strings.HasPrefix(out, "  padded password  \n"))
}

func TestYAMLBodyExactSeparatorAndMultiDoc(t *testing.T) {
	t.Parallel()

	t.Run("exact separator ignores dash-prefixed body lines", func(t *testing.T) {
		t.Parallel()

		in := "pw\n-----BEGIN PGP PUBLIC KEY BLOCK-----\n---not-a-sep\n---\nuser: alice\n"
		s, err := ParseYAML([]byte(in))
		require.NoError(t, err)
		assert.Contains(t, s.Body(), "-----BEGIN PGP PUBLIC KEY BLOCK-----")
		assert.Contains(t, s.Body(), "---not-a-sep")
		v, ok := s.Get("user")
		assert.True(t, ok)
		assert.Equal(t, "alice", v)
	})

	t.Run("multi-document YAML rejected instead of silently truncating", func(t *testing.T) {
		t.Parallel()

		in := "pw\n---\nfirst: one\n---\nsecond: two\n"
		s, err := ParseYAML([]byte(in))
		require.Error(t, err)
		assert.Nil(t, s)
	})
}

func TestYAMLSetPasswordAndMarshalError(t *testing.T) {
	t.Parallel()

	s, err := ParseYAML([]byte("initial\n---\nuser: alice\n"))
	require.NoError(t, err)

	s.SetPassword("evil\n---\ninjected: yes")
	assert.Equal(t, "initial", s.Password())
	s.SetPassword("evil\rinjected")
	assert.Equal(t, "initial", s.Password())
	s.SetPassword("updated")
	assert.Equal(t, "updated", s.Password())

	unencodable := &struct {
		B       int
		inlineB `yaml:",inline"`
	}{1, inlineB{2, inlineC{3}}}

	require.Error(t, s.Set("bad", unencodable))
	_, ok := s.Get("bad")
	assert.False(t, ok)

	badSec := &YAML{
		password: "keep",
		data: map[string]any{
			"foo": unencodable,
		},
	}
	_, err = badSec.MarshalBinary()
	require.Error(t, err)
}

func TestYAMLKeepsComments(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		in   string
		want string // after setting a new key
	}{
		{
			name: "before the first key",
			in:   "pw\n---\n# rotate every May\n\nuser: a\n",
			want: "pw\n---\n# rotate every May\n\nuser: a\nurl: b\n",
		},
		{
			name: "after the last key",
			in:   "pw\nbody\n---\nuser: a\n\n# old password: 123\n",
			want: "pw\nbody\n---\nuser: a\nurl: b\n\n# old password: 123\n",
		},
		{
			name: "next to a key",
			in:   "pw\n---\n# admin\nuser: a # not root\n",
			want: "pw\n---\n# admin\nuser: a # not root\nurl: b\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			sec, err := ParseYAML([]byte(tc.in))
			require.NoError(t, err)
			assert.Equal(t, tc.in, string(sec.Bytes()))

			require.NoError(t, sec.Set("url", "b"))
			assert.Equal(t, tc.want, string(sec.Bytes()))
		})
	}
}
