//go:build ignore

// This program generates pwrules_gen.go. It can be invoked by running
// go generate.
package main

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"text/template"
	"time"

	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/pwgen/pwrules"
)

const (
	// Pin upstream apple/password-manager-resources to an immutable commit SHA.
	upstreamCommit     = "c82a0d0e1cc137568ba49e79a214a936c3d5bcb3"
	upstreamRawBaseURL = "https://raw.githubusercontent.com/apple/password-manager-resources/"
	upstreamHeadAPIURL = "https://api.github.com/repos/apple/password-manager-resources/commits/main"
	aliasRelPath       = "/quirks/shared-credentials.json"
	changeRelPath      = "/quirks/change-password-URLs.json"
	rulesRelPath       = "/quirks/password-rules.json"
	licenseRelPath     = "/LICENSE.md"
	dataDir            = "data"
	aliasFile          = "shared-credentials.json"
	changeFile         = "change-password-URLs.json"
	rulesFile          = "password-rules.json"
	licenseFile        = "LICENSE.md"
	maxResponseBytes   = 16 << 20 // 16 MiB
)

var commitSHARegex = regexp.MustCompile(`^[0-9a-f]{40}$`)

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

func resolveLatestCommit() (string, error) {
	req, err := http.NewRequest(http.MethodGet, upstreamHeadAPIURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github.sha")
	req.Header.Set("User-Agent", "gopass-pwrules-gen")

	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("unexpected HTTP status %s fetching %s", resp.Status, upstreamHeadAPIURL)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 128))
	if err != nil {
		return "", err
	}

	sha := strings.TrimSpace(string(body))
	if !commitSHARegex.MatchString(sha) {
		return "", fmt.Errorf("invalid commit SHA %q from %s", sha, upstreamHeadAPIURL)
	}

	return sha, nil
}

func updatePinnedCommit(oldSHA, newSHA string) error {
	if oldSHA == newSHA {
		return nil
	}

	src, err := os.ReadFile("gen.go")
	if err != nil {
		return err
	}

	oldLine := fmt.Sprintf("upstreamCommit      = %q", oldSHA)
	newLine := fmt.Sprintf("upstreamCommit      = %q", newSHA)
	updated := strings.Replace(string(src), oldLine, newLine, 1)
	if updated == string(src) {
		// Handle arbitrary whitespace alignment from gofmt/gofumpt.
		re := regexp.MustCompile(`(?m)^(\s*upstreamCommit\s*=\s*)"` + regexp.QuoteMeta(oldSHA) + `"$`)
		updated = re.ReplaceAllString(string(src), `${1}"`+newSHA+`"`)
	}
	if updated == string(src) {
		return fmt.Errorf("failed to update upstreamCommit in gen.go")
	}

	return os.WriteFile("gen.go", []byte(updated), 0o644)
}

func fetchUpstreamData(commit string) error {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}

	baseURL := upstreamRawBaseURL + commit
	files := []struct {
		name string
		url  string
	}{
		{aliasFile, baseURL + aliasRelPath},
		{changeFile, baseURL + changeRelPath},
		{rulesFile, baseURL + rulesRelPath},
		{licenseFile, baseURL + licenseRelPath},
	}

	for _, f := range files {
		data, err := fetchURL(f.url)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dataDir, f.name), data, 0o644); err != nil {
			return err
		}
	}

	return nil
}

func readDataFile(name string) ([]byte, error) {
	f, err := os.Open(filepath.Join(dataDir, name))
	if err != nil {
		return nil, err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxResponseBytes {
		return nil, fmt.Errorf("file %s exceeds maximum size of %d bytes", name, maxResponseBytes)
	}

	return data, nil
}

func main() {
	fetch := flag.Bool("fetch", false, "fetch upstream JSON inputs at the pinned upstreamCommit into data/ before generating")
	update := flag.Bool("update", false, "resolve the latest apple/password-manager-resources commit, update upstreamCommit in gen.go, fetch into data/, and regenerate")
	flag.Parse()

	commit := upstreamCommit
	if *update {
		latest, err := resolveLatestCommit()
		if err != nil {
			panic(err)
		}
		if err := fetchUpstreamData(latest); err != nil {
			panic(err)
		}
		if err := updatePinnedCommit(commit, latest); err != nil {
			panic(err)
		}
		commit = latest
	} else if *fetch {
		if err := fetchUpstreamData(commit); err != nil {
			panic(err)
		}
	}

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
	baseURL := upstreamRawBaseURL + commit

	if err := pkgTpl.Execute(f, struct {
		Timestamp time.Time
		URLs      []string
		Aliases   map[string][]string
		Changes   map[string]string
		Rules     map[string]pwrules.Rule
	}{
		Timestamp: time.Now().UTC(),
		URLs: []string{
			baseURL + aliasRelPath,
			baseURL + changeRelPath,
			baseURL + rulesRelPath,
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
	data, err := readDataFile(aliasFile)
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
	data, err := readDataFile(changeFile)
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
		data, err := readDataFile(rulesFile)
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
// using vendored data from pkg/pwgen/pwrules/data/
// (Copyright 2020 - 2026 Apple Inc., MIT License; see data/LICENSE.md),
// originally fetched from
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
