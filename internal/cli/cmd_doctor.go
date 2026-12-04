package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/dbirks/smush/internal/doctor"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/web"
	"github.com/spf13/cobra"
)

// assetsProbe is the console-asset probe the doctor command hands to internal/doctor. It is a
// variable so a test can pin the answer; the production value is internal/web's own predicate —
// the same one `smush serve` uses to choose between the embedded console and the "run make web"
// placeholder — so doctor can never credit assets the server would not serve (O-01, M1-R-012).
var assetsProbe = web.HasDistAssets

func addDoctor(root *cobra.Command, app *App) {
	var dev, deep bool
	run := func(network bool) func(*cobra.Command, []string) error {
		return func(cmd *cobra.Command, args []string) error {
			checks := doctor.Run(cmd.Context(), doctorOptions(app, network, dev, deep))
			problem := doctorFailure(checks)
			if problem == nil || !app.JSON {
				// The report is always shown where a human reads it: a failing check is only
				// useful together with its remedy line.
				app.Print(checks, func(w io.Writer) { writeDoctorReport(w, checks) })
			}
			if problem != nil {
				// A fail status has to reach the caller as well as the terminal, otherwise
				// `smush doctor` in a script reads as a clean bill of health (M1-R-012). In
				// JSON mode the whole report rides along inside the problem's details, so the
				// invocation still prints exactly one schema-versioned document (CLI-01).
				problem.Details["checks"] = checks
				return problem
			}
			return nil
		}
	}
	const long = "Inspect local environment, database, embedded console assets, server health, and optional tools. " +
		"Exit 7 when any check fails (warn and skip are not failures); in --json mode a failing run " +
		"reports the whole check set under error.details.checks."
	cmd := &cobra.Command{Use: "doctor", Short: "Check instance health", Long: long, Example: "  smush doctor --json", Args: cobra.NoArgs, RunE: run(false)}
	cmd.PersistentFlags().BoolVar(&dev, "dev", false, "Check development prerequisites")
	cmd.PersistentFlags().BoolVar(&deep, "deep", false, "Run a full database integrity check")
	cmd.AddCommand(&cobra.Command{Use: "network", Short: "Check network configuration",
		Long:    "Inspect network interfaces, DNS, server reachability, and health. Exit 7 when any check fails.",
		Example: "  smush doctor network --json", Args: cobra.NoArgs, RunE: run(true)})
	root.AddCommand(cmd)
}

// doctorOptions is the option set the doctor command runs, including the explicit
// embedded-console probe. Kept apart from the cobra body so the wiring is testable.
func doctorOptions(app *App, network, dev, deep bool) doctor.Options {
	return doctor.Options{
		Home: app.Home, Server: app.Server, Network: network, Dev: dev, Deep: deep,
		Assets: assetsProbe,
	}
}

// writeDoctorReport renders the checks for a terminal.
func writeDoctorReport(w io.Writer, checks []doctor.Check) {
	for _, c := range checks {
		fmt.Fprintf(w, "%s: %s: %s\n", c.Status, c.Title, c.Detail)
		if c.Remedy != "" {
			fmt.Fprintf(w, "  %s\n", c.Remedy)
		}
	}
}

// doctorFailure collapses the failing checks into one UNAVAILABLE problem, which root.go maps to
// exit 7 (CLI-01: unavailable). Warns and skips keep their remedy lines without failing the run:
// an unstamped development build, a loopback instance with no certificate and a machine without
// rootless podman are all healthy configurations.
func doctorFailure(checks []doctor.Check) *httpx.Problem {
	var failed []string
	for _, c := range checks {
		if c.Status == doctor.StatusFail {
			failed = append(failed, c.ID)
		}
	}
	if len(failed) == 0 {
		return nil
	}
	return &httpx.Problem{
		Code:      httpx.CodeUnavailable,
		Message:   fmt.Sprintf("%d doctor check(s) failed: %s", len(failed), strings.Join(failed, ", ")),
		Retryable: false,
		Details:   map[string]any{"failed": failed},
	}
}
