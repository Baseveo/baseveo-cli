package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/baseveo/baseveo-cli/internal/functions"
	"github.com/baseveo/baseveo-cli/internal/project"
	"github.com/baseveo/baseveo-cli/internal/stack"
)

// The server that --remote names. There is no flag for them: a flag would leave the key in the
// shell history and in the process list.
const (
	serverURLVariable = "BASEVEO_URL"
	serverKeyVariable = "BASEVEO_SERVICE_ROLE_KEY"
	// deployKeyVariable is the key of a CI, which can only list, deploy and go back.
	deployKeyVariable = "BASEVEO_FUNCTIONS_DEPLOY_KEY"
)

var (
	errNoServer = errors.New(serverURLVariable + " and a key are not set: export the API address of the server, for example https://api.example.com, " +
		"and in " + serverKeyVariable + " its service_role key, or in " + deployKeyVariable + " a key that only deploys functions")
	errServerNotEncrypted = errors.New(serverURLVariable + " must start with https://: the key would travel in clear")
	errInvalidServerURL   = errors.New(serverURLVariable + " is not a valid address: write it as https://api.example.com")
	// ErrNoLocalFunctions reports a local stack started before the project had functions.
	ErrNoLocalFunctions = errors.New("the local stack does not run edge functions yet: run baseveo start again")
)

// target is the stack that a command acts on.
type target struct {
	client  functions.Client
	bundler functions.Bundler
	remote  bool
}

func (cli *cli) functionsCommand() *cobra.Command {
	parent := &cobra.Command{Use: "functions", Aliases: []string{"function"}, Short: "Write, run and deploy the project's edge functions"}
	var remote bool
	parent.PersistentFlags().BoolVar(&remote, "remote", false, "act on the server that "+serverURLVariable+" names, with the key in "+serverKeyVariable+" or "+deployKeyVariable+", instead of the local stack")
	open := func(ctx context.Context) (target, error) { return cli.openTarget(ctx, remote) }
	parent.AddCommand(
		cli.functionsNewCommand(), cli.functionsServeCommand(&remote), cli.functionsCheckCommand(), cli.functionsDeployCommand(open), cli.functionsListCommand(open),
		cli.functionsVersionsCommand(open), cli.functionsRollbackCommand(open), cli.functionsSecretsCommand(open), cli.functionsLogsCommand(open),
		cli.functionsDownloadCommand(open), cli.functionsEnableCommand(open, true), cli.functionsEnableCommand(open, false), cli.functionsDeleteCommand(open),
	)
	return parent
}

// openTarget finds the stack to act on. For a server it reads no local secret, which a CI checkout
// does not have.
func (cli *cli) openTarget(ctx context.Context, remote bool) (target, error) {
	bundler := cli.releaseBundler()
	if remote {
		client, err := cli.serverClient()
		return target{client: client, bundler: bundler, remote: true}, err
	}
	bundler.Frozen = false
	config, secrets, local, err := cli.load()
	if err != nil {
		return target{}, err
	}
	never, err := neverStarted(local)
	if err != nil {
		return target{}, err
	}
	if never {
		return target{}, ErrStackStopped
	}
	states, err := local.Status(ctx)
	if err != nil {
		return target{}, err
	}
	index := slices.IndexFunc(states, func(state stack.ServiceState) bool { return state.Service == "functions" && state.State == "running" })
	switch {
	case index >= 0:
		// The same Deno bundles and runs, also when the images are built from sources.
		image, err := local.ImageOf(ctx, states[index])
		if err != nil {
			return target{}, err
		}
		if image != "" {
			bundler.Image = image
		}
	case slices.ContainsFunc(states, func(state stack.ServiceState) bool { return state.State == "running" }):
		return target{}, ErrNoLocalFunctions
	default:
		return target{}, ErrStackStopped
	}
	return target{client: functions.NewClient(project.LocalAPIURL(config), secrets.ServiceRoleKey), bundler: bundler}, nil
}

// releaseBundler bundles for a server: with the Deno of this version, and only pinned packages.
func (cli *cli) releaseBundler() functions.Bundler {
	return functions.Bundler{Docker: cli.environment.Docker, Image: stack.FunctionsImage(stack.Images{Tag: stack.TagFor(cli.environment.Version)}), Frozen: true}
}

func (cli *cli) serverClient() (functions.Client, error) {
	address, key := cli.environment.Getenv(serverURLVariable), cli.environment.Getenv(serverKeyVariable)
	if key == "" {
		key = cli.environment.Getenv(deployKeyVariable)
	}
	if address == "" || key == "" {
		return functions.Client{}, errNoServer
	}
	parsed, err := url.Parse(address)
	// Not the text itself in the error: it could hold a password.
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return functions.Client{}, errInvalidServerURL
	}
	if parsed.Scheme != "https" && (parsed.Scheme != "http" || !isLoopback(parsed.Hostname())) {
		return functions.Client{}, errServerNotEncrypted
	}
	return functions.NewClient(address, key), nil
}

// hasFunctions tells whether the project has edge functions, and so whether its stack runs them.
func (cli *cli) hasFunctions() (bool, error) {
	names, err := functions.Names(cli.root)
	return len(names) > 0, err
}

func (cli *cli) functionsNewCommand() *cobra.Command {
	var access string
	command := &cobra.Command{
		Use:   "new <name>",
		Short: "Create a function in " + functions.Folder,
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, arguments []string) error {
			if _, err := project.LoadConfig(cli.root); err != nil {
				return err
			}
			file, err := functions.Create(cli.root, arguments[0], access)
			if err != nil {
				return err
			}
			cli.printf("Created %s\nNext: baseveo start, then baseveo functions serve\n", file)
			return nil
		},
	}
	command.Flags().StringVar(&access, "access", functions.Accesses[0],
		"who may call it: user (a signed-in user), key (the project's API key) or public (anyone, such as a webhook)")
	return command
}

func (cli *cli) functionsCheckCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "check [name...]",
		Short: "Check that the named functions, or all of them, are ready to deploy, without a server or a key",
		RunE: func(command *cobra.Command, names []string) error {
			names, err := cli.selectFunctions(names)
			if err != nil {
				return err
			}
			bundler := cli.releaseBundler()
			var problems []error
			for _, name := range names {
				if err := bundler.Check(command.Context(), cli.root, name); err != nil {
					problems = append(problems, err)
					continue
				}
				cli.printf("%s is ready to deploy\n", name)
			}
			return errors.Join(problems...)
		},
	}
}

func (cli *cli) functionsDeployCommand(open func(context.Context) (target, error)) *cobra.Command {
	var confirmed bool
	command := &cobra.Command{
		Use:   "deploy [name...]",
		Short: "Deploy the named functions, or all of them, to the local stack or with --remote to a server",
		RunE: func(command *cobra.Command, names []string) error {
			ctx, all := command.Context(), len(names) == 0
			names, err := cli.selectFunctions(names)
			if err != nil {
				return err
			}
			target, err := open(ctx)
			if err != nil {
				return err
			}
			// Everything is ready before the first change.
			uploads := make([]functions.Upload, len(names))
			for index, name := range names {
				if uploads[index], err = cli.prepare(ctx, target, name); err != nil {
					return err
				}
			}
			if !target.remote {
				for index, name := range names {
					if err := cli.deployLocal(ctx, target, name, uploads[index]); err != nil {
						return err
					}
				}
				return nil
			}
			if err := cli.deployRemote(ctx, target, names, uploads, confirmed); err != nil || !all {
				return err
			}
			return cli.reportAbsent(ctx, target, names)
		},
	}
	command.Flags().BoolVar(&confirmed, "yes", false, "with --remote, do not ask for confirmation")
	return command
}

func (cli *cli) selectFunctions(names []string) ([]string, error) {
	all, err := functions.Names(cli.root)
	if err != nil {
		return nil, err
	}
	if len(all) == 0 {
		return nil, functions.ErrNone
	}
	if len(names) == 0 {
		return all, nil
	}
	for _, name := range names {
		if !slices.Contains(all, name) {
			return nil, fmt.Errorf("there is no %s/%s", functions.Folder, name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// prepare reads a function and bundles it when it imports something.
func (cli *cli) prepare(ctx context.Context, target target, name string) (functions.Upload, error) {
	source, err := functions.Read(cli.root, name)
	if err != nil {
		return functions.Upload{}, err
	}
	upload := functions.Upload{Settings: source.Settings, Bundle: source.Files[source.Entry], TypeScript: true, Sources: source.Files, Assets: source.Assets}
	if source.Alone() {
		return upload, nil
	}
	bundle, err := target.bundler.Bundle(ctx, cli.root, source)
	if err != nil {
		return functions.Upload{}, err
	}
	// Read again: the bundle may have written the lock file.
	if source, err = functions.Read(cli.root, name); err != nil {
		return functions.Upload{}, err
	}
	upload.Bundle, upload.TypeScript, upload.Sources = string(bundle), false, source.Files
	return upload, nil
}

// deployLocal gives the function its local secrets, then its code.
func (cli *cli) deployLocal(ctx context.Context, target target, name string, upload functions.Upload) error {
	file := filepath.Join(cli.root, filepath.FromSlash(functions.Folder), name, ".env")
	content, err := os.ReadFile(file) //nolint:gosec // the user picks their own project root
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read %s: %w", file, err)
	}
	if err == nil {
		secrets, err := parseSecrets(string(content))
		if err != nil {
			return fmt.Errorf("%s/%s/.env: %w", functions.Folder, name, err)
		}
		if len(secrets) > 0 {
			if err := target.client.ChangeSecrets(ctx, name, secrets); err != nil {
				return fmt.Errorf("set the secrets of %s: %w", name, err)
			}
		}
	}
	version, err := target.client.Deploy(ctx, name, upload, nil)
	if err != nil {
		return fmt.Errorf("deploy %s: %w", name, err)
	}
	cli.printf("%s is version %d: %s/functions/v1/%s\n", name, version, target.client.URL, name)
	return nil
}

func (cli *cli) deployRemote(ctx context.Context, target target, names []string, uploads []functions.Upload, confirmed bool) error {
	cli.printf("Server: %s\n", target.client.URL)
	active := make([]int, len(names))
	for index, name := range names {
		var err error
		if active[index], err = target.client.Active(ctx, name); err != nil {
			return err
		}
		access := functions.Source{Settings: uploads[index].Settings}.Access()
		state := "new"
		if active[index] > 0 {
			state = fmt.Sprintf("replaces version %d", active[index])
		}
		cli.printf("  %s  %s, access: %s\n", name, state, functions.Printable(access))
		if access == "public" {
			cli.printf("    Anyone can call it: its code must check who does.\n")
		}
	}
	if !confirmed {
		cli.printf("Type yes to deploy: ")
		if err := cli.confirm(); err != nil {
			return err
		}
	}
	for index, name := range names {
		version, err := target.client.Deploy(ctx, name, uploads[index], functions.Against(active[index]))
		if err != nil {
			return fmt.Errorf("deploy %s (%d of %d deployed before it): %w", name, index, len(names), explainConflict(err))
		}
		if version == active[index] {
			cli.printf("%s has not changed: version %d stays active\n", name, version)
			continue
		}
		cli.printf("%s is now version %d\n", name, version)
	}
	return nil
}

// reportAbsent names the functions of the server that the project does not have. A deployment
// deletes none: it could be the only copy of one written in Studio.
func (cli *cli) reportAbsent(ctx context.Context, target target, names []string) error {
	deployed, err := target.client.List(ctx)
	if err != nil {
		return err
	}
	for _, function := range deployed {
		if function.ActiveVersion != nil && !slices.Contains(names, function.Name) {
			cli.printf("%s is on the server but not in %s: it stays there until baseveo functions delete %s --remote\n", function.Name, functions.Folder, function.Name)
		}
	}
	return nil
}

func explainConflict(err error) error {
	if refusal, ok := errors.AsType[*functions.APIError](err); ok && refusal.Code == "version_conflict" {
		return errors.New("someone else deployed it in the meantime, and nothing changed: run the command again to see their version")
	}
	return err
}

func (cli *cli) table(write func(writer io.Writer)) error {
	writer := tabwriter.NewWriter(cli.environment.Stdout, 0, 0, 2, ' ', 0)
	write(writer)
	return writer.Flush()
}

const shownDate = "2006-01-02 15:04:05"

func (cli *cli) functionsListCommand(open func(context.Context) (target, error)) *cobra.Command {
	return &cobra.Command{
		Use: "list", Short: "List the deployed functions", Args: cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			target, err := open(command.Context())
			if err != nil {
				return err
			}
			list, err := target.client.List(command.Context())
			if err != nil {
				return err
			}
			return cli.table(func(writer io.Writer) {
				_, _ = fmt.Fprintln(writer, "NAME\tVERSION\tACCESS\tSCHEDULES\tSTATE\tUPDATED (UTC)")
				for _, function := range list {
					version, access, schedules, state := "-", "-", 0, "enabled"
					if function.ActiveVersion != nil {
						version = strconv.Itoa(*function.ActiveVersion)
					}
					if function.Settings != nil {
						access, schedules = function.Settings.Access, len(function.Settings.Schedules)
					}
					if !function.Enabled {
						state = "disabled"
					} else if function.ActiveVersion == nil {
						state = "not deployed"
					}
					_, _ = fmt.Fprintf(writer, "%s\t%s\t%s\t%d\t%s\t%s\n", function.Name, version, access, schedules, state, function.UpdatedAt.UTC().Format(shownDate))
				}
			})
		},
	}
}

func (cli *cli) functionsVersionsCommand(open func(context.Context) (target, error)) *cobra.Command {
	return &cobra.Command{
		Use: "versions <name>", Short: "List the kept versions of a function", Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, arguments []string) error {
			ctx := command.Context()
			_, versions, active, err := openVersions(ctx, open, arguments[0])
			if err != nil {
				return err
			}
			return cli.table(func(writer io.Writer) {
				_, _ = fmt.Fprintln(writer, "VERSION\tDEPLOYED (UTC)\tSIZE\tDIGEST\t")
				for _, version := range versions {
					mark := ""
					if version.Number == active {
						mark = "active"
					}
					_, _ = fmt.Fprintf(writer, "%d\t%s\t%d KiB\t%.12s\t%s\n", version.Number, version.CreatedAt.UTC().Format(shownDate), (version.Size+1023)/1024, version.Digest, mark)
				}
			})
		},
	}
}

func openVersions(ctx context.Context, open func(context.Context) (target, error), name string) (target, []functions.Version, int, error) {
	if err := functions.CheckName(name); err != nil {
		return target{}, nil, 0, err
	}
	target, err := open(ctx)
	if err != nil {
		return target, nil, 0, err
	}
	versions, err := target.client.Versions(ctx, name)
	if err != nil {
		return target, nil, 0, err
	}
	active, err := target.client.Active(ctx, name)
	return target, versions, active, err
}

func (cli *cli) functionsRollbackCommand(open func(context.Context) (target, error)) *cobra.Command {
	var number int
	command := &cobra.Command{
		Use: "rollback <name>", Short: "Make an earlier version of a function active again", Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, arguments []string) error {
			ctx, name := command.Context(), arguments[0]
			target, versions, active, err := openVersions(ctx, open, name)
			if err != nil {
				return err
			}
			wanted := number
			if wanted == 0 {
				for _, version := range versions {
					if version.Number < active {
						wanted = max(wanted, version.Number)
					}
				}
				if wanted == 0 {
					return fmt.Errorf("%s has no version before the active one", name)
				}
			}
			if !slices.ContainsFunc(versions, func(version functions.Version) bool { return version.Number == wanted }) {
				return fmt.Errorf("%s has no version %d: see baseveo functions versions %s", name, wanted, name)
			}
			if wanted == active {
				cli.printf("Version %d of %s is already active\n", wanted, name)
				return nil
			}
			if err := target.client.Activate(ctx, name, wanted, functions.Against(active)); err != nil {
				return explainConflict(err)
			}
			cli.printf("%s runs version %d instead of %d, with its secrets of today\n", name, wanted, active)
			return nil
		},
	}
	command.Flags().IntVar(&number, "version", 0, "version to go back to; by default the one before the active one")
	return command
}

func (cli *cli) functionsEnableCommand(open func(context.Context) (target, error), enabled bool) *cobra.Command {
	use, short, done := "disable <name>", "Refuse the calls of a function, and keep it", "disabled: its calls get 404"
	if enabled {
		use, short, done = "enable <name>", "Accept the calls of a disabled function again", "enabled"
	}
	return &cobra.Command{
		Use: use, Short: short, Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, arguments []string) error {
			if err := functions.CheckName(arguments[0]); err != nil {
				return err
			}
			target, err := open(command.Context())
			if err != nil {
				return err
			}
			if err := target.client.SetEnabled(command.Context(), arguments[0], enabled); err != nil {
				return err
			}
			cli.printf("%s is %s\n", arguments[0], done)
			return nil
		},
	}
}

func (cli *cli) functionsDeleteCommand(open func(context.Context) (target, error)) *cobra.Command {
	var confirmed bool
	command := &cobra.Command{
		Use: "delete <name>", Short: "Delete a function from the stack, with its versions, secrets and records", Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, arguments []string) error {
			name := arguments[0]
			if err := functions.CheckName(name); err != nil {
				return err
			}
			target, err := open(command.Context())
			if err != nil {
				return err
			}
			if !confirmed {
				cli.printf("This deletes %s from %s, with its versions, secrets and records. Your files stay. Type yes to go on: ", name, target.client.URL)
				if err := cli.confirm(); err != nil {
					return err
				}
			}
			if err := target.client.Delete(command.Context(), name); err != nil {
				return err
			}
			cli.printf("Deleted %s\n", name)
			return nil
		},
	}
	command.Flags().BoolVar(&confirmed, "yes", false, "do not ask for confirmation")
	return command
}

func (cli *cli) functionsDownloadCommand(open func(context.Context) (target, error)) *cobra.Command {
	var number int
	command := &cobra.Command{
		Use: "download <name>", Short: "Write the sources of a deployed function in " + functions.Folder, Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, arguments []string) error {
			ctx, name := command.Context(), arguments[0]
			target, _, active, err := openVersions(ctx, open, name)
			if err != nil {
				return err
			}
			if number == 0 {
				number = active
			}
			source, err := target.client.Source(ctx, name, number)
			if err != nil {
				return err
			}
			if err := functions.Restore(cli.root, name, source.Sources, source.Assets); err != nil {
				return err
			}
			cli.printf("Wrote version %d of %s in %s\n", number, name, functions.Folder)
			return nil
		},
	}
	command.Flags().IntVar(&number, "version", 0, "version to write; by default the active one")
	return command
}

func (cli *cli) functionsSecretsCommand(open func(context.Context) (target, error)) *cobra.Command {
	parent := &cobra.Command{Use: "secrets", Short: "Set, list and remove the secrets of a function"}
	change := func(command *cobra.Command, name string, secrets map[string]*string) error {
		target, err := open(command.Context())
		if err != nil {
			return err
		}
		if err := target.client.ChangeSecrets(command.Context(), name, secrets); err != nil {
			return err
		}
		cli.printf("%s has its new secrets: the next calls use them\n", name)
		return nil
	}
	var file string
	set := &cobra.Command{
		Use:   "set <name> [KEY]",
		Short: "Set the secret KEY, whose value is asked or read from the standard input, or those of --env-file",
		Long: "Set the secret KEY of a function, or every secret of --env-file.\n\n" +
			"The value is never an argument, which would stay in the shell history: it is asked without being shown, or read from the standard input.",
		Args: cobra.RangeArgs(1, 2),
		RunE: func(command *cobra.Command, arguments []string) error {
			if err := functions.CheckName(arguments[0]); err != nil {
				return err
			}
			if (len(arguments) == 2) == (file != "") {
				return errors.New("name one secret, or a file with --env-file")
			}
			if file != "" {
				content, err := os.ReadFile(file) //nolint:gosec // the user names their own file
				if err != nil {
					return fmt.Errorf("read the secrets: %w", err)
				}
				secrets, err := parseSecrets(string(content))
				if err != nil {
					return fmt.Errorf("%s: %w", file, err)
				}
				return change(command, arguments[0], secrets)
			}
			if strings.Contains(arguments[1], "=") {
				return errors.New("give the name only: the value is asked, so that it does not stay in your shell history")
			}
			value, err := cli.readSecret(arguments[1])
			if err != nil {
				return err
			}
			return change(command, arguments[0], map[string]*string{arguments[1]: &value})
		},
	}
	set.Flags().StringVar(&file, "env-file", "", "file of KEY=value lines")
	unset := &cobra.Command{
		Use: "unset <name> <KEY...>", Short: "Remove secrets", Args: cobra.MinimumNArgs(2),
		RunE: func(command *cobra.Command, arguments []string) error {
			if err := functions.CheckName(arguments[0]); err != nil {
				return err
			}
			secrets := map[string]*string{}
			for _, key := range arguments[1:] {
				secrets[key] = nil
			}
			return change(command, arguments[0], secrets)
		},
	}
	list := &cobra.Command{
		Use: "list <name>", Short: "List the secrets of a function, without their values", Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, arguments []string) error {
			if err := functions.CheckName(arguments[0]); err != nil {
				return err
			}
			target, err := open(command.Context())
			if err != nil {
				return err
			}
			secrets, err := target.client.Secrets(command.Context(), arguments[0])
			if err != nil {
				return err
			}
			return cli.table(func(writer io.Writer) {
				_, _ = fmt.Fprintln(writer, "NAME\tFINGERPRINT\tUPDATED (UTC)")
				for _, secret := range secrets {
					_, _ = fmt.Fprintf(writer, "%s\t%s\t%s\n", secret.Name, secret.Fingerprint, secret.UpdatedAt.UTC().Format(shownDate))
				}
			})
		},
	}
	parent.AddCommand(set, unset, list)
	return parent
}

// readSecret asks for a value without showing it, or reads the standard input when it is not a
// terminal.
func (cli *cli) readSecret(name string) (string, error) {
	var content []byte
	var err error
	if file, isFile := cli.environment.Stdin.(*os.File); isFile && term.IsTerminal(int(file.Fd())) { //nolint:gosec // G115: a file descriptor.
		cli.printf("Value of %s (not shown): ", name)
		content, err = term.ReadPassword(int(file.Fd())) //nolint:gosec // as above
		cli.printf("\n")
	} else {
		content, err = io.ReadAll(io.LimitReader(cli.environment.Stdin, 1<<20))
	}
	if err != nil {
		return "", fmt.Errorf("read the value of %s: %w", name, err)
	}
	// echo and heredocs add the last newline; the value may have others.
	value := strings.TrimSuffix(strings.TrimSuffix(string(content), "\n"), "\r")
	if value == "" {
		return "", fmt.Errorf("the value of %s is empty", name)
	}
	return value, nil
}

// parseSecrets reads KEY=value lines. A value between quotes is taken without them, and "\n" is a
// new line between double quotes.
func parseSecrets(content string) (map[string]*string, error) {
	secrets := map[string]*string{}
	for number, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, found := strings.Cut(strings.TrimPrefix(line, "export "), "=")
		if !found {
			// Not the line itself: it may be the end of a value.
			return nil, fmt.Errorf("line %d is not KEY=value", number+1)
		}
		value = strings.TrimSpace(value)
		if length := len(value); length >= 2 && value[0] == value[length-1] && (value[0] == '"' || value[0] == '\'') {
			quoted := value[0] == '"'
			if value = value[1 : length-1]; quoted {
				value = strings.ReplaceAll(value, `\n`, "\n")
			}
		}
		if value == "" {
			return nil, fmt.Errorf("line %d: the value is empty", number+1)
		}
		secrets[strings.TrimSpace(name)] = &value
	}
	return secrets, nil
}
