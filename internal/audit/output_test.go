package audit

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"testing"
	"time"

	"github.com/fatih/color"
	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHTML(t *testing.T) {
	r := newReport()

	r.AddPassword("foo", "bar")
	r.SetAge("foo", time.Hour)
	r.AddFinding("foo", "duplicate", "found duplicates", "warning")
	r.AddFinding("foo", "hibp-api", "found match on HIBP", "warning")

	sr := r.Finalize()
	out := &bytes.Buffer{}
	require.NoError(t, sr.RenderHTML(out))
	today := time.Now().UTC().Format("2006-01-02")
	assert.Equal(t, fmt.Sprintf(`<!DOCTYPE html>
<html lang="en">
  <head>
  <meta charset="utf-8">
  <meta http-equiv="X-UA-Compatible" content="IE=edge">
  <meta name="viewport" content="width=device-width, initial-scale=1.0">
  <title>gopass audit report generated on %s</title>
  <style>
#findings {
  font-family: Arial, Helvetica, sans-serif;
  border-collapse: collapse;
  width: 100%%;
}
#findings td, #findings th {
  border: 1px solid #ddd;
  padding: 8px;
}
#findings tr:nth-child(even){
  background-color: #f3f3f3;
}
#findings tr:hover {
  background-color: #ddd;
}
#findings th {
  padding-top: 12px;
  padding-bottom: 12px;
  text-align: left;
  background-color: #03995D;
  color: white;
}
  </style>
</head>
<body>

Audited 1 secrets in 0s on %s.<br />

<table id="findings">
  <thead>
  <th>Secret</th>

<th>duplicate</th>

<th>hibp-api</th>

  </thead>
  <tr>
    <td>foo</td>
    <td class="warning">
        <div title="found duplicates">found duplicates</div>
    </td>
    <td class="warning">
        <div title="found match on HIBP">found match on HIBP</div>
    </td>
  </tr>
</table>
</body>
</html>
`, today, today), out.String())
}

func TestHTMLEscapesNames(t *testing.T) {
	r := newReport()

	name := `a<img src=x onerror=alert(1)>`
	r.SetAge(name, time.Hour)
	r.AddFinding(name, "dup<b>", `same as "><script>alert(2)</script>`, `x" onmouseover="alert(3)`)

	buf := &bytes.Buffer{}
	require.NoError(t, r.Finalize().RenderHTML(buf))

	html := buf.String()
	assert.Contains(t, html, "<td>a&lt;img src=x onerror=alert(1)&gt;</td>")
	assert.Contains(t, html, "<th>dup&lt;b&gt;</th>")
	assert.NotContains(t, html, "<img")
	assert.NotContains(t, html, "<script")
	assert.NotContains(t, html, `" onmouseover="`)
}

func TestCSVNeutralizesFormulas(t *testing.T) {
	r := newReport()

	for _, name := range []string{"=cmd|' /C calc'!A0", "+1", "-1", "@SUM(A1)", "plain", "a=b"} {
		r.SetAge(name, time.Hour)
	}
	r.AddFinding("plain", "duplicate", "=HYPERLINK(\"http://example.org\")", "warning")

	buf := &bytes.Buffer{}
	require.NoError(t, r.Finalize().RenderCSV(buf))

	recs, err := csv.NewReader(buf).ReadAll()
	require.NoError(t, err)

	got := map[string]string{}
	for _, rec := range recs {
		got[rec[0]] = rec[2]
	}
	assert.Equal(t, map[string]string{
		"'=cmd|' /C calc'!A0": "ok",
		"'+1":                 "ok",
		"'-1":                 "ok",
		"'@SUM(A1)":           "ok",
		"a=b":                 "ok",
		"plain":               "'=HYPERLINK(\"http://example.org\")",
	}, got)
}

func TestPrintResultsStripsControlCharacters(t *testing.T) {
	r := newReport()

	r.SetAge("a\x1b[1A\x1b[2Kb", time.Hour)
	r.AddFinding("a\x1b[1A\x1b[2Kb", "dup\x1b", "same as c\rd", "warning")

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	ctx := out.WithWriter(config.NewContextInMemory(), stdout, stderr)
	color.NoColor = true

	sr := r.Finalize()
	require.Error(t, sr.PrintResults(ctx))
	require.Error(t, sr.PrintSummary(ctx))

	assert.Contains(t, stderr.String(), "a[1A[2Kb (age: ")
	assert.Contains(t, stderr.String(), "dup: same as cd. ")
	assert.Contains(t, stdout.String(), "- a[1A[2Kb\n")
	assert.NotContains(t, stdout.String()+stderr.String(), "\x1b")
}

func TestPrintResultsAndSummarySanitizeTerminalEscapes(t *testing.T) {
	r := newReport()
	evilName := "sec/\x1b]52;c;cHduZWQ=\x07\u202ename"
	evilMsg := "bad \x1b[31mmsg\x07\u2066"
	r.AddPassword(evilName, "weak")
	r.SetAge(evilName, time.Hour)
	r.AddFinding(evilName, "crunchy", evilMsg, "warning")

	sr := r.Finalize()

	var outBuf, errBuf bytes.Buffer
	ctx := out.WithWriter(t.Context(), &outBuf, &errBuf)
	_ = sr.PrintResults(ctx)
	_ = sr.PrintSummary(ctx)

	combined := outBuf.String() + errBuf.String()
	assert.NotContains(t, combined, "\x1b")
	assert.NotContains(t, combined, "\x07")
	assert.NotContains(t, combined, "\u202e")
	assert.NotContains(t, combined, "\u2066")
	assert.Contains(t, combined, "sec/")
}
