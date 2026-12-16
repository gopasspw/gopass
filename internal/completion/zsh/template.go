package zsh

// see http://zsh.sourceforge.net/Doc/Release/Completion-System.html
var zshTemplate = `{{ $prog := .Name }}#compdef {{ $prog }}

_{{ $prog }} () {
    local cmd
    if (( CURRENT > 2)); then
	cmd=${words[2]}
	curcontext="${curcontext%:*:*}:{{ $prog }}-$cmd"
	(( CURRENT-- ))
	shift words
	case "${cmd}" in
{{- range .Commands }}
	  {{ .Name }}{{ range .Aliases }}|{{ . }}{{ end }})
	      {{- if .Commands }}
	      local -a subcommands
	      subcommands=({{ range .Commands }}
	      "{{ .Name }}:{{ .Usage }}"{{ end }}
	      )
	      _describe -t commands "{{ $prog }} {{ .Name }}" subcommands
	      {{- end }}
	      {{ if .Flags }}_arguments :{{ range .Flags }} "{{ . | formatFlag }}"{{ end }}{{ end }}
	      {{ if or (eq .Name "insert") (eq .Name "generate")  (eq .Name "list") }}_{{ $prog }}_complete_folders{{ end }}
	      {{ if or (eq .Name "copy") (eq .Name "move") (eq .Name "delete") (eq .Name "show") (eq .Name "edit") (eq .Name "insert") (eq .Name "generate") (eq .Name "otp") }}_{{ $prog }}_complete_passwords{{ end }}
	      ;;
{{- end }}
	  *)
	      _{{ $prog }}_complete_passwords
	      ;;
	esac
    else
	local -a subcommands
	subcommands=({{ range .Commands }}
	  "{{ .Name }}:{{ .Usage }}"{{ end }}
	)
	_describe -t command '{{ $prog }}' subcommands
	_arguments : {{ range .Flags }}"{{ . | formatFlag }}" {{ end }}
	_{{ $prog }}_complete_passwords
    fi
}

_{{ $prog }}_complete_keys () {
    local -a expl keys
    keys=(${(f)"$(gpg2 --list-secret-keys --with-colons 2> /dev/null | cut -d : -f 10 | sort -u | sed '/^$/d')"})
    (( ${#keys} )) && _wanted gpg-keys expl 'gpg keys' compadd -a -- keys
}

_{{ $prog }}_complete_passwords () {
    local -a expl passwords
    _arguments : \
	"--clip[Copy the first line of the secret into the clipboard]"
    passwords=(${(f)"$({{ $prog }} ls --flat)"})
    (( ${#passwords} )) && _wanted passwords expl 'passwords' compadd -a -- passwords
}

_{{ $prog }}_complete_folders () {
    local -a folders
    folders=(${(f)"$({{ $prog }} ls --folders --flat)"})
    folders=("${(@)folders//\\/\\\\}")
    folders=("${(@)folders//:/\\:}")
    (( ${#folders} )) && _describe -t folders "folders" folders -qS /
}

compdef _{{ $prog }} {{ $prog }}`
