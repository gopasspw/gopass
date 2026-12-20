package api

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/gopasspw/gopass/internal/audit"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/tree"
	"github.com/gopasspw/gopass/pkg/ctxutil"
)

// AuditOptions configures Gopass.Audit.
//
// By default, Audit runs local password-strength and duplicate checks only
// while respecting .gopass-audit-ignore in every mount. No network or HIBP API
// requests are performed unless CheckHIBP is explicitly set to true.
type AuditOptions struct {
	// Filter optionally restricts auditing to a subtree or mount prefix
	// (e.g. "work" or "work/web").
	Filter string `json:"filter,omitempty"`

	// ExpiryDays, when non-nil, enables checking explicit `expire` metadata
	// expiring within *ExpiryDays days (0 checks already-expired secrets).
	ExpiryDays *int `json:"expiry_days,omitempty"`

	// CheckHIBP explicitly opts in to checking password SHA-1 prefixes against
	// the online Have I Been Pwned k-anonymity API. Disabled by default so
	// Audit performs zero network calls unless requested.
	CheckHIBP bool `json:"check_hibp,omitempty"`

	// HIBPDumpFile optionally points to a local offline HIBP dump file to scan
	// when CheckHIBP is false.
	HIBPDumpFile string `json:"hibp_dump_file,omitempty"`
}

// AuditFinding describes a single analyzer finding for a secret.
type AuditFinding struct {
	Analyzer string `json:"analyzer"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
}

// AuditSecretReport describes the audit result for a single secret.
// Plaintext secret values are never included.
type AuditSecretReport struct {
	Name     string         `json:"name"`
	Age      time.Duration  `json:"age_ns"`
	Findings []AuditFinding `json:"findings,omitempty"`
}

// HasFindings reports whether this secret has at least one active finding.
func (s AuditSecretReport) HasFindings() bool {
	return len(s.Findings) > 0
}

// AuditReport is the structured, JSON-serializable result of Gopass.Audit.
// Plaintext secret values are never included.
type AuditReport struct {
	Secrets  []AuditSecretReport `json:"secrets,omitempty"`
	Checked  int                 `json:"checked"`
	Excluded int                 `json:"excluded"`
	Duration time.Duration       `json:"duration_ns"`
}

// Audit runs a password-strength, duplicate, and optional expiry/HIBP audit
// across the store (or the subtree specified by opts.Filter), honoring
// .gopass-audit-ignore files in every mount.
//
// No network or HIBP API calls are made unless opts.CheckHIBP is explicitly
// set to true. Returned findings contain secret names and diagnostic messages
// only — never plaintext passwords.
func (g *Gopass) Audit(ctx context.Context, opts AuditOptions) (*AuditReport, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	if g.rs == nil {
		return nil, ErrNotInitialized
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	dctx := g.decorateContext(ctx)
	dctx = ctxutil.WithHidden(dctx, true)
	dctx = out.WithWriter(dctx, io.Discard, io.Discard)

	if err := drainQueue(dctx); err != nil {
		return nil, err
	}

	// Reject filters targeting an unavailable mount rather than silently
	// returning an empty report.
	filter := strings.Trim(strings.TrimSpace(opts.Filter), "/")
	if filter != "" {
		for alias, uErr := range g.rs.UnavailableMounts() {
			if filter == alias || strings.HasPrefix(filter, alias+"/") {
				return nil, fmt.Errorf("mount %q is not available: %w", alias, uErr)
			}
		}
	}

	auditor := audit.NewWithOptions(dctx, g.rs, audit.Options{
		UseHIBPAPI:   opts.CheckHIBP,
		HIBPDumpFile: opts.HIBPDumpFile,
	})
	if opts.ExpiryDays != nil {
		if err := auditor.EnableExpiry(*opts.ExpiryDays); err != nil {
			return nil, err //nolint:wrapcheck
		}
	}

	filteredEntries, excluded, err := g.selectAuditEntries(dctx, filter)
	if err != nil {
		return nil, err
	}
	if len(filteredEntries) == 0 {
		return &AuditReport{
			Checked:  0,
			Excluded: excluded,
		}, nil
	}

	rawReport, err := auditor.Batch(dctx, filteredEntries)
	if err != nil {
		return nil, fmt.Errorf("failed to audit password store: %w", err)
	}

	return convertAuditReport(rawReport, len(filteredEntries), excluded), nil
}

func (g *Gopass) selectAuditEntries(ctx context.Context, filter string) ([]string, int, error) {
	t, err := g.rs.Tree(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to get store tree: %w", err)
	}

	if filter != "" {
		subtree, err := t.FindFolder(filter)
		if err != nil {
			return nil, 0, fmt.Errorf("failed to find subtree %q: %w", filter, err)
		}
		t = subtree
	}

	allEntries := t.List(tree.INF)
	if len(allEntries) == 0 {
		return nil, 0, nil
	}

	filteredEntries, err := audit.FilteredList(ctx, g.rs)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to filter secrets for audit: %w", err)
	}

	if filter != "" {
		allowed := make(map[string]struct{}, len(allEntries))
		for _, name := range allEntries {
			allowed[name] = struct{}{}
		}
		scoped := make([]string, 0, len(allEntries))
		for _, name := range filteredEntries {
			if _, ok := allowed[name]; ok {
				scoped = append(scoped, name)
			}
		}
		filteredEntries = scoped
	}

	return filteredEntries, max(len(allEntries)-len(filteredEntries), 0), nil
}

func convertAuditReport(rawReport *audit.Report, checked, excluded int) *AuditReport {
	secretsReport := make([]AuditSecretReport, 0, len(rawReport.Secrets))
	for name, sr := range rawReport.Secrets {
		findings := make([]AuditFinding, 0, len(sr.Findings))
		for analyzer, f := range sr.Findings {
			if f.Severity == "" || f.Severity == "none" {
				continue
			}
			findings = append(findings, AuditFinding{
				Analyzer: analyzer,
				Severity: f.Severity,
				Message:  f.Message,
			})
		}
		slices.SortFunc(findings, func(a, b AuditFinding) int {
			return strings.Compare(a.Analyzer, b.Analyzer)
		})

		secretsReport = append(secretsReport, AuditSecretReport{
			Name:     name,
			Age:      sr.Age,
			Findings: findings,
		})
	}

	slices.SortFunc(secretsReport, func(a, b AuditSecretReport) int {
		return strings.Compare(a.Name, b.Name)
	})

	return &AuditReport{
		Secrets:  secretsReport,
		Checked:  checked,
		Excluded: excluded,
		Duration: rawReport.Duration,
	}
}
