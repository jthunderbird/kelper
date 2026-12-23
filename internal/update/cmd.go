package update

import (
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
)

const longHelp = `Replace the running kelper binary with a GitHub release.

kelper update downloads the release binary for this machine's OS and architecture
and swaps it over the currently running executable. It asks before replacing the
binary; pass -y to skip the prompt. Integrity relies on GitHub's HTTPS; there is
no checksum or signature.

A failed download never touches the running binary: the new file is written
complete and then renamed into place. When the install directory is not writable
(for example a root-owned /usr/local/bin), re-run with sudo. Windows is not
supported for in-place replacement.`

// Command builds the `kelper update` cobra command. current is the running
// binary's version stamp (main.appVersion).
func Command(current string) *cobra.Command {
	opts := Options{}
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Update kelper in place from the latest GitHub release",
		Long:  longHelp,
		Example: `  kelper update
  kelper update -y
  kelper update --check
  kelper update --version v1.0.42`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return Run(ctx, current, opts, cmd.InOrStdin(), cmd.ErrOrStderr())
		},
	}
	f := cmd.Flags()
	f.BoolVar(&opts.Check, "check", false, "report the current and available versions, then exit without downloading")
	f.BoolVarP(&opts.Yes, "yes", "y", false, "skip the confirmation prompt")
	f.StringVar(&opts.Version, "version", "", "install a specific release tag (e.g. v1.0.42) instead of the latest")
	return cmd
}
