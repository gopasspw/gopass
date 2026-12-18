// Package audit contains the password-strength auditing implementation. It reads all decrypted
// passwords and applies different heuristics and external password strength checks to determine
// the quality of the password (the first line) and optionally explicit expiry metadata.
package audit

import (
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"sync"
	"time"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/hashsum"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/fsutil"
	"github.com/gopasspw/gopass/pkg/gopass"
	"github.com/gopasspw/gopass/pkg/hibp/api"
	"github.com/gopasspw/gopass/pkg/hibp/dump"
	"github.com/gopasspw/gopass/pkg/termio"
	"github.com/muesli/crunchy"
)

type secretGetter interface {
	Get(context.Context, string) (gopass.Secret, error)
	ListRevisions(context.Context, string) ([]backend.Revision, error)
	Concurrency() int
}

type linkTargeter interface {
	LinkTarget(context.Context, string) (string, bool, error)
}

type validator struct {
	Name        string
	Description string
	Validate    func(string, gopass.Secret) error
}

// DefaultExpiration is the default expiration time for secrets.
var DefaultExpiration = time.Hour * 24 * 365

// Options configures optional audit checks for NewWithOptions.
// By default (zero value), no network calls or offline HIBP dump scans are performed.
type Options struct {
	// UseHIBPAPI enables online Have I Been Pwned k-anonymity API checks.
	UseHIBPAPI bool
	// HIBPDumpFile optionally specifies a local offline HIBP dump file to scan
	// when UseHIBPAPI is false.
	HIBPDumpFile string
}

type Auditor struct {
	s            secretGetter
	r            *ReportBuilder
	pcb          func()
	v            []validator
	useHIBPAPI   bool
	hibpDumpFile string
}

func New(ctx context.Context, s secretGetter) *Auditor {
	return NewWithOptions(ctx, s, Options{
		UseHIBPAPI:   config.UserBool(ctx, "audit.hibp-use-api"),
		HIBPDumpFile: config.UserString(ctx, "audit.hibp-dump-file"),
	})
}

// NewWithOptions creates an Auditor with explicit control over optional
// external/HIBP checks rather than reading HIBP settings from user config.
func NewWithOptions(_ context.Context, s secretGetter, opts Options) *Auditor {
	a := &Auditor{
		s:            s,
		r:            newReport(),
		pcb:          func() {},
		useHIBPAPI:   opts.UseHIBPAPI,
		hibpDumpFile: opts.HIBPDumpFile,
	}

	cv := crunchy.NewValidator()
	a.v = []validator{
		{
			Name:        "crunchy",
			Description: "github.com/muesli/crunchy",
			Validate: func(_ string, sec gopass.Secret) error {
				return cv.Check(sec.Password())
			},
		},
		{
			Name:        "equals-name",
			Description: "Checks for passwords the match the secret name",
			Validate: func(name string, sec gopass.Secret) error {
				if name == sec.Password() || path.Base(name) == sec.Password() {
					return fmt.Errorf("password equals name")
				}

				return nil
			},
		},
	}

	if a.useHIBPAPI {
		a.v = append(a.v, validator{
			Name:        "hibp",
			Description: "Checks passwords against the HIBPv2 API. See https://haveibeenpwned.com/",
			Validate: func(_ string, sec gopass.Secret) error {
				if sec.Password() == "" {
					return nil
				}

				numFound, err := api.Lookup(hashsum.SHA1Hex(sec.Password()))
				if err != nil {
					return fmt.Errorf("can't check HIBPv2 API: %w", err)
				}

				if numFound > 0 {
					return fmt.Errorf("password contained in at least %d public data breaches (HIBP API)", numFound)
				}

				return nil
			},
		})
	}

	return a
}

// EnableExpiry checks explicit expire metadata within the next days, including today.
func (a *Auditor) EnableExpiry(days int) error {
	const maxDays = int((1<<63 - 1) / (24 * time.Hour))
	if days < 0 || days > maxDays {
		return fmt.Errorf("expiry-days must be between 0 and %d", maxDays)
	}
	now := time.Now().UTC()
	horizon := now.Add(time.Duration(days) * 24 * time.Hour)
	a.v = append(a.v, validator{
		Name:        "expiry",
		Description: "Checks provider-supplied expire metadata",
		Validate: func(_ string, sec gopass.Secret) error {
			return validateExpiry(sec, now, horizon)
		},
	})

	return nil
}

func validateExpiry(sec gopass.Secret, now, horizon time.Time) error {
	value, found := sec.Get("expire")
	if !found {
		return nil
	}
	expires, err := ParseExpiry(value)
	if err != nil {
		return err
	}
	if !expires.After(now) {
		return fmt.Errorf("expired on %s; obtain a replacement token and update its expire metadata", expires.UTC().Format(time.RFC3339))
	}
	if !expires.After(horizon) {
		return fmt.Errorf("expires on %s; obtain a replacement token before expiry", expires.UTC().Format(time.RFC3339))
	}

	return nil
}

// ParseExpiry parses provider-supplied expiry, with date-only values at midnight UTC.
func ParseExpiry(value string) (time.Time, error) {
	expires, err := time.Parse(time.RFC3339, value)
	if err == nil {
		return expires, nil
	}
	expires, err = time.Parse(time.DateOnly, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid expire metadata: expected YYYY-MM-DD or RFC3339")
	}

	return expires, nil
}

// Batch runs a password strength audit on multiple secrets. Expiration is in days.
func (a *Auditor) Batch(ctx context.Context, secrets []string) (*Report, error) {
	out.Printf(ctx, "Checking %d secrets. This may take some time ...\n", len(secrets))

	a.r = newReport()
	pending := make(chan string, 1024)

	// It would be nice to parallelize this operation and limit the maxJobs to
	// runtime.NumCPU(), but sadly this causes various problems with multiple
	// gnupg jobs running in parallel. See the entire discussion here:
	//
	// https://github.com/gopasspw/gopass/pull/245
	//
	maxJobs := a.s.Concurrency()
	if maxVal := config.Int(ctx, "audit.concurrency"); maxVal > 0 {
		if maxJobs > maxVal {
			maxJobs = maxVal
		}
	}
	if maxJobs < 1 {
		maxJobs = 1
	}

	// Spawn workers that run the auditing of all secrets concurrently.
	debug.Log("launching %d audit workers", maxJobs)

	bar := termio.NewProgressBar(int64(len(secrets)))
	bar.Hidden = ctxutil.IsHidden(ctx)
	a.pcb = func() {
		bar.Inc()
	}

	done := make(chan struct{}, maxJobs)
	for range maxJobs {
		go a.audit(ctx, pending, done)
	}

	go func() {
		for _, secret := range secrets {
			pending <- secret
		}
		close(pending)
	}()

	for range maxJobs {
		<-done
	}
	bar.Done()

	if err := a.checkHIBP(ctx); err != nil {
		return nil, err
	}

	return a.r.Finalize(), nil
}

func (a *Auditor) audit(ctx context.Context, secrets <-chan string, done chan struct{}) {
	for secret := range secrets {
		// check for context cancelation.
		select {
		case <-ctx.Done():
			continue
		default:
		}

		a.auditSecret(ctx, secret)
		a.pcb()
	}
	done <- struct{}{}
}

func (a *Auditor) auditSecret(ctx context.Context, secret string) {
	debug.Log("Auditing %q", secret)

	// symlinks point to a secret that is audited on its own. Checking them
	// again would only report the link and its target as duplicates.
	if lt, ok := a.s.(linkTargeter); ok {
		if target, isLink, err := lt.LinkTarget(ctx, secret); err == nil && isLink {
			debug.Log("Skipping %q, it links to %q", secret, target)

			return
		}
	}

	// handle old passwords
	revs, err := a.s.ListRevisions(ctx, secret)
	if err != nil {
		a.r.AddFinding(secret, "error-revisions", err.Error(), "error")
	}
	if len(revs) > 0 {
		a.r.SetAge(secret, time.Since(revs[0].Date))
	}

	sec, err := a.s.Get(ctx, secret)
	if err != nil {
		debug.Log("Failed to check %s: %s", secret, err)

		a.r.AddFinding(secret, "error-read", err.Error(), "error")
		if sec != nil {
			a.r.AddPassword(secret, sec.Password())
		}

		return
	}

	// do not check empty secrets.
	if sec.Password() == "" {
		debug.Log("Skipping empty secret %s", secret)

		return
	}

	// add the password for the duplicate check
	a.r.AddPassword(secret, sec.Password())

	// pass the secret to all validators.
	var wg sync.WaitGroup
	for _, v := range a.v {
		wg.Go(func() {
			if err := v.Validate(secret, sec); err != nil {
				a.r.AddFinding(secret, v.Name, err.Error(), "warning")

				return
			}

			a.r.AddFinding(secret, v.Name, "ok", "none")
		})
	}
	wg.Wait()
}

func (a *Auditor) checkHIBP(ctx context.Context) error {
	if a.useHIBPAPI {
		// no need to check the dumps if we already checked the API
		return nil
	}

	// if the caller or user has set up the path to an HIBP dump we can continue.
	fn := a.hibpDumpFile
	if fn == "" || !fsutil.IsFile(fn) {
		debug.Log("audit.hibp-dump-file not pointing to a valid dump file")

		return nil
	}

	// if creating the scanner fails the dump file is most likely invalid.
	scanner, err := dump.New(fn)
	if err != nil {
		return err
	}

	out.Notice(ctx, "Starting HIBP check (slow) ...")

	// look up all known sha1sums. The LookupBatch method will sort the
	// input so we don't need to.
	matches := scanner.LookupBatch(ctx, slices.Collect(maps.Keys(a.r.sha1sums)))
	for _, m := range matches {
		// map any match back to the secret(s).
		secs, found := a.r.sha1sums[m]
		if !found {
			// should not happen
			continue
		}

		// add a breach warning to each of these secrets.
		for _, sec := range secs.Elements() {
			a.r.AddFinding(sec, "hibp", "Found in at least one public data breach (HIBP Dump)", "warning")
		}
	}

	for name, sr := range a.r.secrets {
		if sr.Findings == nil {
			sr.Findings = make(map[string]Finding, 1)
		}
		if _, found := sr.Findings["hibp"]; !found {
			sr.Findings["hibp"] = Finding{
				Severity: "none",
				Message:  "ok",
			}
			a.r.secrets[name] = sr
		}
	}

	return nil
}
