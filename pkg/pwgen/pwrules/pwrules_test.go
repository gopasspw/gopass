package pwrules

import (
	"bytes"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
	"text/template"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseRule(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		in  string
		out Rule
	}{
		{
			in: "minlength: 8; maxlength: 20; required: upper; required: lower; required: digit; max-consecutive: 3; allowed: [@#*()+={}/?~;,.-_];",
			out: Rule{
				Minlen: 8,
				Maxlen: 20,
				Required: []string{
					"digit",
					"lower",
					"upper",
				},
				Allowed: []string{
					"[@#*()+={}/?~;,.-_]",
				},
				Maxconsec: 3,
			},
		},
		{
			in: "minlength: 7; maxlength: 16; required: lower, upper; required: digit; required: [`!@#$%^&*()+~{}'\";:<>?]];",
			out: Rule{
				Minlen: 7,
				Maxlen: 16,
				Required: []string{
					"[`!@#$%^&*()+~{}'\";:<>?]]",
					"digit",
					"lower",
					"upper",
				},
				Allowed: []string{},
			},
		},
		{
			// two character classes
			in: "minlength: 8; maxlength: 16; required: lower; required: upper; required: digit; required: [-]; required: [!@#$%^&*()+];",
			out: Rule{
				Minlen:   8,
				Maxlen:   16,
				Required: []string{"[!@#$%^&*()+]", "[-]", "digit", "lower", "upper"},
				Allowed:  []string{},
			},
		},
		{
			// a character class after other values, with all separators in it
			in: "minlength: 8; allowed: lower, upper,digit, [-,.:;[]]; max-consecutive: 2",
			out: Rule{
				Minlen:    8,
				Required:  []string{},
				Allowed:   []string{"[-,.:;[]]", "digit", "lower", "upper"},
				Maxconsec: 2,
			},
		},
		{
			// malformed properties
			in: "minlength; maxlength: x; allowed: ; required: [abc; unknown: 1; required: digit",
			out: Rule{
				Required: []string{"digit"},
				Allowed:  []string{},
			},
		},
		{
			in: "minlength: 8; maxlength: 16;",
			out: Rule{
				Minlen:   8,
				Maxlen:   16,
				Required: []string{},
				Allowed:  []string{},
			},
		},
	} {
		t.Run(tc.in, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.out, ParseRule(tc.in))
		})
	}
}

func TestAllRulesReturnsClone(t *testing.T) {
	t.Parallel()

	rules := AllRules()
	require.NotEmpty(t, rules)

	rules["injected.example.com"] = Rule{Maxlen: 1}
	for k, r := range rules {
		if len(r.Required) > 0 {
			r.Required[0] = "tampered"
			rules[k] = r

			break
		}
	}

	fresh := AllRules()
	assert.NotContains(t, fresh, "injected.example.com")
	for _, r := range fresh {
		assert.NotContains(t, r.Required, "tampered")
	}
}

func TestGenTemplateQuotingAndPinnedRef(t *testing.T) {
	t.Parallel()

	src, err := os.ReadFile("gen.go")
	require.NoError(t, err)
	srcStr := string(src)

	assert.NotContains(t, srcStr, "password-manager-resources/main/", "gen.go must pin an immutable upstream commit instead of main")
	assert.NotContains(t, srcStr, `"{{ $key }}"`, "gen.go must use printf %q quoting")
	assert.NotContains(t, srcStr, `"{{ $value }}"`, "gen.go must use printf %q quoting")

	// Extract pkgTpl backtick template body from gen.go and render adversarial strings.
	const marker = ".Parse(`"
	start := strings.Index(srcStr, marker)
	require.Positive(t, start)
	rest := srcStr[start+len(marker):]
	end := strings.LastIndex(rest, "`)")
	require.Positive(t, end)
	tplText := rest[:end]

	tmpl, err := template.New("gen").Funcs(template.FuncMap{
		"trimPrefix": func(prefix, s string) string { return strings.TrimPrefix(s, prefix) },
	}).Parse(tplText)
	require.NoError(t, err)

	evil := "evil.com\": \"x\"; func init() { panic(\"pwned\") } //\n"
	var buf bytes.Buffer
	require.NoError(t, tmpl.Execute(&buf, struct {
		Timestamp time.Time
		URLs      []string
		Aliases   map[string][]string
		Changes   map[string]string
		Rules     map[string]Rule
	}{
		Timestamp: time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC),
		URLs:      []string{"https://example.com/rules.json"},
		Aliases:   map[string][]string{evil: {evil}},
		Changes:   map[string]string{evil: evil},
		Rules:     map[string]Rule{evil: {Minlen: 8, Maxlen: 32}},
	}))

	// Generated Go source must parse cleanly with no injected top-level declarations.
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "pwrules_gen.go", buf.String(), 0)
	require.NoError(t, err)
	assert.Len(t, file.Decls, 3, "expected exactly 3 var declarations (genAliases, genChange, genRules)")
}

func TestVendoredUpstreamDataPresent(t *testing.T) {
	t.Parallel()

	for _, name := range []string{
		"data/shared-credentials.json",
		"data/change-password-URLs.json",
		"data/password-rules.json",
		"data/LICENSE.md",
	} {
		info, err := os.Stat(name)
		require.NoError(t, err, "expected vendored upstream input %s to be present", name)
		assert.Positive(t, info.Size(), "expected vendored upstream input %s to be non-empty", name)
	}
}
