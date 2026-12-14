package debug

import (
	"fmt"
	"io"
	"log"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
)

type filterRule struct {
	pattern string
	include bool
}

// v is a verbosity level.
type v int

var (
	// Stdout is exported for tests.
	Stdout io.Writer = os.Stdout
	// Stderr is exported for tests.
	Stderr io.Writer = os.Stderr
	// LogWriter is exposed for consuming extra command output, if needed.
	LogWriter io.Writer = io.Discard

	optsMu   sync.RWMutex
	stderrMu sync.Mutex
	enabled  atomic.Bool
	exitFunc = os.Exit
)

var opts struct {
	logger     *log.Logger
	funcs      []filterRule
	files      []filterRule
	logFile    *os.File
	logSecrets bool
	verbosity  int
	pid        int
}

func init() {
	initDebug()
}

// V returns a logger at the given verbosity level.
// The higher the number, the more verbose the logging.
func V(n int) v {
	return v(n)
}

// ParseLogSecrets parses a GOPASS_DEBUG_LOG_SECRETS environment variable value
// strictly, returning true only for "1" or "true" (case-insensitive, trimmed).
func ParseLogSecrets(val string) bool {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "1", "true":
		return true
	default:
		return false
	}
}

// IsLogSecretsEnabled reports whether logging of secret values is currently enabled.
func IsLogSecretsEnabled() bool {
	optsMu.RLock()
	defer optsMu.RUnlock()

	return opts.logSecrets
}

// Reinit re-reads debug environment variables and reinitializes the debug logger.
// This is primarily intended for tests.
func Reinit() bool {
	return initDebug()
}

func initDebug() bool {
	optsMu.Lock()
	defer optsMu.Unlock()

	if opts.logFile != nil {
		_ = opts.logFile.Close()
		opts.logFile = nil
	}

	opts.verbosity = 0
	opts.logSecrets = false
	opts.logger = nil
	opts.funcs = nil
	opts.files = nil

	if l := os.Getenv("GOPASS_DEBUG_VERBOSE"); l != "" {
		if iv, err := strconv.Atoi(l); err == nil {
			opts.verbosity = iv
		}
	}

	if os.Getenv("GOPASS_DEBUG") == "" && os.Getenv("GOPASS_DEBUG_LOG") == "" {
		LogWriter = io.Discard
		enabled.Store(false)

		return false
	}

	// Strictly require explicit opt-in ("1" or "true") so values like "0",
	// "false", "FALSE", "no", or "off" never enable secret logging.
	opts.logSecrets = ParseLogSecrets(os.Getenv("GOPASS_DEBUG_LOG_SECRETS"))
	opts.pid = os.Getpid()

	initDebugLogger()
	initDebugTags()

	enabled.Store(true)

	return true
}

func initDebugLogger() {
	debugfile := os.Getenv("GOPASS_DEBUG_LOG")
	if debugfile == "" {
		opts.logger = log.New(os.Stderr, "", log.Ldate|log.Lmicroseconds)
		LogWriter = os.Stderr

		return
	}

	f, err := openLogFile(debugfile)
	if err != nil {
		stderrMu.Lock()
		fmt.Fprintf(Stderr, "unable to open debug log file %v: %v\n", debugfile, err)
		stderrMu.Unlock()
		exitFunc(2)

		return
	}

	opts.logFile = f
	opts.logger = log.New(f, "", log.Ldate|log.Lmicroseconds)
	LogWriter = f
}

func parseFilter(envname string, pad func(string) string) []filterRule {
	env := os.Getenv(envname)
	if env == "" {
		return nil
	}

	var rules []filterRule
	for fn := range strings.SplitSeq(env, ",") {
		raw := strings.TrimSpace(fn)
		if raw == "" {
			continue
		}

		val := true
		switch raw[0] {
		case '-':
			val = false
			raw = strings.TrimSpace(raw[1:])
		case '+':
			val = true
			raw = strings.TrimSpace(raw[1:])
		}
		if raw == "" {
			continue
		}

		t := pad(raw)

		// test pattern
		_, err := path.Match(t, "")
		if err != nil {
			stderrMu.Lock()
			fmt.Fprintf(Stderr, "error: invalid pattern %q: %v\n", t, err)
			stderrMu.Unlock()
			exitFunc(5)

			return nil
		}

		rules = append(rules, filterRule{
			pattern: t,
			include: val,
		})
	}

	return rules
}

func padFunc(s string) string {
	if s == "all" {
		return s
	}

	return s
}

func padFile(s string) string {
	if s == "all" {
		return s
	}

	if !strings.Contains(s, "/") {
		s = "*/" + s
	}

	if !strings.Contains(s, ":") {
		s += ":*"
	}

	return s
}

func initDebugTags() {
	opts.funcs = parseFilter("GOPASS_DEBUG_FUNCS", padFunc)
	opts.files = parseFilter("GOPASS_DEBUG_FILES", padFile)
}

func getPosition(offset int) (fn, dir, file string, line int) { //nolint:nonamedreturns
	pc, file, line, ok := runtime.Caller(3 + offset)
	if !ok {
		return "", "", "", 0
	}

	dirname := filepath.Base(filepath.Dir(file))
	filename := filepath.Base(file)

	f := runtime.FuncForPC(pc)

	return path.Base(f.Name()), dirname, filename, line
}

func checkFilter(rules []filterRule, key string) bool {
	if len(rules) == 0 {
		return false
	}

	matched := false
	result := false
	allMatched := false
	allResult := false

	for _, r := range rules {
		if r.pattern == "all" {
			allMatched = true
			allResult = r.include

			continue
		}

		if r.pattern == key {
			matched = true
			result = r.include

			continue
		}

		if m, _ := path.Match(r.pattern, key); m {
			matched = true
			result = r.include
		}
	}

	if matched {
		return result
	}

	if allMatched {
		return allResult
	}

	return false
}

// Log logs a statement to Stderr (unless filtered) and the
// debug log file (if enabled), but only if the verbosity
// level is greater or equal to the given level.
//
// This is a no-op if the verbosity level is not high enough.
func (n v) Log(f string, args ...any) {
	if !enabled.Load() {
		return
	}
	doLog(int(n), 0, f, args...)
}

// Log logs a statement to Stderr (unless filtered) and the
// debug log file (if enabled).
//
// This is a no-op if debugging is not enabled.
func Log(f string, args ...any) {
	if !enabled.Load() {
		return
	}
	doLog(0, 0, f, args...)
}

// LogN logs a statement to Stderr (unless filtered) and the
// debug log file (if enabled). The offset will be applied to
// the runtime position.
//
// This is a no-op if debugging is not enabled.
func LogN(offset int, f string, args ...any) {
	if !enabled.Load() {
		return
	}
	doLog(0, offset, f, args...)
}

// escape makes control characters in a log message visible, so that logged
// values can neither start a new record nor drive the terminal.
func escape(msg string) string {
	if !strings.ContainsFunc(msg, unicode.IsControl) {
		return msg
	}

	var sb strings.Builder
	for _, r := range msg {
		if unicode.IsControl(r) {
			sb.WriteString(strings.Trim(strconv.QuoteRune(r), "'"))

			continue
		}
		sb.WriteRune(r)
	}

	return sb.String()
}

func doLog(verbosity, offset int, f string, args ...any) {
	optsMu.RLock()
	curVerbosity := opts.verbosity
	logSecrets := opts.logSecrets
	pid := opts.pid
	logger := opts.logger
	files := opts.files
	funcs := opts.funcs
	optsMu.RUnlock()

	// if the log message is too verbose for the requested verbosity level, skip it
	if verbosity > curVerbosity {
		return
	}

	fn, dir, file, line := getPosition(offset)

	type Shortener interface {
		Str() string
	}

	type Safer interface {
		SafeStr() string
	}

	argsi := make([]any, len(args))
	for i, item := range args {
		argsi[i] = item
		if secreter, ok := item.(Safer); ok && !logSecrets {
			argsi[i] = secreter.SafeStr()

			continue
		}

		if shortener, ok := item.(Shortener); ok {
			argsi[i] = shortener.Str()
		}
	}

	pos := fmt.Sprintf("%s/%s:%d", dir, file, line)

	msg := fmt.Sprintf("%d\t%-20s\t%-20s\t%s\n", pid, pos, fn, escape(fmt.Sprintf(strings.TrimSuffix(f, "\n"), argsi...)))

	dbgprint := func() {
		stderrMu.Lock()
		fmt.Fprint(Stderr, msg)
		stderrMu.Unlock()
	}

	if logger != nil {
		logger.Print(msg)
	}

	filename := fmt.Sprintf("%s/%s:%d", dir, file, line)
	if checkFilter(files, filename) {
		dbgprint()

		return
	}

	if checkFilter(funcs, fn) {
		dbgprint()
	}
}

// IsEnabled returns true if debug logging was enabled.
// This is useful to avoid expensive computations if debugging is not enabled.
func IsEnabled() bool {
	return enabled.Load()
}
