package secrets_test

import (
	"strings"
	"testing"

	"github.com/gopasspw/gopass/pkg/gopass/secrets"
	"github.com/gopasspw/gopass/pkg/gopass/secrets/secparse"
	"github.com/stretchr/testify/assert"
)

// FuzzParseAndRoundTrip exercises secparse.Parse as well as AKV and YAML
// parsing, mutation, and serialization against arbitrary inputs.
func FuzzParseAndRoundTrip(f *testing.F) {
	f.Add([]byte("my-password\nuser: alice\nurl: https://example.com\n\nbody line\n"), "user", "bob")
	f.Add([]byte("my-password\n---\nuser: alice\nnested:\n  pin: \"0123\"\n"), "nested.pin", "0456")
	f.Add([]byte("gopass-secret-v1\nContent-Type: text/plain\n\nlegacy-body\n"), "key", "val")
	f.Add([]byte(""), "", "")
	f.Add([]byte("only-password"), "a\\", "v")
	f.Add([]byte("pw\n---\n"), ".", "x")
	f.Add([]byte("pw\r\nfoo: bar\r\nfoo: baz\r\n"), "foo", "qux")
	f.Add([]byte("pw\n---\n[invalid: yaml: :::\n"), "k", "v")
	f.Add([]byte("pw\nkey: val\n\x00\x1b[31mred\n"), "k\n", "v\r\n")

	f.Fuzz(func(t *testing.T, data []byte, key string, val string) {
		fuzzCheckSecparse(t, data, key)

		// Direct AKV parse + mutate + round-trip.
		akv := secrets.ParseAKV(data)
		_ = akv.SafeStr()
		_, _ = akv.Values(key)
		if setErr := akv.Set(key, val); setErr == nil {
			akvBytes := akv.Bytes()
			roundTrip := secrets.ParseAKV(akvBytes)
			if !strings.ContainsAny(akv.Password(), "\r\n") {
				assert.Equal(t, akv.Password(), roundTrip.Password())
			}
		}
		akv.Del(key)
		_ = akv.Bytes()

		// Direct YAML parse + mutate + round-trip when valid YAML.
		if yml, yErr := secrets.ParseYAML(data); yErr == nil {
			_ = yml.SafeStr()
			_, _ = yml.Values(key)
			_ = yml.Set(key, val)
			ymlBytes := yml.Bytes()
			_, _ = secrets.ParseYAML(ymlBytes)
			yml.Del(key)
			_ = yml.Bytes()
		}
	})
}

func fuzzCheckSecparse(t *testing.T, data []byte, key string) {
	t.Helper()

	sec, err := secparse.Parse(data)
	if sec == nil {
		return
	}

	_ = sec.Password()
	_ = sec.Keys()
	_ = sec.Body()
	if safe, ok := sec.(interface{ SafeStr() string }); ok {
		_ = safe.SafeStr()
	}
	_, _ = sec.Values(key)
	serialized := sec.Bytes()
	if err != nil {
		return
	}

	reparsed, _ := secparse.Parse(serialized)
	if reparsed == nil {
		return
	}

	if !strings.ContainsAny(sec.Password(), "\r\n") {
		assert.Equal(t, sec.Password(), reparsed.Password())
	}
	_ = reparsed.Bytes()
}
