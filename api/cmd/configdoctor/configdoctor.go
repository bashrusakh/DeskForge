// Package configdoctor implements the read-only `apimain config-doctor`
// command. It is a separate package because the API image builds
// cmd/apimain.go as a single file: a sibling file in package main would not
// be linked into that binary.
package configdoctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/service"
)

// ErrFindings reports that the report contains error-level findings. The
// report itself was produced; the deployment needs attention.
var ErrFindings = errors.New("config-doctor: the report contains error-level findings")

// options is one doctor invocation. It is a plain value so tests exercise the
// real path without mutating flag state.
type options struct {
	configPath    string
	deploymentDir string
	jsonOutput    bool
	checkUpdate   bool
	stdout        io.Writer
	stderr        io.Writer
	getenv        func(string) string
	stat          func(string) (os.FileInfo, error)
	fetcher       service.ReleaseManifestFetcher
}

// NewCommand returns the `config-doctor` subcommand. The caller registers it
// on the root command.
func NewCommand() *cobra.Command {
	var flags options
	cmd := &cobra.Command{
		Use:   "config-doctor",
		Short: "Report the upgrade and configuration state of this deployment",
		Long: `Report the upgrade and configuration state of this deployment.

The report is read-only: it never writes a file, never changes the
configuration and never opens the database. It lists the build identity,
whether each tracked operator environment setting is set (never its value),
the disabled optional features with a hint naming the environment setting to
change when an operator action exists, and the deployment checks that affect
an upgrade.

The command works offline. With --check-update it prints only the release
check, which reads the published release manifest; without it no outbound
request is made.

The exit status is 0 when the report was produced without an error-level
finding, and 1 when the report contains one or when the configuration could
not be read. With --check-update the exit status is 0 when the check result
was printed (an unreachable manifest is reported as unavailable) and 1 when
the check could not run or the configuration could not be read. A warning
never fails the command.`,
		Args: cobra.NoArgs,
		// The doctor must work on a deployment whose database is not
		// reachable: load the configuration only, like check-key-generation,
		// instead of the root command's InitGlobal.
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error { return nil },
		RunE: func(cmd *cobra.Command, args []string) error {
			flags.configPath = global.ConfigPath
			flags.stdout = cmd.OutOrStdout()
			flags.stderr = cmd.ErrOrStderr()
			flags.getenv = os.Getenv
			flags.stat = os.Stat
			return Run(flags)
		},
		// A finding is a result, not a usage error.
		SilenceUsage: true,
	}
	cmd.Flags().BoolVar(&flags.jsonOutput, "json", false, "print the report as JSON")
	cmd.Flags().BoolVar(&flags.checkUpdate, "check-update", false, "print only the release check instead of the report (reads the published release manifest)")
	cmd.Flags().StringVar(&flags.deploymentDir, "deployment-dir", "", "deployment directory to inspect (default: /deployment when present, else the current directory)")
	return cmd
}

// Run loads the deployment configuration and prints the doctor report.
func Run(opts options) error {
	if opts.stdout == nil {
		opts.stdout = io.Discard
	}
	if opts.stderr == nil {
		opts.stderr = io.Discard
	}
	if opts.getenv == nil {
		opts.getenv = os.Getenv
	}
	if opts.stat == nil {
		opts.stat = os.Stat
	}
	if _, err := config.LoadForDiagnostics(&global.Config, opts.configPath); err != nil {
		return fmt.Errorf("config-doctor: read deployment configuration: %w", err)
	}

	deploymentDir := resolveDeploymentDir(opts.deploymentDir, opts.stat)
	lookup := deploymentEnvLookup(deploymentDir, opts.getenv)
	doctorOptions := service.DoctorOptions{
		Config:        &global.Config,
		Getenv:        func(name string) string { value, _ := lookup(name); return value },
		DeploymentDir: deploymentDir,
		App:           &service.AppService{},
		Stat:          opts.stat,
		// The port resolvers read the same merged environment as the rest of
		// the report, so a value from the deployment .env is not ignored.
		InternalPort: func() (int, error) { return config.InternalPortFrom(lookup) },
		RelayPort:    func(configured int) (int, error) { return config.LocalRelayPortFrom(lookup, configured) },
	}
	if opts.checkUpdate {
		// The update check is the only outbound request of the command, and
		// it happens only because it was asked for.
		fetcher := opts.fetcher
		if fetcher == nil {
			fetcher = service.NewReleaseManifestFetcher()
		}
		doctorOptions.Fetcher = fetcher
	}
	doctor := service.NewDoctor(doctorOptions)

	if opts.checkUpdate {
		result, err := doctor.CheckUpdate(context.Background())
		if err != nil {
			return fmt.Errorf("config-doctor: check the published release: %w", err)
		}
		if opts.jsonOutput {
			if err := writeJSON(opts.stdout, result); err != nil {
				return err
			}
		} else {
			writeUpdateResult(opts.stdout, result)
		}
		return nil
	}

	report := doctor.Report()
	if opts.jsonOutput {
		if err := writeJSON(opts.stdout, report); err != nil {
			return err
		}
	} else {
		writeReport(opts.stdout, report)
	}
	if report.Summary.Errors > 0 {
		return fmt.Errorf("%w: %d", ErrFindings, report.Summary.Errors)
	}
	return nil
}

// resolveDeploymentDir selects the deployment directory the report inspects:
// the explicit flag, else /deployment when it exists (the bundled container),
// else the current directory (a host checkout).
func resolveDeploymentDir(explicit string, stat func(string) (os.FileInfo, error)) string {
	if explicit != "" {
		return explicit
	}
	if _, err := stat(service.BackupDeploymentDir); err == nil {
		return service.BackupDeploymentDir
	}
	dir, err := os.Getwd()
	if err != nil {
		return "."
	}
	return dir
}

// deploymentEnvLookup resolves a setting from the process environment first
// and the deployment .env file second. Only presence is ever reported.
func deploymentEnvLookup(deploymentDir string, process func(string) string) func(string) (string, bool) {
	fileValues := readEnvFile(filepath.Join(deploymentDir, ".env"))
	return func(name string) (string, bool) {
		if value := strings.TrimSpace(process(name)); value != "" {
			return value, true
		}
		value, ok := fileValues[name]
		return value, ok
	}
}

// readEnvFile parses the KEY=value lines of a deployment .env file. A missing
// or unreadable file contributes no values: the doctor still works without a
// deployment.
func readEnvFile(path string) map[string]string {
	values := map[string]string{}
	content, err := os.ReadFile(path)
	if err != nil {
		return values
	}
	for _, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		name, value, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(name) == "" {
			continue
		}
		values[strings.TrimSpace(name)] = strings.Trim(strings.TrimSpace(value), `"'`)
	}
	return values
}

// writeJSON renders one value as indented JSON.
func writeJSON(out io.Writer, value any) error {
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		return fmt.Errorf("config-doctor: write the report: %w", err)
	}
	return nil
}

// writeReport renders the human-readable report.
func writeReport(out io.Writer, report *service.DoctorReport) {
	fmt.Fprintln(out, "DeskForge upgrade and configuration report")
	fmt.Fprintln(out)
	fmt.Fprintln(out, "Build")
	fmt.Fprintf(out, "  version:  %s\n", orUnknown(report.Build.Version))
	fmt.Fprintf(out, "  commit:   %s\n", orUnknown(report.Build.Commit))
	fmt.Fprintf(out, "  channel:  %s\n", channelName(report.Build.Beta))
	fmt.Fprintf(out, "  schema:   %s\n", schemaText(report.Schema))
	fmt.Fprintln(out)
	fmt.Fprintln(out, "Environment (presence only; no value is shown)")
	for _, entry := range report.Environment {
		state := "missing"
		if entry.Set {
			state = "set"
		}
		fmt.Fprintf(out, "  %-42s %-7s %s\n", entry.Name, state, entry.Purpose)
	}
	fmt.Fprintln(out)
	fmt.Fprintln(out, "Findings")
	if len(report.Features) == 0 && len(report.Deployment) == 0 {
		fmt.Fprintln(out, "  none")
	}
	for _, check := range append(append([]service.DoctorCheck{}, report.Features...), report.Deployment...) {
		fmt.Fprintf(out, "  [%-7s] %s - %s\n", check.Severity, check.ID, check.Title)
		if check.Detail != "" {
			fmt.Fprintf(out, "            %s\n", check.Detail)
		}
		if check.Hint != "" {
			fmt.Fprintf(out, "            Hint: %s\n", check.Hint)
		}
	}
	fmt.Fprintln(out)
	fmt.Fprintf(out, "Summary: %d error(s), %d warning(s), %d informational finding(s)\n",
		report.Summary.Errors, report.Summary.Warnings, report.Summary.Infos)
}

// writeUpdateResult renders the human-readable update check result.
func writeUpdateResult(out io.Writer, result *service.UpdateCheckResult) {
	fmt.Fprintln(out, "DeskForge release check")
	fmt.Fprintln(out)
	fmt.Fprintf(out, "  running:  %s\n", orUnknown(result.Current.Version))
	fmt.Fprintf(out, "  commit:   %s\n", orUnknown(result.Current.Commit))
	fmt.Fprintf(out, "  status:   %s\n", result.Status)
	if result.Latest != nil {
		fmt.Fprintf(out, "  published: %s\n", orUnknown(result.Latest.Version))
	}
	if result.ReleaseNotesURL != "" {
		fmt.Fprintf(out, "  notes:    %s\n", result.ReleaseNotesURL)
	}
	for _, advisory := range result.Advisories {
		fmt.Fprintf(out, "  advisory: [%s] %s\n", advisory.Severity, advisory.Summary)
	}
	if result.Message != "" {
		fmt.Fprintf(out, "  note:     %s\n", result.Message)
	}
}

// orUnknown renders an empty value as an explicit placeholder.
func orUnknown(value string) string {
	if strings.TrimSpace(value) == "" {
		return "(unknown)"
	}
	return value
}

// channelName renders the build channel.
func channelName(beta bool) string {
	if beta {
		return "beta"
	}
	return "stable"
}

// schemaText renders the schema state.
func schemaText(schema service.DoctorSchema) string {
	expected := "unknown"
	if schema.Expected > 0 {
		expected = fmt.Sprint(schema.Expected)
	}
	if !schema.Known {
		return fmt.Sprintf("expected %s, database version unknown", expected)
	}
	return fmt.Sprintf("expected %s, database records %d", expected, schema.Current)
}
