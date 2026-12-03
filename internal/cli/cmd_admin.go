package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/dbirks/smush/internal/auth"
	"github.com/dbirks/smush/internal/config"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/store"
	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"
)

func init() {
	Register(addAdmin)
}

func addAdmin(root *cobra.Command, app *App) {
	adminCmd := &cobra.Command{
		Use:   "admin",
		Short: "Administer the local Smush instance",
	}

	var username string
	setPasswordCmd := &cobra.Command{
		Use:     "set-password",
		Short:   "Set the administrator password",
		Long:    "Set the administrator password (reads twice without echo on a TTY, or one line from stdin when non-interactive).",
		Example: "  smush admin set-password",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			pw, err := readAdminPassword(cmd.InOrStdin(), app.Err, app.NonInteractive)
			if err != nil {
				return err
			}
			paths, err := config.ResolvePaths(app.Home)
			if err != nil {
				return err
			}
			db, err := store.Open(cmd.Context(), paths.DBPath())
			if err != nil {
				return err
			}
			defer db.Close()

			svc := auth.New(db, nil)
			if err := svc.SetPassword(cmd.Context(), username, pw); err != nil {
				return err
			}
			app.Print(map[string]any{"username": username, "updated": true}, func(w io.Writer) {
				fmt.Fprintln(w, "Password updated")
			})
			return nil
		},
	}
	setPasswordCmd.Flags().StringVar(&username, "username", auth.AdminUsername, "Administrator username")
	adminCmd.AddCommand(setPasswordCmd)
	root.AddCommand(adminCmd)
}

func readAdminPassword(in io.Reader, promptOut io.Writer, nonInteractive bool) (string, error) {
	if f, ok := in.(*os.File); ok && !nonInteractive && isatty.IsTerminal(f.Fd()) {
		r := bufio.NewReader(f)
		fmt.Fprint(promptOut, "New password: ")
		pw1, err := readLineNoEcho(f, r)
		fmt.Fprintln(promptOut)
		if err != nil {
			return "", err
		}
		fmt.Fprint(promptOut, "Confirm password: ")
		pw2, err := readLineNoEcho(f, r)
		fmt.Fprintln(promptOut)
		if err != nil {
			return "", err
		}
		if pw1 != pw2 {
			return "", httpx.Errorf(httpx.CodeInvalidArgument, "passwords do not match")
		}
		if pw1 == "" {
			return "", httpx.Errorf(httpx.CodeInvalidArgument, "password must not be empty")
		}
		return pw1, nil
	}

	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	pw := strings.TrimRight(line, "\r\n")
	if pw == "" {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "password must not be empty")
	}
	return pw, nil
}

func readLineNoEcho(f *os.File, r *bufio.Reader) (string, error) {
	if runtime.GOOS != "windows" {
		off := exec.Command("stty", "-echo")
		off.Stdin = f
		if err := off.Run(); err == nil {
			defer func() {
				on := exec.Command("stty", "echo")
				on.Stdin = f
				_ = on.Run()
			}()
		}
	}
	line, err := r.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}
