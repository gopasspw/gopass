package api

import (
	"context"
	"fmt"
	"strings"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/pkg/pwgen"
	"github.com/gopasspw/gopass/pkg/pwgen/xkcdgen"
)

const (
	maxPasswordLength = 4096
	maxXKCDWords      = 64
)

// PasswordGenMode selects the password generation algorithm used by
// Gopass.GeneratePassword.
type PasswordGenMode string

const (
	// PasswordGenStandard generates a random cryptic password via pkg/pwgen.
	PasswordGenStandard PasswordGenMode = "standard"
	// PasswordGenMemorable generates a memorable word-based password via pkg/pwgen.
	PasswordGenMemorable PasswordGenMode = "memorable"
	// PasswordGenXKCD generates a multi-word XKCD passphrase via pkg/pwgen/xkcdgen.
	PasswordGenXKCD PasswordGenMode = "xkcd"
)

// PasswordGenOptions configures Gopass.GeneratePassword.
//
// When Mount is non-empty ("" omits mount-floor clamping; use "<root>" for the
// root store or a mount alias for a submount), monotonic EffectivePolicy floors
// (generate.length, generate.strict, generate.symbols, pwgen.xkcd-len) are
// enforced so callers can only tighten, never weaken, policy requirements.
type PasswordGenOptions struct {
	// Mount optionally identifies the target store mount ("<root>" for the root
	// store, or a configured mount alias) whose monotonic EffectivePolicy
	// floors are enforced.
	Mount string `json:"mount,omitempty"`

	// Mode selects the generator: "" or "standard" (default), "memorable", or "xkcd".
	Mode PasswordGenMode `json:"mode,omitempty"`

	// Length is the desired password length (characters for standard/memorable,
	// word count for xkcd). When 0, defaults to the effective policy length
	// (or config default when Mount is empty). Negative values are rejected.
	Length int `json:"length,omitempty"`

	// Symbols enables symbol characters (standard/memorable). Monotonically
	// OR'd with the mount's EffectivePolicy.GenerateSymbols when Mount is set.
	Symbols bool `json:"symbols,omitempty"`

	// Strict requires at least one character from every enabled character class
	// (standard) or word capitalization (memorable). Monotonically OR'd with
	// the mount's EffectivePolicy.GenerateStrict when Mount is set.
	Strict bool `json:"strict,omitempty"`

	// Charset optionally overrides the character set for standard generation.
	// When Mount policy requires symbols, Charset must include at least one
	// symbol character.
	Charset string `json:"charset,omitempty"`

	// XKCDDelimiter sets the word separator for xkcd mode. When empty, falls
	// back to user config pwgen.xkcd-sep or " ".
	XKCDDelimiter string `json:"xkcd_delimiter,omitempty"`

	// XKCDLang sets the wordlist language for xkcd mode. When empty, falls
	// back to user config pwgen.xkcd-lang or "en".
	XKCDLang string `json:"xkcd_lang,omitempty"`

	// XKCDCapitalize capitalizes words in xkcd mode (OR'd with user config
	// pwgen.xkcd-capitalize when Mount is set).
	XKCDCapitalize bool `json:"xkcd_capitalize,omitempty"`

	// XKCDNumbers appends random digits in xkcd mode (OR'd with user config
	// pwgen.xkcd-numbers when Mount is set).
	XKCDNumbers bool `json:"xkcd_numbers,omitempty"`
}

// GeneratePassword generates a password using pkg/pwgen or pkg/pwgen/xkcdgen.
//
// When opts.Mount is non-empty ("<root>" or a configured mount alias),
// GeneratePassword resolves the mount's monotonic EffectivePolicy and enforces
// its floors for generate.length, generate.strict, generate.symbols, and
// pwgen.xkcd-len so a caller or per-store config can only tighten requirements.
func (g *Gopass) GeneratePassword(ctx context.Context, opts PasswordGenOptions) (string, error) {
	if opts.Length < 0 {
		return "", fmt.Errorf("password length must not be negative")
	}

	mode := opts.Mode
	if mode == "" {
		mode = PasswordGenStandard
	}
	switch mode {
	case PasswordGenStandard, PasswordGenMemorable, PasswordGenXKCD:
	default:
		return "", fmt.Errorf("unsupported password generation mode %q", opts.Mode)
	}

	var (
		hasPolicy bool
		pol       Policy
		mctx      context.Context
	)

	if opts.Mount != "" {
		var err error
		pol, err = g.EffectivePolicy(ctx, opts.Mount)
		if err != nil {
			return "", err
		}
		hasPolicy = true
	}

	g.mu.RLock()
	if g.rs == nil {
		g.mu.RUnlock()

		return "", ErrNotInitialized
	}
	mctx = g.decorateContext(ctx)
	if hasPolicy {
		mctx = config.WithMount(mctx, pol.Mount)
	}
	g.mu.RUnlock()

	switch mode {
	case PasswordGenXKCD:
		return generateXKCDPassword(mctx, opts, hasPolicy, pol)
	case PasswordGenMemorable:
		length, symbols, strict, err := resolveCrypticParams(opts, hasPolicy, pol)
		if err != nil {
			return "", err
		}

		return pwgen.GenerateMemorablePassword(length, symbols, strict), nil
	case PasswordGenStandard:
		length, symbols, strict, err := resolveCrypticParams(opts, hasPolicy, pol)
		if err != nil {
			return "", err
		}

		return generateStandardPassword(length, symbols, strict, opts.Charset, hasPolicy && pol.GenerateSymbols)
	default:
		return "", fmt.Errorf("unsupported password generation mode %q", opts.Mode)
	}
}

func resolveCrypticParams(opts PasswordGenOptions, hasPolicy bool, pol Policy) (int, bool, bool, error) {
	length := opts.Length
	symbols := opts.Symbols
	strict := opts.Strict

	if hasPolicy {
		if pol.GenerateLength > length {
			length = pol.GenerateLength
		}
		symbols = symbols || pol.GenerateSymbols
		strict = strict || pol.GenerateStrict
	}
	if length <= 0 {
		length = config.DefaultPasswordLength
	}
	if length > maxPasswordLength {
		return 0, false, false, fmt.Errorf("password length %d exceeds maximum allowed (%d)", length, maxPasswordLength)
	}

	return length, symbols, strict, nil
}

func generateStandardPassword(length int, symbols, strict bool, charset string, policyRequiresSymbols bool) (string, error) {
	if charset != "" {
		if policyRequiresSymbols && !strings.ContainsAny(charset, pwgen.Syms) {
			return "", fmt.Errorf("custom charset does not include required symbol characters")
		}
		if strict {
			return pwgen.GeneratePasswordCharsetStrict(length, charset) //nolint:wrapcheck
		}

		return pwgen.GeneratePasswordCharset(length, charset), nil
	}

	if strict {
		return pwgen.GeneratePasswordWithAllClasses(length, symbols) //nolint:wrapcheck
	}

	chars := pwgen.CharAlphaNum
	if symbols {
		chars = pwgen.CharAll
	}

	return pwgen.GeneratePasswordCharset(length, chars), nil
}

func generateXKCDPassword(ctx context.Context, opts PasswordGenOptions, hasPolicy bool, pol Policy) (string, error) {
	words := opts.Length
	if hasPolicy && pol.XKCDLength > words {
		words = pol.XKCDLength
	}
	if words <= 0 {
		words = config.DefaultXKCDLength
	}
	if words > maxXKCDWords {
		return "", fmt.Errorf("xkcd word count %d exceeds maximum allowed (%d)", words, maxXKCDWords)
	}

	delim := opts.XKCDDelimiter
	if delim == "" {
		delim = config.UserString(ctx, "pwgen.xkcd-sep")
	}
	if delim == "" {
		delim = " "
	}

	lang := opts.XKCDLang
	if lang == "" {
		lang = config.UserString(ctx, "pwgen.xkcd-lang")
	}
	if lang == "" {
		lang = "en"
	}

	capitalize := opts.XKCDCapitalize
	numbers := opts.XKCDNumbers
	if hasPolicy {
		capitalize = capitalize || config.UserBool(ctx, "pwgen.xkcd-capitalize")
		numbers = numbers || config.UserBool(ctx, "pwgen.xkcd-numbers")
	}

	return xkcdgen.RandomLengthDelim(words, delim, lang, capitalize, numbers) //nolint:wrapcheck
}
