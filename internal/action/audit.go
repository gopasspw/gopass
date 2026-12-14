package action

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/gopasspw/gopass/internal/action/exit"
	"github.com/gopasspw/gopass/internal/audit"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/tree"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/fsutil"
	"github.com/urfave/cli/v3"
)

// Audit validates passwords against common flaws.
func (s *auditHandler) Audit(ctx context.Context, cmd *cli.Command) error {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)

	a := audit.New(ctx, s.Store)
	if cmd.IsSet("expiry-days") {
		if err := a.EnableExpiry(cmd.Int("expiry-days")); err != nil {
			return exit.Error(exit.Usage, err, "%s", err)
		}
	}

	_ = s.rem.Reset("audit")
	out.Print(ctx, "Auditing passwords for common flaws ...")

	t, err := s.Store.Tree(ctx)
	if err != nil {
		return exit.Error(exit.List, err, "failed to get store tree: %s", err)
	}

	if filter := cmd.Args().First(); filter != "" {
		subtree, err := t.FindFolder(filter)
		if err != nil {
			return exit.Error(exit.Unknown, err, "failed to find subtree: %s", err)
		}
		debug.Log("subtree for %q: %+v", filter, subtree)
		t = subtree
	}

	list := t.List(tree.INF)

	if len(list) < 1 {
		out.Printf(ctx, "No secrets found")

		return nil
	}

	nList, err := audit.FilteredList(ctx, s.Store)
	if err != nil {
		return exit.Error(exit.List, err, "failed to list secrets: %s", err)
	}
	// if a filter was given, restrict the audit to the matching subtree
	if filter := cmd.Args().First(); filter != "" {
		allowed := make(map[string]struct{}, len(list))
		for _, name := range list {
			allowed[name] = struct{}{}
		}
		filtered := make([]string, 0, len(nList))
		for _, name := range nList {
			if _, ok := allowed[name]; ok {
				filtered = append(filtered, name)
			}
		}
		nList = filtered
	}
	if len(nList) < len(list) {
		out.Warningf(ctx, "Excluding %d secrets based on .gopass-audit-ignore", len(list)-len(nList))
	}

	r, err := a.Batch(ctx, nList)
	if err != nil {
		return exit.Error(exit.Unknown, err, "failed to audit password store: %s", err)
	}

	if p := cmd.String("template"); p != "" && fsutil.IsFile(p) {
		r.Template = p
	}

	switch cmd.String("format") {
	case "html":
		return saveReport(ctx, r.RenderHTML, cmd.String("output-file"), "html")
	case "csv":
		return saveReport(ctx, r.RenderCSV, cmd.String("output-file"), "csv")
	case "json":
		return saveReport(ctx, r.RenderJSON, cmd.String("output-file"), "json")
	default:
		return printAuditReport(ctx, cmd, r)
	}
}

func printAuditReport(ctx context.Context, cmd *cli.Command, r *audit.Report) error {
	var err error
	if cmd.Bool("full") {
		debug.Log("Printing full report")
		err = r.PrintResults(ctx)
	}
	if cmd.Bool("summary") {
		debug.Log("Printing summary")

		nerr := r.PrintSummary(ctx)
		// do not overwrite err if it is already set
		if err == nil {
			err = nerr
		}
	}
	if !cmd.Bool("full") && !cmd.Bool("summary") {
		nerr := r.PrintSummary(ctx)
		if err == nil {
			err = nerr
		}
	}

	return err
}

func saveReport(ctx context.Context, f func(io.Writer) error, path, suffix string) error {
	if path == "" {
		out.Noticef(ctx, "No output filename given. Will use a random file name. Use `--output-file` to specify.")
	}

	fn, err := writeReport(f, path, suffix)
	if err != nil {
		return exit.Error(exit.Unknown, err, "failed to write report to %s: %s", fn, err)
	}

	out.Noticef(ctx, "Wrote report to %s", fn)

	return nil
}

func writeReport(f func(io.Writer) error, path, suffix string) (string, error) {
	if path == "" {
		return writeTempReport(f, suffix)
	}

	if suffix != "" && !strings.HasSuffix(path, "."+suffix) {
		path += "." + suffix
	}

	if err := rejectReportSymlink(path); err != nil {
		return path, err
	}

	fh, err := os.CreateTemp(filepath.Dir(path), ".gopass-report-*.tmp")
	if err != nil {
		return path, err
	}
	tmpName := fh.Name()
	committed := false
	defer func() {
		if !committed {
			_ = fh.Close()
			_ = os.Remove(tmpName)
		}
	}()

	if err := fh.Chmod(0o600); err != nil {
		return path, err
	}
	if err := f(fh); err != nil {
		return path, err
	}
	if err := fh.Sync(); err != nil {
		return path, err
	}
	if err := fh.Close(); err != nil {
		return path, err
	}

	if err := rejectReportSymlink(path); err != nil {
		return path, err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return path, err
	}
	committed = true

	return path, nil
}

func writeTempReport(f func(io.Writer) error, suffix string) (string, error) {
	pattern := "gopass-report-*"
	if suffix != "" {
		pattern = "gopass-report-*." + suffix
	}

	fh, err := os.CreateTemp("", pattern)
	if err != nil {
		return "", err
	}
	fn := fh.Name()

	if err := fh.Chmod(0o600); err != nil {
		_ = fh.Close()
		_ = os.Remove(fn)

		return fn, err
	}
	if err := f(fh); err != nil {
		_ = fh.Close()
		_ = os.Remove(fn)

		return fn, err
	}
	if err := fh.Close(); err != nil {
		_ = os.Remove(fn)

		return fn, err
	}

	return fn, nil
}

func rejectReportSymlink(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}

		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to overwrite symlink %s", path)
	}

	return nil
}
