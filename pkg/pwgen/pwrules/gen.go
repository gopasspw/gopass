//go:build ignore

// This program generates pwrules_gen.go. It can be invoked by running
// go generate.
package main

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"text/template"
	"time"

	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/pwgen/pwrules"
)

const (
	// Pin upstream apple/password-manager-resources to an immutable commit SHA.
	upstreamCommit   = "82b90762ce918ccdc736a6d0631d696f3520df98"
	aliasURL         = "https://raw.githubusercontent.com/apple/password-manager-resources/" + upstreamCommit + "/quirks/shared-credentials.json"
	changeURL        = "https://raw.githubusercontent.com/apple/password-manager-resources/" + upstreamCommit + "/quirks/change-password-URLs.json"
	rulesURL         = "https://raw.githubusercontent.com/apple/password-manager-resources/" + upstreamCommit + "/quirks/password-rules.json"
	maxResponseBytes = 16 << 20 // 16 MiB
)

var httpClient = &http.Client{
	Timeout: 30 * time.Second,
	Transport: &http.Transport{
		Proxy:           http.ProxyFromEnvironment,
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
	},
}

func fetchURL(url string) ([]byte, error) {
	resp, err := httpClient.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected HTTP status %s fetching %s", resp.Status, url)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxResponseBytes {
		return nil, fmt.Errorf("response from %s exceeds maximum size of %d bytes", url, maxResponseBytes)
	}

	return data, nil
}

func main() {
	aliases, err := fetchAliases()
	if err != nil {
		panic(err)
	}
	changes, err := fetchChangeURLs()
	if err != nil {
		panic(err)
	}
	jsonRules, err := fetchRules()
	if err != nil {
		panic(err)
	}

	f, err := os.Create("pwrules_gen.go")
	if err != nil {
		panic(err)
	}

	rules := parseRules(jsonRules)

	if err := pkgTpl.Execute(f, struct {
		Timestamp time.Time
		URLs      []string
		Aliases   map[string][]string
		Changes   map[string]string
		Rules     map[string]pwrules.Rule
	}{
		Timestamp: time.Now().UTC(),
		URLs: []string{
			aliasURL,
			changeURL,
			rulesURL,
		},
		Aliases: aliases,
		Changes: changes,
		Rules:   rules,
	}); err != nil {
		_ = f.Close()
		panic(err)
	}

	if err := f.Close(); err != nil {
		panic(err)
	}
}

type aliasRule struct {
	Shared                 []string `json:"shared"`
	From                   []string `json:"from"`
	To                     []string `json:"to"`
	FromDomainsAreObsolete bool     `json:"fromDomainsAreObsolete"`
}

func fetchAliases() (map[string][]string, error) {
	data, err := fetchURL(aliasURL)
	if err != nil {
		return nil, err
	}
	var ja []aliasRule
	if err := json.Unmarshal(data, &ja); err != nil {
		return nil, err
	}
	aliases := make(map[string][]string, len(ja))
	for _, as := range ja {
		for _, a := range as.Shared {
			aliases[a] = as.Shared
		}
		if len(as.Shared) > 0 {
			continue
		}

		for _, f := range as.From {
			aliases[f] = as.To
		}
	}
	return aliases, nil
}

func fetchChangeURLs() (map[string]string, error) {
	data, err := fetchURL(changeURL)
	if err != nil {
		return nil, err
	}
	var change map[string]string
	if err := json.Unmarshal(data, &change); err != nil {
		return nil, err
	}
	return change, nil
}

type jsonRule struct {
	Exact bool   `json:"exact-domain-match-only"`
	Rules string `json:"password-rules"`
}

func fetchRules() (map[string]jsonRule, error) {
	var src io.Reader
	if fn := os.Getenv("PWGEN_RULES_FILE"); fn != "" {
		f, err := os.Open(fn)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		src = io.LimitReader(f, maxResponseBytes)
	} else {
		data, err := fetchURL(rulesURL)
		if err != nil {
			return nil, err
		}
		src = bytes.NewReader(data)
	}

	var jr map[string]jsonRule
	if err := json.NewDecoder(&cleaningReader{src: src, ign: map[string]int{}}).Decode(&jr); err != nil {
		return nil, err
	}
	return jr, nil
}

type cleaningReader struct {
	src io.Reader
	rdr io.Reader
	ign map[string]int // map of domains to ignore, value is number of lines to skip
}

func (c *cleaningReader) init() error {
	if c.rdr != nil {
		return nil
	}
	// no need to do anything if the ignore list is empty
	if len(c.ign) < 1 {
		fmt.Println("ignore list is empty")
		c.rdr = c.src
		return nil
	}

	var buf bytes.Buffer
	scanner := bufio.NewScanner(c.src)
	for scanner.Scan() {
		line := scanner.Text()
		skip := 0
		// skip two broken entries. this is a terrible hack because
		// the JSON is not valid.
		for needle, numSkip := range c.ign {
			want := fmt.Sprintf("\"%s\":", needle)
			if strings.Contains(line, want) {
				debug.Log("skipping %d lines after %s\n", numSkip, needle)
				skip = numSkip
			}
		}
		// the broken entries are three lines each. the first was already consumed
		// above, so we need to skip the next two lines to consume all of it.
		for i := 0; i < skip; i++ {
			scanner.Scan()
			debug.Log("Skipped line: %s\n", scanner.Text())
		}
		if skip > 0 {
			continue
		}
		buf.WriteString(line)
	}
	c.rdr = bytes.NewReader(buf.Bytes())
	return nil
}

func (c *cleaningReader) Read(p []byte) (n int, err error) {
	if err := c.init(); err != nil {
		return 0, err
	}
	return c.rdr.Read(p)
}

func parseRules(jr map[string]jsonRule) map[string]pwrules.Rule {
	rules := make(map[string]pwrules.Rule, len(jr))
	for domain, jr := range jr {
		r := pwrules.ParseRule(jr.Rules)
		r.Exact = jr.Exact
		rules[domain] = r
	}
	return rules
}

// cf. https://blog.carlmjohnson.net/post/2016-11-27-how-to-use-go-generate/
var pkgTpl = template.Must(template.New("").Funcs(template.FuncMap{
	"trimPrefix": func(prefix, s string) string { return strings.TrimPrefix(s, prefix) },
}).Parse(`// Code generated by go generate gen.go. DO NOT EDIT.
// This package was generated by go generate gen.go at
// {{ .Timestamp }}
// using data from
// {{- range .URLs }}
// {{ . }}
// {{- end }}
package pwrules

var genAliases = map[string][]string{
{{- range $key, $value := .Aliases }}
	{{ printf "%q" $key }}: {
	{{- range $value }}
		{{ printf "%q" . }},
	{{- end }}
	},
{{- end }}
}

var genChange = map[string]string{
{{- range $key, $value := .Changes }}
	{{ printf "%q" $key }}: {{ printf "%q" $value }},
{{- end }}
}

var genRules = map[string]Rule{
{{- range $key, $value := .Rules }}
	{{ printf "%q" $key }}: {{ printf "%#v" $value | trimPrefix "pwrules." }},
{{- end }}
}

`))
