package action

import (
	"fmt"

	"github.com/urfave/cli/v3"
)

// outputFlagCommand resolves an explicitly set flag, preferring the current command over its ancestors. A local declaration without a value must not hide an explicitly set global flag, including an explicit false value.
func outputFlagCommand(cmd *cli.Command, name string) *cli.Command {
	for _, current := range cmd.Lineage() {
		for _, flag := range current.Flags {
			for _, alias := range flag.Names() {
				if alias == name && flag.IsSet() {
					return current
				}
			}
		}
	}

	return nil
}

func outputFlagIsSet(cmd *cli.Command, name string) bool {
	return outputFlagCommand(cmd, name) != nil
}

func outputFlagBool(cmd *cli.Command, name string) bool {
	current := outputFlagCommand(cmd, name)
	if current == nil {
		return false
	}

	// The global/show clip flag supports line numbers, while otp/generate declare a boolean flag. Both forms mean that clipping was requested.
	switch value := current.Value(name).(type) {
	case bool:
		return value
	case string:
		return value != "" && value != "false"
	case fmt.Stringer:
		return value.String() != "" && value.String() != "false"
	}

	return false
}
