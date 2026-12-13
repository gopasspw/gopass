package action

import (
	"context"
	"fmt"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"unicode"

	fishcomp "github.com/gopasspw/gopass/internal/completion/fish"
	zshcomp "github.com/gopasspw/gopass/internal/completion/zsh"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/tree"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/urfave/cli/v3"
)

var escapeRegExp = regexp.MustCompile(`('|"|\s|\(|\)|\<|\>|\&|\;|\#|\:|\\|\||\*|\?)`)

// bashEscape Escape special characters with `\`.
func bashEscape(s string) string {
	return escapeRegExp.ReplaceAllStringFunc(s, func(c string) string {
		if c == `\` {
			return `\\\\`
		}

		if c == `'` {
			return `\` + c
		}

		if c == `"` {
			return `\\\` + c
		}

		return `\\` + c
	})
}

// completable drops the names a shell can not complete: the completion
// protocol is line based and shells insert candidates verbatim.
func completable(names []string) []string {
	return slices.DeleteFunc(names, func(name string) bool {
		return strings.ContainsFunc(name, unicode.IsControl)
	})
}

// Complete prints a list of all password names to os.Stdout, for bash completion.
func (s *miscHandler) Complete(ctx context.Context, cmd *cli.Command) {
	ctx = ctxutil.WithGlobalFlags(ctx, cmd)
	_, err := s.Store.IsInitialized(ctx) // important to make sure the structs are not nil.
	if err != nil {
		out.Errorf(ctx, "Store not initialized: %s", err)

		return
	}
	list, err := s.Store.List(ctx, tree.INF)
	if err != nil {
		return
	}

	for _, v := range list {
		// The completion protocol is line based and shells insert candidates
		// verbatim, so a name with control characters can not be completed.
		if strings.ContainsFunc(v, unicode.IsControl) {
			continue
		}

		fmt.Fprintln(stdout, bashEscape(v))
	}
}

// CompletionOpenBSDKsh returns an OpenBSD ksh script used for auto completion.
func (s *miscHandler) CompletionOpenBSDKsh(a *cli.Command) error {
	out := `
function _gopass_setup_completion {
	typeset pass_list
	pass_list=$(gopass ls -f)
	# gopass ls -f emits one path per line. Preserve spaces and literal globs.
	typeset IFS='
'
	set -f
	set -A complete_gopass -- $pass_list %s
	case $1 in
		*f*) ;;
		*) set +f ;;
	esac
}
_gopass_setup_completion "$-"
unset -f _gopass_setup_completion
`

	if a == nil {
		return fmt.Errorf("can not parse command options")
	}

	opts := make([]string, 0, len(a.Commands))
	for _, opt := range a.Commands {
		opts = append(opts, opt.Name)
		if len(opt.Aliases) > 0 {
			opts = append(opts, strings.Join(opt.Aliases, " "))
		}
	}

	fmt.Fprintf(stdout, out, strings.Join(opts, " "))

	return nil
}

// CompletionBash returns a bash script used for auto completion.
func (s *miscHandler) CompletionBash(ctx context.Context, cmd *cli.Command) error {
	// This script is based on the bash_autocomplete script shipped with
	// github.com/urfave/cli/v3 (autocomplete/bash_autocomplete). Since the
	// urfave/cli v3 migration the completion output uses a "token:description"
	// format, e.g. "show:Display the content of a secret". Passing these lines
	// to compgen verbatim (as the previous script did) inserts the description
	// into the command line. The script below splits token and description,
	// completes only on the token and offers the description on the second TAB
	// (COMP_TYPE 63).
	//
	// Deviations from the upstream script:
	//
	//  - Secret names completed by the gopass ShellComplete hook can contain
	//    colons. They are emitted with the colon escaped ("websites\:github"),
	//    so the "token:description" split below only happens for the raw
	//    colons urfave/cli emits. The script removes the escapes again before
	//    it matches the candidates.
	//  - Candidates are matched against the current word in a loop. compgen -W
	//    would expand each candidate like shell input, and secret names are not
	//    shell input.
	//  - Bash inserts a candidate as it is and evaluates the line on Enter, so
	//    each candidate is quoted for the place it is inserted at, and the
	//    current word is compared without its quoting.
	//  - The completion output is captured with IFS restricted to newlines, so
	//    secret names containing spaces do not fall apart into several words.
	//  - The completion request is executed directly from the COMP_WORDS array
	//    instead of through eval, and it includes the word being completed when
	//    it starts with a dash, so urfave/cli can filter the flag suggestions
	//    server side.
	//  - No dependency on the bash-completion package: on a bare bash without
	//    _comp_initialize/_get_comp_words_by_ref the function falls back to the
	//    raw COMP_WORDS values.
	out := `__GPASS_INIT() {
  COMPREPLY=()
  if declare -f _comp_initialize >/dev/null 2>&1; then
    _comp_initialize "$@"
  elif declare -f _get_comp_words_by_ref >/dev/null 2>&1; then
    _get_comp_words_by_ref "$@" cur prev words cword
  else
    cur="${COMP_WORDS[COMP_CWORD]}"
    cword="${COMP_CWORD}"
  fi
}

__GPASS_TOKENS=()
__GPASS_DESCRIPTIONS=()

__GPASS_FIND_DESCRIPTION() {
  local candidate="$1"
  local i
  for i in "${!__GPASS_TOKENS[@]}"; do
    if [[ "${__GPASS_TOKENS[i]}" == "${candidate}" ]]; then
      printf '%s' "${__GPASS_DESCRIPTIONS[i]}"
      return 0
    fi
  done
  return 1
}

# Sets __GPASS_DEQUOTED to the word bash reads from "$1", without expanding
# anything in it, and __GPASS_QUOTE to the quote that is still open at its
# end, or to "inner" if that quote does not open the word.
__GPASS_DEQUOTE() {
  local word="$1" c i opened=0 dq='"' sq="'" bs='\' escapable=$'"$\\\x60'
  __GPASS_DEQUOTED=""
  __GPASS_QUOTE=""
  for (( i = 0; i < ${#word}; i++ )); do
    c="${word:i:1}"
    if [[ "${__GPASS_QUOTE}" == "${sq}" ]]; then
      if [[ "${c}" == "${sq}" ]]; then __GPASS_QUOTE=""; else __GPASS_DEQUOTED+="${c}"; fi
    elif [[ "${c}" == "${bs}" && ( -z "${__GPASS_QUOTE}" || "${escapable}" == *"${word:i+1:1}"* ) ]]; then
      (( i++ ))
      __GPASS_DEQUOTED+="${word:i:1}"
    elif [[ "${c}" == "${__GPASS_QUOTE}" ]]; then
      __GPASS_QUOTE=""
    elif [[ -z "${__GPASS_QUOTE}" && ( "${c}" == "${dq}" || "${c}" == "${sq}" ) ]]; then
      __GPASS_QUOTE="${c}"
      opened="${i}"
    else
      __GPASS_DEQUOTED+="${c}"
    fi
  done
  if [[ -n "${__GPASS_QUOTE}" && "${opened}" != 0 ]]; then
    __GPASS_QUOTE="inner"
  fi
}

# Sets __GPASS_QUOTED to "$1" as it must be typed after the open quote
# __GPASS_QUOTE, or without a quote, to be read as one literal word.
# Between double quotes only names that need no escaping are offered.
__GPASS_REQUOTE() {
  local sq="'" bs='\'
  __GPASS_QUOTED="$1"
  case "${__GPASS_QUOTE}" in
    "${sq}")
      __GPASS_QUOTED="${__GPASS_QUOTED//${sq}/${sq}${bs}${sq}${sq}}"
      ;;
    '"')
      ;;
    *)
      printf -v __GPASS_QUOTED '%q' "$1"
      ;;
  esac
}

_GPASS_BASH_AUTOCOMPLETE() {
  local cur opts
  COMPREPLY=()
  cur="${COMP_WORDS[COMP_CWORD]}"
  __GPASS_INIT -n "=:" || return

  # Keep IFS at newline so that candidates containing spaces stay in one word.
  local IFS=$'\n'

  if [[ "${cur}" == -* ]]; then
    opts=$( "${COMP_WORDS[@]:0:$COMP_CWORD}" "${cur}" --generate-shell-completion 2>/dev/null ) || opts=""
  else
    opts=$( "${COMP_WORDS[@]:0:$COMP_CWORD}" --generate-shell-completion 2>/dev/null ) || opts=""
  fi

  # The completion output uses "token:description" lines. Colons in secret
  # names arrive escaped as "\:" and are kept whole.
  __GPASS_TOKENS=()
  __GPASS_DESCRIPTIONS=()

  local line token description longest
  local quote='"' escaped_quote='\\"' placeholder=$'\x01'
  longest=0
  while IFS= read -r line; do
    # gopass escapes every special character with a doubled backslash
    # (see bashEscape): a secret named websites:github arrives as
    # websites\\:github. Halve the pairs first, so an escaped colon reads "\:".
    line="${line//\\\\/\\}"
    token="${line}"
    description=""
    if [[ "${line}" == *"\:"* ]]; then
      # Escaped colon: a secret name containing a colon. Keep it whole.
      token="${line}"
    elif [[ "${line}" == *:* ]]; then
      token="${line%%:*}"
      description="${line#*:}"
    fi

    # Remove the remaining escapes, so the secret is offered and inserted
    # as websites:github. A literal backslash is "\\" at this point.
    if [[ "${token}" == *"\\"* ]]; then
      token="${token//"${escaped_quote}"/${quote}}"
      token="${token//\\\\/${placeholder}}"
      token="${token//\\/}"
      token="${token//${placeholder}/\\}"
    fi

    if [[ -z "${token}" ]]; then
      continue
    fi

    __GPASS_TOKENS+=("${token}")
    __GPASS_DESCRIPTIONS+=("${description}")
    (( ${#token} > longest )) && longest=${#token}
  done <<< "${opts}"

  # Candidates are plain names, so compare them with the word as bash reads it.
  __GPASS_DEQUOTE "${cur}"
  # Bash replaces the text after a quote that opens the word. A quote opened
  # further in is not completed.
  if [[ "${__GPASS_QUOTE}" == "inner" ]]; then
    return 0
  fi
  # Between double quotes a backslash does not stop history expansion, and
  # bash versions differ in how they build an escaped word. Names with one of
  # these characters are not offered there.
  local matches=() special=$'["$\\\\\x60!]'
  for token in "${__GPASS_TOKENS[@]}"; do
    if [[ "${__GPASS_QUOTE}" == '"' && "${token}" == *${special}* ]]; then
      continue
    fi
    if [[ "${token}" == "${__GPASS_DEQUOTED}"* ]]; then
      matches+=("${token}")
    fi
  done

  # COMP_TYPE 63: bash is listing matches (usually the second TAB). Show the
  # descriptions alongside the tokens.
  if [[ "${COMP_TYPE:-}" == "63" && ${#matches[@]} -gt 0 ]]; then
    local listed=()
    local candidate
    for candidate in "${matches[@]}"; do
      local desc
      desc="$(__GPASS_FIND_DESCRIPTION "${candidate}")"
      if [[ -n "${desc}" ]]; then
        local padded
        padded="$(printf '%-*s' "${longest}" "${candidate}")"
        listed+=("${padded}  --  ${desc}")
      else
        listed+=("${candidate}")
      fi
    done
    COMPREPLY=("${listed[@]}")
  else
    # Bash inserts a candidate as it is and reads the line again on Enter.
    # Quote each one, so that it stays one literal word.
    for token in "${matches[@]}"; do
      __GPASS_REQUOTE "${token}"
      COMPREPLY+=("${__GPASS_QUOTED}")
    done
  fi

  return 0
}

`
	out = strings.ReplaceAll(out, "__GPASS_INIT", "__"+s.Name+"_init_completion")
	out = strings.ReplaceAll(out, "_GPASS_BASH_AUTOCOMPLETE", "_"+s.Name+"_bash_autocomplete")
	out = strings.ReplaceAll(out, "__GPASS_TOKENS", "__"+s.Name+"_completion_tokens")
	out = strings.ReplaceAll(out, "__GPASS_DESCRIPTIONS", "__"+s.Name+"_completion_descriptions")
	out = strings.ReplaceAll(out, "__GPASS_FIND_DESCRIPTION", "__"+s.Name+"_find_description_for")
	out = strings.ReplaceAll(out, "__GPASS_DEQUOTED", "__"+s.Name+"_completion_dequoted")
	out = strings.ReplaceAll(out, "__GPASS_DEQUOTE", "__"+s.Name+"_dequote")
	out = strings.ReplaceAll(out, "__GPASS_QUOTED", "__"+s.Name+"_completion_quoted")
	out = strings.ReplaceAll(out, "__GPASS_QUOTE", "__"+s.Name+"_completion_quote")
	out = strings.ReplaceAll(out, "__GPASS_REQUOTE", "__"+s.Name+"_requote")
	out += "complete -F _" + s.Name + "_bash_autocomplete " + s.Name
	if runtime.GOOS == "windows" {
		out += "\ncomplete -F _" + s.Name + "_bash_autocomplete " + s.Name + ".exe"
	}
	fmt.Fprintln(stdout, out)

	return nil
}

// CompletionFish returns an autocompletion script for fish.
func (s *miscHandler) CompletionFish(a *cli.Command) error {
	if a == nil {
		return fmt.Errorf("app is nil")
	}
	comp, err := fishcomp.GetCompletion(a)
	if err != nil {
		return err
	}

	fmt.Fprintln(stdout, comp)

	return nil
}

// CompletionZSH returns a zsh completion script.
func (s *miscHandler) CompletionZSH(a *cli.Command) error {
	comp, err := zshcomp.GetCompletion(a)
	if err != nil {
		return err
	}

	fmt.Fprintln(stdout, comp)

	return nil
}
