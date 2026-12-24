package action

import (
	"fmt"
	"strconv"

	"github.com/gopasspw/gopass/internal/backend"
	"github.com/gopasspw/gopass/pkg/debug"
	"github.com/gopasspw/gopass/pkg/otp"
	"github.com/gopasspw/gopass/pkg/pair"
	"github.com/gopasspw/gopass/pkg/set"
	"github.com/urfave/cli/v3"
)

// OptionalInt is a flag value that acts as a boolean when no value is given,
// but accepts an integer via the = syntax (e.g. -c=2).
type OptionalInt struct {
	IsPresent bool
	Value     int
	HasValue  bool
}

func (o *OptionalInt) Set(s string) error {
	if s == "false" {
		o.IsPresent = false

		return nil
	}

	o.IsPresent = true
	if s == "true" {
		o.HasValue = false

		return nil
	}

	v, err := strconv.Atoi(s)
	if err != nil {
		return fmt.Errorf("invalid line number: %q", s)
	}

	if v < 0 {
		return fmt.Errorf("line number must be non-negative: %d", v)
	}

	o.Value = v
	o.HasValue = true

	return nil
}

func (o *OptionalInt) String() string {
	if o == nil || !o.IsPresent {
		return ""
	}

	if !o.HasValue {
		return "true"
	}

	return strconv.Itoa(o.Value)
}

func (o *OptionalInt) IsBoolFlag() bool { return true }

func (o *OptionalInt) Get() any { return o }

// ShowFlags returns the flags for the show command.
// Exported to re-use in main for the default command.
func ShowFlags() []cli.Flag {
	return []cli.Flag{
		&cli.BoolFlag{
			Name:  "renew-expired",
			Usage: "Prompt privately for a replacement token and future expiry when reading an expired entry",
		},
		&cli.BoolFlag{
			Name:    "yes",
			Aliases: []string{"y"},
			Usage:   "Always answer yes to yes/no questions",
		},
		&cli.GenericFlag{
			Name:    "clip",
			Aliases: []string{"c"},
			Usage:   "Copy the password value into the clipboard. Use -c=N to copy line N (0-indexed)",
			Value:   &OptionalInt{},
		},
		&cli.BoolFlag{
			Name:    "alsoclip",
			Aliases: []string{"C"},
			Usage:   "Copy the password and show everything",
		},
		&cli.BoolFlag{
			Name:  "qr",
			Usage: "Print the password as a QR Code",
		},
		&cli.BoolFlag{
			Name:  "qrbody",
			Usage: "Print the body as a QR Code",
		},
		&cli.BoolFlag{
			Name:    "unsafe",
			Aliases: []string{"u", "f"}, // -f is deprecated, but we keep it for backward compatibility.
			Usage:   "Display unsafe content (e.g. the password) even if safecontent is enabled",
		},
		&cli.BoolFlag{
			Name:    "safe",
			Aliases: []string{"s"},
			Usage:   "Do not display unsafe content (e.g. the password) even if safecontent is disabled",
		},
		&cli.BoolFlag{
			Name:    "password",
			Aliases: []string{"o"},
			Usage:   "Display only the password. Takes precedence over all other flags.",
		},
		&cli.StringFlag{
			Name:    "revision",
			Aliases: []string{"r"},
			Usage:   "Show a past revision. Does NOT support RCS specific shortcuts. Use exact revision or -<N> to select the Nth oldest revision of this entry.",
		},
		&cli.BoolFlag{
			Name:    "noparsing",
			Aliases: []string{"n"},
			Usage:   "Do not parse the output.",
		},
		&cli.BoolFlag{
			Name:  "nofuzzysearch",
			Usage: "Do not start fuzzy search when an entry is not found",
		},
		&cli.BoolFlag{
			Name:  "nosync",
			Usage: "Disable auto-sync",
		},
		&cli.StringFlag{
			Name:  "chars",
			Usage: "Print specific characters from the secret",
		},
	}
}

// GetCommands returns the cli commands exported by this module.
// It also includes any commands provided by the crypto and storage backends.
func (s *Action) GetCommands() []*cli.Command {
	cmds := []*cli.Command{
		{
			Name:        "alias",
			Usage:       "Print domain aliases",
			Description: "Print defined domain aliases.",
			Action:      s.AliasesPrint,
		},
		{
			Name:      "audit",
			Usage:     "Decrypt all secrets and scan for weak or leaked passwords",
			ArgsUsage: "[filter]",
			Description: "" +
				"This command decrypts all secrets and checks for common flaws and (optionally) " +
				"against a list of previously leaked passwords.",
			Before: s.IsInitialized,
			Action: s.Audit,
			Flags: []cli.Flag{
				&cli.IntFlag{
					Name:  "expiry-days",
					Usage: "Check explicit expire metadata; warn for expired secrets and those expiring within this many days (0 checks only expired secrets)",
				},
				&cli.StringFlag{
					Name:  "format",
					Usage: "Output format. text, csv, html or json. Default: text",
					Value: "text",
				},
				&cli.StringFlag{
					Name:    "output-file",
					Aliases: []string{"o"},
					Usage:   "Output filename. Used for csv and html",
				},
				&cli.StringFlag{
					Name:  "template",
					Usage: "HTML template. If not set use the built-in default.",
				},
				&cli.BoolFlag{
					Name:  "full",
					Usage: "Print full details of all findings. Default: false",
				},
				&cli.BoolFlag{
					Name:  "summary",
					Usage: "Print a summary of the audit results. Default: true (print summary)",
					Value: true,
				},
			},
		},
		{
			Name:      "cat",
			Usage:     "Decode and print content of a binary secret to stdout, or encode and insert from stdin",
			ArgsUsage: "[secret]",
			Description: "" +
				"This command is similar to the way cat works on the command line. " +
				"It can either be used to retrieve the decoded content of a secret " +
				"similar to 'cat file' or vice versa to encode the content from STDIN " +
				"to a secret.",
			Before:        s.IsInitialized,
			Action:        s.Cat,
			ShellComplete: s.Complete,
		},
		{
			Name:      "clone",
			Usage:     "Clone a password store from a git repository",
			ArgsUsage: "[git-repo] [mount-point]",
			Description: "" +
				"This command clones an existing password store from a git remote to " +
				"a local password store. Can be either used to initialize a new root store " +
				"or to add a new mounted sub-store. " +
				"" +
				"Needs at least one argument (git URL) to clone from. " +
				"Accepts a second argument (mount location) to clone and mount a sub-store, e.g. " +
				"'gopass clone git@example.com/store.git foo/bar'",
			Action: s.Clone,
			Flags: []cli.Flag{
				&cli.StringFlag{
					Name:  "path",
					Usage: "Path to clone the repo to",
				},
				&cli.StringFlag{
					Name:  "crypto",
					Usage: fmt.Sprintf("Select crypto backend %v", backend.CryptoRegistry.BackendNames()),
				},
				&cli.StringFlag{
					Name:  "storage",
					Usage: fmt.Sprintf("Select storage backend %v", set.Filter(backend.StorageRegistry.BackendNames(), "fs")),
				},
				&cli.BoolFlag{
					Name:  "check-keys",
					Usage: "Check for valid decryption keys. Generate new keys if none are found.",
					Value: true,
				},
			},
		},
		{
			Name:      "config",
			Usage:     "Display and edit the configuration file",
			ArgsUsage: "[key [value]]",
			Description: "" +
				"This command allows for easy printing and editing of the configuration. " +
				"Without argument, the entire config is printed. " +
				"With a single argument, a single key can be printed. " +
				"With two arguments a setting specified by key can be set to value. " +
				"Use --unset or the unset subcommand to remove a key.",
			Action: s.Config,
			Flags: []cli.Flag{
				&cli.StringFlag{
					Name:  "store",
					Usage: "Set options to a specific store",
				},
				&cli.BoolFlag{
					Name:  "unset",
					Usage: "Unset the given configuration key",
					Local: true,
				},
			},
			Commands: []*cli.Command{
				{
					Name:      "unset",
					Usage:     "Unset a configuration key",
					ArgsUsage: "<key>",
					Description: "" +
						"Remove a configuration key from the per-user configuration, " +
						"or from a store's local configuration when --store is given.",
					Action:        s.ConfigUnset,
					ShellComplete: s.ConfigComplete,
				},
			},
			ShellComplete: s.ConfigComplete,
		},
		{
			Name:        "convert",
			Usage:       "Convert a store to different backends",
			Description: "Convert a store to a different set of backends",
			Action:      s.Convert,
			Before:      s.IsInitialized,
			Hidden:      true,
			Flags: []cli.Flag{
				&cli.StringFlag{
					Name:  "store",
					Usage: "Specify which store to convert",
				},
				&cli.BoolFlag{
					Name:  "move",
					Usage: "Replace the store with the converted copy and keep the original as <path>-backup",
				},
				&cli.StringFlag{
					Name:  "crypto",
					Usage: fmt.Sprintf("Which crypto backend? %v", backend.CryptoRegistry.BackendNames()),
				},
				&cli.StringFlag{
					Name:  "storage",
					Usage: fmt.Sprintf("Which storage backend? %v", backend.StorageRegistry.BackendNames()),
				},
			},
		},
		{
			Name:      "copy",
			Aliases:   []string{"cp"},
			Usage:     "Copy secrets from one location to another",
			ArgsUsage: "[from] [to]",
			Description: "" +
				"This command copies an existing secret in the store to another location. " +
				"This also works across different sub-stores. If the source is a directory it will " +
				"automatically copy recursively. In that case, the source directory is re-created " +
				"at the destination if no trailing slash is found, otherwise the contents are " +
				"flattened (similar to rsync).",
			Before:        s.IsInitialized,
			Action:        s.Copy,
			ShellComplete: s.Complete,
			Flags: []cli.Flag{
				&cli.BoolFlag{
					Name:    "force",
					Aliases: []string{"f"},
					Usage:   "Force to copy the secret and overwrite existing one",
				},
				&cli.StringFlag{
					Name:    "commit-message",
					Aliases: []string{"m"},
					Usage:   "Set the commit message",
				},
				&cli.BoolFlag{
					Name:    "interactive-commit",
					Aliases: []string{"i"},
					Usage:   "Open an editor for the commit message",
				},
			},
		},
		{
			Name:      "create",
			Aliases:   []string{"new"},
			Usage:     "Easy creation of new secrets",
			ArgsUsage: "[secret]",
			Description: "" +
				"This command starts a wizard to aid in creation of new secrets.",
			Before: s.IsInitialized,
			Action: s.Create,
			Flags: []cli.Flag{
				&cli.StringFlag{
					Name:    "store",
					Aliases: []string{"s"},
					Usage:   "Which store to use",
				},
				&cli.BoolFlag{
					Name:    "force",
					Aliases: []string{"f"},
					Usage:   "Force path selection",
				},
			},
		},
		{
			Name:      "delete",
			Usage:     "Remove one or many secrets from the store",
			ArgsUsage: "[secret [key]]",
			Description: "" +
				"This command removes secrets. It can work recursively on folders. " +
				"Recursing across stores is purposefully not supported.",
			Aliases:       []string{"remove", "rm"},
			Before:        s.IsInitialized,
			Action:        s.Delete,
			ShellComplete: s.Complete,
			Flags: []cli.Flag{
				&cli.BoolFlag{
					Name:    "recursive",
					Aliases: []string{"r"},
					Usage:   "Recursive delete files and folders",
				},
				&cli.BoolFlag{
					Name:    "force",
					Aliases: []string{"f"},
					Usage:   "Force to delete the secret",
				},
				&cli.StringFlag{
					Name:    "commit-message",
					Aliases: []string{"m"},
					Usage:   "Set the commit message",
				},
				&cli.BoolFlag{
					Name:    "interactive-commit",
					Aliases: []string{"i"},
					Usage:   "Open an editor for the commit message",
				},
			},
		},
		{
			Name:   "doctor",
			Usage:  "Check your gopass installation for common issues",
			Before: s.IsInitialized,
			Action: s.Doctor,
			Description: "Runs a series of diagnostic checks on the gopass installation: " +
				"binary dependencies, git configuration, store permissions, " +
				"recipient key validity, and git remote connectivity. " +
				"Exits with a non-zero status if any check fails.",
			Flags: []cli.Flag{
				&cli.BoolFlag{
					Name:    "verbose",
					Aliases: []string{"v"},
					Usage:   "Show passing checks in addition to warnings and errors",
				},
				&cli.BoolFlag{
					Name:  "recipients",
					Usage: "Run a detailed recipient consistency diagnostic (canonical IDs, missing keys, .public-keys/ status)",
				},
			},
		},
		{
			Name:      "edit",
			Usage:     "Edit new or existing secrets",
			ArgsUsage: "[secret]",
			Description: "" +
				"Use this command to insert a new secret or edit an existing one using " +
				"your $EDITOR. It will attempt to create a secure temporary directory " +
				"for storing your secret while the editor is accessing it. Please make " +
				"sure your editor doesn't leak sensitive data to other locations while " +
				"editing.\n" +
				"Note: If $EDITOR is not set we will try 'editor'. If that's not available " +
				"either we fall back to 'vi'. Consider using 'update-alternatives --config editor " +
				"to change the defaults.",
			Before:        s.IsInitialized,
			Action:        s.Edit,
			Aliases:       []string{"set"},
			ShellComplete: s.Complete,
			Flags: []cli.Flag{
				&cli.StringFlag{
					Name:    "editor",
					Aliases: []string{"e"},
					Usage:   "Use this editor binary",
				},
				&cli.BoolFlag{
					Name:  "force",
					Usage: "Force overwriting and encrypting even if none of your local keys is among the recipients",
				},
				&cli.BoolFlag{
					Name:    "create",
					Aliases: []string{"c"},
					Usage:   "Create a new secret if none found",
				},
				&cli.StringFlag{
					Name:    "commit-message",
					Aliases: []string{"m"},
					Usage:   "Set the commit message",
				},
				&cli.BoolFlag{
					Name:    "interactive-commit",
					Aliases: []string{"i"},
					Usage:   "Open an editor for the commit message",
				},
			},
		},
		{
			Name:          "env",
			Usage:         "Run a subprocess with a pre-populated environment",
			ArgsUsage:     "[secret] [command and args...]",
			Description:   "This command runs a sub process with the environment populated from the keys of a secret.",
			Before:        s.IsInitialized,
			Action:        s.Env,
			ShellComplete: s.Complete,
			Flags: []cli.Flag{
				&cli.BoolFlag{
					Name:    "keep-case",
					Aliases: []string{"kc"},
					Value:   false,
					Usage:   "Do not capitalize the environment variable and instead retain the original capitalization",
				},
				&cli.BoolFlag{
					Name:  "stdin",
					Value: false,
					Usage: "Pipe the secret's password to the subprocess's stdin instead of setting an environment variable",
				},
				&cli.BoolFlag{
					Name:  "file",
					Value: false,
					Usage: "Write each secret to a ramdisk temp file and export KEY_FILE=/path instead of KEY=value",
				},
				&cli.BoolFlag{
					Name:  "exec",
					Value: false,
					Usage: "Replace the current process with the subprocess via exec(3) rather than spawning a child process (not supported on Windows)",
				},
				&cli.BoolFlag{
					Name:  "allow-reserved",
					Value: false,
					Usage: "Allow entries to set variables that change how programs load and run code, such as PATH, LD_PRELOAD or BASH_ENV",
				},
			},
		},
		{
			Name:      "find",
			Usage:     "Search for secrets",
			ArgsUsage: "<pattern>",
			Description: "" +
				"This command will first attempt a simple pattern match on the name of the " +
				"secret.  If there is an exact match it will be shown directly; if there are " +
				"multiple matches, a selection will be shown.",
			Before:        s.IsInitialized,
			Action:        s.Find,
			Aliases:       []string{"search"},
			ShellComplete: s.Complete,
			Flags: []cli.Flag{
				&cli.BoolFlag{
					Name:    "unsafe",
					Aliases: []string{"u"},
					Usage:   "In the case of an exact match, display the password even if safecontent is enabled",
				},
				&cli.BoolFlag{
					Name:    "regex",
					Aliases: []string{"r"},
					Usage:   "Interpret pattern as regular expression",
				},
				&cli.BoolFlag{
					Name:    "json",
					Aliases: []string{"j"},
					Usage:   "Output matches as JSON array",
				},
			},
		},
		{
			Name:      "fsck",
			Usage:     "Check store integrity, clean up artifacts and possibly re-write secrets",
			ArgsUsage: "[filter]",
			Description: "" +
				"Check the integrity of the given sub-store or all stores if none are specified. " +
				"Will automatically fix all issues found, i.e. it will change permissions, re-write secrets and remove outdated configs.",
			Before:        s.IsInitialized,
			Action:        s.Fsck,
			ShellComplete: s.MountsComplete,
			Flags: []cli.Flag{
				&cli.BoolFlag{
					Name:  "decrypt",
					Usage: "Decrypt and reencrypt during fsck.",
				},
				&cli.StringFlag{
					Name:  "store",
					Usage: "Limit fsck to this mount point",
				},
			},
		},
		{
			Name:      "fscopy",
			Usage:     "Copy files from or to the password store",
			ArgsUsage: "[from] [to]",
			Description: "" +
				"This command either reads a file from the filesystem and writes the " +
				"encoded and encrypted version in the store or it decrypts and decodes " +
				"a secret and writes the result to a file. Either source or destination " +
				"must be a file and the other one a secret. If you want the source to " +
				"be securely removed after copying, use 'gopass fsmove'",
			Before:        s.IsInitialized,
			Action:        s.BinaryCopy,
			ShellComplete: s.Complete,
			Flags: []cli.Flag{
				&cli.BoolFlag{
					Name:    "force",
					Aliases: []string{"f"},
					Usage:   "Force copying even if source or destination is inside the password store",
				},
			},
		},
		{
			Name:      "fsmove",
			Usage:     "Move files from or to the password store",
			ArgsUsage: "[from] [to]",
			Description: "" +
				"This command either reads a file from the filesystem and writes the " +
				"encoded and encrypted version in the store or it decrypts and decodes " +
				"a secret and writes the result to a file. Either source or destination " +
				"must be a file and the other one a secret. The source will be wiped " +
				"from disk or from the store after it has been copied successfully " +
				"and validated. If you don't want the source to be removed use " +
				"'gopass fscopy'",
			Before:        s.IsInitialized,
			Action:        s.BinaryMove,
			ShellComplete: s.Complete,
			Flags: []cli.Flag{
				&cli.BoolFlag{
					Name:    "force",
					Aliases: []string{"f"},
					Usage:   "Force moving even if source or destination is inside the password store",
				},
			},
		},
		{
			Name:      "generate",
			Usage:     "Generate a new password",
			ArgsUsage: "[secret [key [length]|length]]",
			Description: "" +
				"Dialog to generate a new password and write it into a new or existing secret. " +
				"By default, the new password will replace the first line of an existing secret (or create a new one).",
			Before:        s.IsInitialized,
			Action:        s.Generate,
			ShellComplete: s.CompleteGenerate,
			Flags: []cli.Flag{
				&cli.BoolFlag{
					Name:    "clip",
					Aliases: []string{"c"},
					Usage:   "Copy the generated password to the clipboard",
				},
				&cli.BoolFlag{
					Name:    "print",
					Aliases: []string{"p"},
					Usage:   "Print the generated password to the terminal",
				},
				&cli.BoolFlag{
					Name:    "force",
					Aliases: []string{"f"},
					Usage:   "Force to overwrite existing password",
				},
				&cli.BoolFlag{
					Name:    "edit",
					Aliases: []string{"e"},
					Usage:   "Open secret for editing after generating a password",
				},
				&cli.BoolFlag{
					Name:    "symbols",
					Aliases: []string{"s"},
					Usage:   "Use symbols in the password",
				},
				&cli.StringFlag{
					Name:    "generator",
					Aliases: []string{"g"},
					Usage:   "Choose a password generator, use one of: cryptic, memorable, xkcd or external. Default: cryptic",
				},
				&cli.BoolFlag{
					Name:  "strict",
					Usage: "Require strict character class rules",
				},
				&cli.BoolFlag{
					Name:  "force-regen",
					Usage: "Force full re-generation, incl. evaluation of templates. Will overwrite the entire secret!",
				},
				&cli.StringFlag{
					Name:    "xkcd-sep",
					Aliases: []string{"sep", "xkcdsep"},
					Usage:   "Word separator for generated XKCD passwords. If no separator is specified, the words are combined without spaces/separator and the first character of words is capitalised.",
					Value:   "",
				},
				&cli.StringFlag{
					Name:    "xkcd-lang",
					Aliases: []string{"lang", "xkcdlang"},
					Usage:   "Language to generate XKCD password from, currently only en (english, default) or de are supported",
					Value:   "en",
				},
				&cli.BoolFlag{
					Name:    "xkcd-capitalize",
					Aliases: []string{"xkcdcapitalize"},
					Usage:   "Capitalize first letter of each word in the generated XKCD password",
				},
				&cli.BoolFlag{
					Name:    "xkcd-numbers",
					Aliases: []string{"xkcdnumbers"},
					Usage:   "Add a random number to the end of the generated XKCD password",
				},
				&cli.StringFlag{
					Name:    "commit-message",
					Aliases: []string{"m"},
					Usage:   "Set the commit message",
				},
				&cli.BoolFlag{
					Name:    "interactive-commit",
					Aliases: []string{"i"},
					Usage:   "Open an editor for the commit message",
				},
			},
		},
		{
			Name:      "grep",
			Usage:     "Search for secrets files containing search-string when decrypted.",
			ArgsUsage: "[needle]",
			Description: "" +
				"This command decrypts all secrets and performs a pattern matching on the " +
				"content.",
			Before: s.IsInitialized,
			Action: s.Grep,
			Flags: []cli.Flag{
				&cli.BoolFlag{
					Name:    "regexp",
					Aliases: []string{"r"},
					Usage:   "Interpret pattern as RE2 regular expression",
				},
			},
		},
		{
			Name:      "gui",
			Usage:     "Launch the gopass desktop GUI",
			ArgsUsage: "[-- <gopass-gui args>...]",
			Description: "" +
				"Launches the companion gopass-gui desktop application if installed on PATH. " +
				"Pass --quick to open the quick-search picker directly.",
			Action: s.GUI,
			Hidden: true, // This command is hidden until the gopass-gui application is considered stable.
			Flags: []cli.Flag{
				&cli.BoolFlag{
					Name:  "quick",
					Usage: "Open the quick-search picker directly",
				},
			},
		},
		{
			Name:      "history",
			Usage:     "Show password history",
			ArgsUsage: "[secret]",
			Aliases:   []string{"hist"},
			Description: "" +
				"Display the change history for a secret",
			Before:        s.IsInitialized,
			Action:        s.History,
			ShellComplete: s.Complete,
			Flags: []cli.Flag{
				&cli.BoolFlag{
					Name:    "password",
					Aliases: []string{"p"},
					Usage:   "Include passwords in output",
				},
			},
		},
		{
			Name:      "init",
			Usage:     "Initialize new password store.",
			ArgsUsage: "[gpg-id]",
			Description: "" +
				"Initialize new password storage and use gpg-id for encryption.",
			Action: s.Init,
			Flags: []cli.Flag{
				&cli.StringFlag{
					Name:    "path",
					Aliases: []string{"p"},
					Usage:   "Set the sub-store path to operate on",
				},
				&cli.StringFlag{
					Name:    "store",
					Aliases: []string{"s"},
					Usage:   "Set the name of the sub-store",
				},
				&cli.StringFlag{
					Name:  "crypto",
					Usage: fmt.Sprintf("Select crypto backend %v", backend.CryptoRegistry.BackendNames()),
					Value: "gpgcli",
				},
				&cli.StringFlag{
					Name:  "storage",
					Usage: fmt.Sprintf("Select storage backend %v", backend.StorageRegistry.BackendNames()),
					Value: "gitfs",
				},
			},
		},
		{
			Name:      "insert",
			Usage:     "Insert a new secret",
			ArgsUsage: "[secret]",
			Description: "" +
				"Insert a new secret. Optionally, echo the secret back to the console during entry. " +
				"Or, optionally, the entry may be multiline. " +
				"Prompt before overwriting existing secret unless forced.",
			Before:        s.IsInitialized,
			Action:        s.Insert,
			ShellComplete: s.Complete,
			Flags: []cli.Flag{
				&cli.BoolFlag{
					Name:    "echo",
					Aliases: []string{"e"},
					Usage:   "Display secret while typing",
				},
				&cli.BoolFlag{
					Name:    "multiline",
					Aliases: []string{"m"},
					Usage:   "Insert using $EDITOR",
				},
				&cli.BoolFlag{
					Name:    "force",
					Aliases: []string{"f"},
					Usage:   "Overwrite any existing secret and do not prompt to confirm recipients",
				},
				&cli.BoolFlag{
					Name:    "append",
					Aliases: []string{"a"},
					Usage:   "Append data read from STDIN to existing data",
				},
				&cli.StringFlag{
					Name:  "commit-message",
					Usage: "Set the commit message",
				},
				&cli.BoolFlag{
					Name:    "interactive-commit",
					Aliases: []string{"i"},
					Usage:   "Open an editor for the commit message",
				},
			},
		},
		{
			Name:      "link",
			Usage:     "Create a symlink",
			ArgsUsage: "[from] [to]",
			Description: "" +
				"This command creates a symlink from one entry in a mounted store to another entry. " +
				"Important: Does not cross mounts!",
			Aliases:       []string{"ln", "symlink"},
			Hidden:        true,
			Before:        s.IsInitialized,
			Action:        s.Link,
			ShellComplete: s.Complete,
		},
		{
			Name:      "list",
			Usage:     "List existing secrets",
			ArgsUsage: "[prefix]",
			Description: "" +
				"This command will list all existing secrets. Provide a folder prefix to list " +
				"only certain subfolders of the store.",
			Aliases:       []string{"ls"},
			Before:        s.IsInitialized,
			Action:        s.List,
			ShellComplete: s.Complete,
			Flags: []cli.Flag{
				&cli.IntFlag{
					Name:    "limit",
					Aliases: []string{"l"},
					Usage:   "Display no more than this many levels of the tree",
				},
				&cli.BoolFlag{
					Name:    "flat",
					Aliases: []string{"f"},
					Usage:   "Print a flat list",
				},
				&cli.BoolFlag{
					Name:    "folders",
					Aliases: []string{"d"},
					Usage:   "Print a flat list of folders",
				},
				&cli.BoolFlag{
					Name:    "strip-prefix",
					Aliases: []string{"s"},
					Usage:   "Strip this prefix from filtered entries",
				},
				&cli.BoolFlag{
					Name:    "json",
					Aliases: []string{"j"},
					Usage:   "Output as JSON array",
				},
			},
		},
		{
			Name:      "merge",
			Usage:     "Merge multiple secrets into one",
			ArgsUsage: "[to] [from]...",
			Description: "" +
				"This command implements a merge workflow to help deduplicate " +
				"secrets. It requires exactly one destination (may already exist) " +
				"and at least one source (must exist, can be multiple). gopass will " +
				"then merge all entries into one, drop into an editor, save the result " +
				"and remove all merged entries.",
			Before:        s.IsInitialized,
			Action:        s.Merge,
			ShellComplete: s.Complete,
			Flags: []cli.Flag{
				&cli.BoolFlag{
					Name:    "delete",
					Aliases: []string{"d"},
					Usage:   "Remove merged entries",
					Value:   true,
				},
				&cli.BoolFlag{
					Name:    "force",
					Aliases: []string{"f"},
					Usage:   "Skip editor, merge entries unattended",
				},
			},
		},
		{
			Name:      "move",
			Aliases:   []string{"mv"},
			Usage:     "Move secrets from one location to another",
			ArgsUsage: "[from] [to]",
			Description: "" +
				"This command moves a secret from one path to another. This also works " +
				"across different sub-stores. If the source is a directory, the source directory " +
				"is re-created at the destination if no trailing slash is found, otherwise the " +
				"contents are flattened (similar to rsync).",
			Before:        s.IsInitialized,
			Action:        s.Move,
			ShellComplete: s.Complete,
			Flags: []cli.Flag{
				&cli.BoolFlag{
					Name:    "force",
					Aliases: []string{"f"},
					Usage:   "Force to move the secret and overwrite existing one",
				},
				&cli.StringFlag{
					Name:    "commit-message",
					Aliases: []string{"m"},
					Usage:   "Set the commit message",
				},
				&cli.BoolFlag{
					Name:    "interactive-commit",
					Aliases: []string{"i"},
					Usage:   "Open an editor for the commit message",
				},
			},
		},
		{
			Name:  "mounts",
			Usage: "Edit mounted stores",
			Description: "" +
				"This command displays all mounted password stores. It offers several " +
				"subcommands to create or remove mounts.",
			Before: s.IsInitialized,
			Action: s.MountsPrint,
			Flags: []cli.Flag{
				&cli.BoolFlag{
					Name:    "long",
					Aliases: []string{"l"},
					Usage:   "Show verbose mount details (storage backend, crypto backend, and recipient count)",
				},
			},
			Commands: []*cli.Command{
				{
					Name:    "add",
					Aliases: []string{"mount"},
					Usage:   "Mount a password store",
					Description: "" +
						"This command allows for mounting an existing or new password store " +
						"at any path in an existing root store." +
						"\n\n" +
						"For example: gopass mounts add /path/to/existing/store" +
						"\n" +
						"This will mount the store at /path/to/existing/store with the alias 'store'." +
						"\n\n" +
						"Or with a custom alias: gopass mounts add secondary-store /path/to/existing/store" +
						"\n\n" +
						"Learn more: https://github.com/gopasspw/gopass/blob/master/docs/commands/mounts.md",
					Before: s.IsInitialized,
					Action: s.MountAdd,
					Flags: []cli.Flag{
						&cli.BoolFlag{
							Name:    "create",
							Aliases: []string{"c"},
							Usage:   "Create a new store at this location",
						},
					},
				},
				{
					Name:    "remove",
					Aliases: []string{"rm", "unmount", "umount"},
					Usage:   "Umount an mounted password store",
					Description: "" +
						"This command allows to unmount an mounted password store. This will " +
						"only updated the configuration and not delete the password store.",
					Before:        s.IsInitialized,
					Action:        s.MountRemove,
					ShellComplete: s.MountsComplete,
				},
				{
					Name:    "versions",
					Aliases: []string{"version"},
					Usage:   "Display mount provider versions",
					Description: "" +
						"This command displays version information of important external " +
						"commands used by the configured password store mounts.",
					Before: s.IsInitialized,
					Action: s.MountsVersions,
				},
			},
		},
		{
			Name:      "otp",
			Usage:     "Generate time- or hmac-based tokens",
			ArgsUsage: "[secret]",
			Aliases:   []string{"totp", "hotp"},
			Description: "" +
				"Tries to parse an OTP URL (otpauth://). URL can be TOTP or HOTP. " +
				"The URL can be provided on its own line or on a key value line with a key named 'totp'.",
			Before:        s.IsInitialized,
			Action:        s.OTP,
			ShellComplete: s.Complete,
			Flags: append([]cli.Flag{
				&cli.BoolFlag{
					Name:    "alsoclip",
					Aliases: []string{"C"},
					Usage:   "Copy the time-based token and show it",
				},
				&cli.BoolFlag{
					Name:    "clip",
					Aliases: []string{"c"},
					Usage:   "Copy the time-based token into the clipboard",
				},
				&cli.StringFlag{
					Name:    "qr",
					Aliases: []string{"q"},
					Usage:   "Write QR code to FILE",
				},
				&cli.BoolFlag{
					Name:    "chained",
					Aliases: []string{"p"},
					Usage:   "chain the token to the password",
				},
				&cli.BoolFlag{
					Name:    "password",
					Aliases: []string{"o"},
					Usage:   "Only display the token",
				},
			}, otp.SnipFlags()...),
		},
		{
			Name:      "pair",
			Usage:     "Pair a mobile device offline via one-way QR code or file",
			ArgsUsage: "",
			Description: "" +
				"Pairs a mobile device with selected password store mounts completely offline " +
				"(zero desktop camera, zero listening TCP ports, zero relay servers).\n\n" +
				"In the default mode (Mode A), gopass generates fresh, dedicated, revocable " +
				"ephemeral mobile keypair(s) in RAM only, adds their public keys as recipients " +
				"to the selected mounts after explicit confirmation, seals the bundle under a " +
				"one-time transfer passphrase, and renders compact one-way QR frame(s) (or writes " +
				"a 0600 file with --out).\n\n" +
				"With --request <uri-or-file> (Mode B), gopass parses a device-generated " +
				"gopass-pair-req:// URI or .gopass-pair-req file, adds the device's public key(s) " +
				"after explicit confirmation, and seals a keyless response strictly to the device's " +
				"age public key.",
			Before: s.IsInitialized,
			Hidden: true, // This command is hidden until the gopass mobile app is considered stable.
			Action: s.Pair,
			Flags: []cli.Flag{
				&cli.StringFlag{
					Name:  "device",
					Usage: "Human-readable label for the paired device (Mode A)",
				},
				&cli.StringFlag{
					Name:  "mounts",
					Usage: "Comma-separated list of mount aliases to share (use 'root' for the root store)",
				},
				&cli.StringFlag{
					Name:  "ttl",
					Usage: "Expiry lifetime for the pairing bundle (e.g. 10m, 1h; max 24h)",
					Value: pair.DefaultTTL.String(),
				},
				&cli.StringFlag{
					Name:    "out",
					Aliases: []string{"o"},
					Usage:   "Write sealed .age ciphertext to FILE (0600) instead of rendering QR frames",
				},
				&cli.BoolFlag{
					Name:  "readonly",
					Usage: "Mark paired mounts as read-only on the mobile device",
				},
				&cli.BoolFlag{
					Name:  "no-qr",
					Usage: "Print raw GP1 pairing frame(s) instead of Unicode QR codes",
				},
				&cli.StringFlag{
					Name:  "request",
					Usage: "Mode B: gopass-pair-req:// URI or path to a .gopass-pair-req file",
				},
				&cli.BoolFlag{
					Name:  "ssh",
					Usage: "Mode A: generate a dedicated ephemeral Ed25519 SSH deploy key and print its public key to stderr",
				},
			},
		},
		{
			Name:      "passkey",
			Usage:     "Manage and use passkeys (WebAuthn credentials)",
			ArgsUsage: "[rp-id]",
			Aliases:   []string{"passkeys", "webauthn"},
			Description: "" +
				"This command manages passkeys, the credentials used to sign in to web sites " +
				"with WebAuthn. gopass acts as a software authenticator: the private key of a " +
				"passkey is kept in a secret below passkeys/<rp-id>/ and is synced with the " +
				"store. Without a subcommand the stored passkeys are listed.",
			Before: s.IsInitialized,
			Action: s.PasskeyList,
			Commands: []*cli.Command{
				{
					Name:      "list",
					Usage:     "List passkeys",
					ArgsUsage: "[rp-id]",
					Aliases:   []string{"ls"},
					Description: "" +
						"This command lists the stored passkeys, optionally limited to those " +
						"of one relying party. The secrets holding the passkeys are decrypted " +
						"to do so.",
					Before: s.IsInitialized,
					Action: s.PasskeyList,
				},
				{
					Name:      "create",
					Usage:     "Create a new passkey",
					ArgsUsage: "<rp-id> <user>",
					Aliases:   []string{"new", "register"},
					Description: "" +
						"This command creates a passkey for a user account at a relying party " +
						"and stores it in passkeys/<rp-id>/<user>. A passkey that is already " +
						"stored for the account is kept. The registration response, which " +
						"contains the public key, is printed as JSON.",
					Before: s.IsInitialized,
					Action: s.PasskeyCreate,
					Flags: []cli.Flag{
						&cli.StringFlag{
							Name:    "algorithm",
							Aliases: []string{"a"},
							Usage:   "Signature algorithm of the passkey. One of ES256, EdDSA or RS256",
							Value:   "ES256",
						},
						&cli.StringFlag{
							Name:    "display-name",
							Aliases: []string{"n"},
							Usage:   "Friendly name of the user account. Defaults to the user name",
						},
						&cli.StringFlag{
							Name:  "user-handle",
							Usage: "Identifier of the user account at the relying party, base64url encoded. Defaults to a random one",
						},
						&cli.StringFlag{
							Name:    "challenge",
							Aliases: []string{"c"},
							Usage:   "Challenge of the relying party, base64url encoded. Defaults to a random one",
						},
						&cli.StringFlag{
							Name:    "origin",
							Aliases: []string{"o"},
							Usage:   "Origin of the web page that requests the passkey. Defaults to https://<rp-id>",
						},
					},
				},
				{
					Name:      "assert",
					Usage:     "Sign in with a passkey",
					ArgsUsage: "<rp-id|secret>",
					Aliases:   []string{"get", "sign"},
					Description: "" +
						"This command signs the challenge of a relying party with a passkey " +
						"and prints the authentication response as JSON. The passkey is " +
						"selected by the ID of the relying party or by the name of the secret " +
						"holding it.",
					Before:        s.IsInitialized,
					Action:        s.PasskeyAssert,
					ShellComplete: s.Complete,
					Flags: []cli.Flag{
						&cli.StringFlag{
							Name:    "challenge",
							Aliases: []string{"c"},
							Usage:   "Challenge of the relying party, base64url encoded",
						},
						&cli.StringFlag{
							Name:    "origin",
							Aliases: []string{"o"},
							Usage:   "Origin of the web page that requests the assertion. Defaults to https://<rp-id>",
						},
						&cli.StringFlag{
							Name:  "credential",
							Usage: "ID of the passkey to use, base64url encoded. Needed if more than one matches",
						},
						&cli.StringFlag{
							Name:  "user-verification",
							Usage: "User verification requirement of the relying party. One of required, preferred or discouraged",
							Value: "preferred",
						},
					},
				},
				{
					Name:      "remove",
					Usage:     "Remove a passkey",
					ArgsUsage: "<rp-id|secret>",
					Aliases:   []string{"rm", "delete"},
					Description: "" +
						"This command removes a passkey from the secret holding it. The passkey is " +
						"selected by the ID of the relying party or by the name of the secret. " +
						"The secret and the other passkeys in it are kept. The relying party still " +
						"lists the passkey: remove it there as well.",
					Before:        s.IsInitialized,
					Action:        s.PasskeyRemove,
					ShellComplete: s.Complete,
					Flags: []cli.Flag{
						&cli.StringFlag{
							Name:  "credential",
							Usage: "ID of the passkey to remove, base64url encoded. Needed if more than one matches",
						},
						&cli.BoolFlag{
							Name:    "force",
							Aliases: []string{"f"},
							Usage:   "Remove the passkey without asking for confirmation",
						},
					},
				},
				{
					Name:      "import",
					Usage:     "Import passkeys from a Credential Exchange Format file",
					ArgsUsage: "<file>",
					Description: "" +
						"This command imports the passkeys of an unencrypted FIDO Credential " +
						"Exchange Format (CXF) JSON document, as exported by other credential " +
						"managers. Use - to read from standard input. Credentials of other " +
						"types in the document are ignored.",
					Before: s.IsInitialized,
					Action: s.PasskeyImport,
					Flags: []cli.Flag{
						&cli.BoolFlag{
							Name:  "overwrite",
							Usage: "Allow overwriting existing passkeys with conflicting key material or lower signature counters",
						},
					},
				},
				{
					Name:      "export",
					Usage:     "Export passkeys as a Credential Exchange Format file",
					ArgsUsage: "[rp-id]",
					Description: "" +
						"This command exports passkeys, optionally limited to those of one " +
						"relying party, as an unencrypted FIDO Credential Exchange Format (CXF) " +
						"JSON document. The document contains the private keys. Passkeys that " +
						"maintain a signature counter can not be exported.",
					Before: s.IsInitialized,
					Action: s.PasskeyExport,
					Flags: []cli.Flag{
						&cli.StringFlag{
							Name:    "output",
							Aliases: []string{"o"},
							Usage:   "Write the export to this file instead of standard output. The file must not exist",
						},
						&cli.BoolFlag{
							Name:    "force",
							Aliases: []string{"f"},
							Usage:   "Export unencrypted passkey private keys without asking for confirmation",
						},
					},
				},
			},
		},
		{
			Name:  "process",
			Usage: "Process a template file",
			Description: "" +
				"This command processes a template file. It will read the template file " +
				"and replace all variables with their values.",
			Before: s.IsInitialized,
			Action: s.Process,
			Flags: []cli.Flag{
				&cli.StringSliceFlag{
					Name:    "allow-path",
					Aliases: []string{"p"},
					Usage:   "Restrict template secret access to the given path prefix (repeatable). Required unless --allow-all is set.",
				},
				&cli.BoolFlag{
					Name:  "allow-all",
					Usage: "Allow template access to all secrets in the store (use only for trusted templates).",
				},
			},
		},
		{
			Name:      "pull",
			Usage:     "Pull a store from its remote",
			ArgsUsage: "[remote] [branch]",
			Description: "" +
				"Pull the selected store from its configured remote. " +
				"If no remote or branch is specified the storage backend defaults are used.",
			Before: s.IsInitialized,
			Action: s.RCSPull,
			Hidden: true,
			Flags: []cli.Flag{
				&cli.StringFlag{
					Name:    "store",
					Aliases: []string{"s"},
					Usage:   "Select the store to pull",
				},
			},
		},
		{
			Name:      "push",
			Usage:     "Push a store to its remote",
			ArgsUsage: "[remote] [branch]",
			Description: "" +
				"Push the selected store to its configured remote. " +
				"If no remote or branch is specified the storage backend defaults are used.",
			Before: s.IsInitialized,
			Action: s.RCSPush,
			Hidden: true,
			Flags: []cli.Flag{
				&cli.StringFlag{
					Name:    "store",
					Aliases: []string{"s"},
					Usage:   "Select the store to push",
				},
			},
		},
		{
			Name:      "rcs",
			Usage:     "Run a RCS command inside a password store",
			ArgsUsage: "[init|push|pull]",
			Description: "" +
				"If the password store is a git repository, execute a git command " +
				"specified by git-command-args.",
			Hidden: true,
			Commands: []*cli.Command{
				{
					Name:        "init",
					Usage:       "Init RCS repo",
					Description: "Create and initialize a new RCS repo in the store",
					Before:      s.IsInitialized,
					Action:      s.RCSInit,
					Flags: []cli.Flag{
						&cli.StringFlag{
							Name:  "store",
							Usage: "Store to operate on",
						},
						&cli.StringFlag{
							Name:    "name",
							Aliases: []string{"username"},
							Usage:   "Git Author Name",
						},
						&cli.StringFlag{
							Name:    "email",
							Aliases: []string{"useremail"},
							Usage:   "Git Author Email",
						},
						&cli.StringFlag{
							Name:  "storage",
							Usage: fmt.Sprintf("Select storage backend %v", set.Filter(backend.StorageRegistry.BackendNames(), "fs")),
							Value: "gitfs",
						},
					},
				},
				{
					Name:        "status",
					Usage:       "RCS status",
					Description: "Show the RCS status",
					Before:      s.IsInitialized,
					Action:      s.RCSStatus,
					Flags: []cli.Flag{
						&cli.StringFlag{
							Name:  "store",
							Usage: "Store to operate on",
						},
					},
				},
			},
		},
		{
			Name:  "recipients",
			Usage: "Edit recipient permissions",
			Description: "" +
				"This command displays all existing recipients for all mounted stores. " +
				"The subcommands allow adding or removing recipients.",
			Before: s.IsInitialized,
			Action: s.RecipientsPrint,
			Flags: []cli.Flag{
				&cli.BoolFlag{
					Name:  "pretty",
					Usage: "Pretty print recipients",
					Value: true,
				},
				&cli.BoolFlag{
					Name:    "json",
					Aliases: []string{"j"},
					Usage:   "Output recipients as JSON array",
				},
			},
			Commands: []*cli.Command{
				{
					Name:      "list",
					Usage:     "List recipients in a subtree",
					ArgsUsage: "[prefix]",
					Description: "List recipients below an optional prefix. " +
						"With no prefix, list all recipients.",
					Before: s.IsInitialized,
					Action: s.RecipientsList,
					Flags: []cli.Flag{
						&cli.BoolFlag{
							Name:  "pretty",
							Usage: "Pretty print recipients",
							Value: true,
						},
						&cli.BoolFlag{
							Name:    "json",
							Aliases: []string{"j"},
							Usage:   "Output recipients as JSON array",
						},
					},
				},
				{
					Name:    "ack",
					Aliases: []string{"acknowledge"},
					Usage:   "Update recipients.hash",
					Description: "" +
						"This command updates the value of recipients.hash. " +
						"This should only be run after manually validating any " +
						"changes to the recipients list. ",
					Before: s.IsInitialized,
					Action: s.RecipientsAck,
					Flags: []cli.Flag{
						&cli.StringFlag{
							Name:  "store",
							Usage: "Store to operate on",
						},
					},
				},
				{
					Name:    "canonicalize",
					Aliases: []string{"canon"},
					Usage:   "Canonicalize all recipient IDs in a store",
					Description: "" +
						"This command rewrites the .gpg-id file of the given store so that every " +
						"recipient ID is in its canonical (full-fingerprint) form. It also renames " +
						"the corresponding .public-keys/ files to match. This migration does not " +
						"require re-encryption but does rewrite the .gpg-id file and should be " +
						"run once on existing stores that use non-canonical IDs (e.g. email " +
						"addresses or short key IDs). After running this command, run " +
						"'gopass sync' to publish the changes.",
					Before: s.IsInitialized,
					Action: s.RecipientsCanonicalize,
					Flags: []cli.Flag{
						&cli.StringFlag{
							Name:  "store",
							Usage: "Store to operate on",
						},
					},
				},
				{
					Name:    "add",
					Aliases: []string{"authorize"},
					Usage:   "Add any number of Recipients to any store",
					Description: "" +
						"This command adds any number of recipients to any existing store. " +
						"If none are given it will display a list of usable public keys. " +
						"After adding the recipient to the list it will re-encrypt the whole " +
						"affected store to make sure the recipient has access to all existing " +
						"secrets.",
					Before: s.IsInitialized,
					Action: s.RecipientsAdd,
					Flags: []cli.Flag{
						&cli.StringFlag{
							Name:  "store",
							Usage: "Store to operate on",
						},
						&cli.BoolFlag{
							Name:  "force",
							Usage: "Force adding non-existing keys",
						},
					},
				},
				{
					Name:    "remove",
					Aliases: []string{"rm", "deauthorize"},
					Usage:   "Remove any number of Recipients from any store",
					Description: "" +
						"This command removes any number of recipients from any existing store. " +
						"If no recipients are provided, it will show a list of existing recipients " +
						"to choose from. It will refuse to remove the current user's key from the " +
						"store to avoid losing access. After removing the keys it will re-encrypt " +
						"all existing secrets. Please note that the removed recipients will still " +
						"be able to decrypt old revisions of the password store and any local " +
						"copies they might have. The only way to reliably remove a recipient is to " +
						"rotate all existing secrets.",
					Before:        s.IsInitialized,
					Action:        s.RecipientsRemove,
					ShellComplete: s.RecipientsComplete,
					Flags: []cli.Flag{
						&cli.StringFlag{
							Name:  "store",
							Usage: "Store to operate on",
						},
						&cli.BoolFlag{
							Name:  "force",
							Usage: "Force adding non-existing keys",
						},
					},
				},
				{
					Name:      "migrate-pqc",
					Aliases:   []string{"pqc"},
					Usage:     "Migrate a classical age store to post-quantum hybrid (MLKEM768-X25519) recipients",
					ArgsUsage: "[age1pq1... ...]",
					Description: "" +
						"Atomically replace classical age recipients (X25519, SSH, or classical plugins) " +
						"in an age store with post-quantum hybrid (MLKEM768-X25519) age1pq1... recipients " +
						"and re-encrypt all secrets.\n\n" +
						"If you do not yet have a local post-quantum age identity, gopass generates one " +
						"automatically while preserving your previous classical identity in your keyring " +
						"so existing secrets and Git history remain decryptable. Pass additional team or " +
						"device age1pq1... public keys as positional arguments.",
					Before: s.IsInitialized,
					Action: s.RecipientsMigratePQC,
					Flags: []cli.Flag{
						&cli.StringFlag{
							Name:  "store",
							Usage: "Store to operate on",
						},
						&cli.BoolFlag{
							Name:  "generate",
							Usage: "Always generate a new post-quantum hybrid age identity instead of reusing an existing local one",
						},
						&cli.BoolFlag{
							Name:  "force",
							Usage: "Force migration even if none of your local identities is among the target recipients",
						},
					},
				},
				{
					Name:    "update",
					Aliases: []string{"refresh"},
					Usage:   "Update public keys of recipients in the store",
					Description: "" +
						"This command re-exports the named recipients' (or your own) current " +
						"public keys from the local keyring into .public-keys/, overwriting " +
						"stale copies. Use this when you have extended an expired key or " +
						"added new subkeys, and want other team members to receive the " +
						"updated key on their next 'gopass sync'.\n\n" +
						"If no IDs are provided, your own key is updated.",
					Before: s.IsInitialized,
					Action: s.RecipientsUpdate,
					Flags: []cli.Flag{
						&cli.StringFlag{
							Name:  "store",
							Usage: "Store to operate on",
						},
					},
				},
			},
		},
		{
			Name:      "reorg",
			Usage:     "Reorganize a password store by editing a text file",
			ArgsUsage: "[prefix]",
			Description: "" +
				"This command lists all the secrets in a text file, line by line, and then opens it in an editor. " +
				"Once the user saves and leaves the editor, gopass will read the temp file, calculate the necessary moves and show a diff and a confirmation prompt. " +
				"Once the user acknowledges that it will reorganize the secrets and create a meaningful commit message.",
			Before:        s.IsInitialized,
			Action:        s.Reorg,
			ShellComplete: s.Complete,
		},
		{
			Name:  "setup",
			Usage: "Initialize a new password store",
			Description: "" +
				"This command is automatically invoked if gopass is started without any " +
				"existing password store. This command exists so users can be provided with " +
				"simple one-command setup instructions.",
			Action: s.Setup,
			Flags: []cli.Flag{
				&cli.StringFlag{
					Name:  "remote",
					Usage: "URL to a git remote, will attempt to join this team",
				},
				&cli.StringFlag{
					Name:    "team",
					Aliases: []string{"alias"}, // deprecated, kept for backward compatibility
					Usage:   "Name of the team to create or join (may contain slashes). Also used as the local mount point.",
				},
				&cli.BoolFlag{
					Name:    "create-team",
					Aliases: []string{"create"}, // deprecated, kept for backward compatibility
					Usage:   "Create a new team instead of joining an existing one (default: false, i.e. join an existing team)",
				},
				&cli.StringFlag{
					Name:  "name",
					Usage: "Firstname and Lastname for unattended GPG key generation",
				},
				&cli.StringFlag{
					Name:  "email",
					Usage: "EMail for unattended GPG key generation",
				},
				&cli.StringFlag{
					Name:  "crypto",
					Usage: fmt.Sprintf("Select crypto backend %v", backend.CryptoRegistry.BackendNames()),
				},
				&cli.StringFlag{
					Name:  "storage",
					Usage: fmt.Sprintf("Select storage backend %v", backend.StorageRegistry.BackendNames()),
				},
			},
		},
		{
			Name:      "show",
			Usage:     "Display the content of a secret",
			ArgsUsage: "[secret]",
			Description: "" +
				"Show an existing secret and optionally put its first line on the clipboard. " +
				"If put on the clipboard, it will be cleared after 45 seconds.",
			Before:        s.IsInitialized,
			Action:        s.Show,
			ShellComplete: s.Complete,
			Flags:         ShowFlags(),
		},
		{
			Name:      "sum",
			Usage:     "Compute the SHA256 checksum",
			ArgsUsage: "[secret]",
			Description: "" +
				"This command decodes an Base64 encoded secret and computes the SHA256 checksum " +
				"over the decoded data. This is useful to verify the integrity of an " +
				"inserted secret.",
			Aliases:       []string{"sha", "sha256"},
			Before:        s.IsInitialized,
			Action:        s.Sum,
			ShellComplete: s.Complete,
		},
		{
			Name:  "sync",
			Usage: "Sync all local stores with their remotes",
			Description: "" +
				"Sync all local stores with their git remotes, if any, and check " +
				"any possibly affected gpg keys.",
			Before: s.IsInitialized,
			Action: s.Sync,
			Flags: []cli.Flag{
				&cli.StringFlag{
					Name:    "store",
					Aliases: []string{"s"},
					Usage:   "Select the store to sync",
				},
			},
		},
		{
			Name:  "templates",
			Usage: "Edit templates",
			Description: "" +
				"List existing templates in the password store and allow for editing " +
				"and creating them.",
			Before: s.IsInitialized,
			Action: s.TemplatesPrint,
			Commands: []*cli.Command{
				{
					Name:          "show",
					Usage:         "Show a secret template.",
					Description:   "Display an existing template",
					Aliases:       []string{"cat"},
					Before:        s.IsInitialized,
					Action:        s.TemplatePrint,
					ShellComplete: s.TemplatesComplete,
				},
				{
					Name:          "edit",
					Usage:         "Edit secret templates.",
					Description:   "Edit an existing or new template",
					Aliases:       []string{"create", "new"},
					Before:        s.IsInitialized,
					Action:        s.TemplateEdit,
					ShellComplete: s.TemplatesComplete,
				},
				{
					Name:          "remove",
					Aliases:       []string{"rm"},
					Usage:         "Remove secret templates.",
					Description:   "Remove an existing template",
					Before:        s.IsInitialized,
					Action:        s.TemplateRemove,
					ShellComplete: s.TemplatesComplete,
				},
			},
		},
		{
			Name:        "unclip",
			Usage:       "Internal command to clear clipboard",
			Description: "Clear the clipboard if the content matches the checksum.",
			Action:      s.Unclip,
			Hidden:      true,
			Flags: []cli.Flag{
				&cli.IntFlag{
					Name:  "timeout",
					Usage: "Time to wait",
				},
				&cli.BoolFlag{
					Name:  "force",
					Usage: "Clear clipboard even if checksum mismatches",
				},
			},
		},
		{
			Name:  "update",
			Usage: "Check for updates",
			Description: "" +
				"This command checks for gopass updates at GitHub and automatically " +
				"downloads and installs any missing update. With --pre release " +
				"candidates and other pre-releases are considered as well.",
			Action: s.Update,
			Flags: []cli.Flag{
				&cli.BoolFlag{
					Name:  "pre",
					Usage: "Include pre-releases (e.g. release candidates)",
				},
			},
		},
		{
			Name:  "version",
			Usage: "Display version",
			Description: "" +
				"This command displays version and build time information.",
			Action: s.Version,
		},
	}

	// secret-service is Linux-only; non-Linux builds get a stub command that
	// fails with a clear message.
	cmds = append(cmds, s.secretServiceCommand())

	// crypto and storage backends can add their own commands if they need to
	for _, be := range backend.CryptoRegistry.Backends() {
		bc, ok := be.(commander)
		if !ok {
			// Backend does not implement commander interface

			continue
		}
		nc := bc.Commands()
		debug.V(2).Log("Backend %s added %d commands", be, len(nc))
		cmds = append(cmds, nc...)
	}

	for _, be := range backend.StorageRegistry.Backends() {
		bc, ok := be.(storeCommander)
		if !ok {
			// Backend does not implement commander interface

			continue
		}
		nc := bc.Commands(s.IsInitialized, func(alias string) (string, error) {
			sub, err := s.Store.GetSubStore(alias)
			if err != nil || sub == nil {
				return "", fmt.Errorf("failed to get sub store for %s: %w", alias, err)
			}

			return sub.Path(), nil
		})
		debug.V(2).Log("Backend %s added %d commands", be, len(nc))
		cmds = append(cmds, nc...)
	}

	return cmds
}

type commander interface {
	Commands() []*cli.Command
}

type storeCommander interface {
	Commands(cli.BeforeFunc, func(string) (string, error)) []*cli.Command
}
