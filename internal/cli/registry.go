package cli

import "github.com/spf13/cobra"

var registry []func(*cobra.Command, *App)

// Register adds a command group to every subsequently constructed root.
func Register(f func(root *cobra.Command, app *App)) { registry = append(registry, f) }
