// Package command wires the baseveo CLI subcommands to the packages that do the work.
package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/cobra"

	"github.com/baseveo/baseveo-cli/internal/functions"
	"github.com/baseveo/baseveo-cli/internal/licenses"
	"github.com/baseveo/baseveo-cli/internal/migration"
	"github.com/baseveo/baseveo-cli/internal/project"
	"github.com/baseveo/baseveo-cli/internal/stack"
	"github.com/baseveo/baseveo-cli/internal/typegen"
)

// ErrCancelled reports a destructive command the user did not confirm.
var ErrCancelled = errors.New("cancelled")

// ErrStackStopped reports a command that needs the local stack running.
var ErrStackStopped = errors.New("the local stack is not running: run baseveo start")

// ErrNoProjectDatabase reports a command that needs the project's database user, which the auth
// profile closes.
var ErrNoProjectDatabase = errors.New("the auth profile has no database for the project: run baseveo start --profile api, or a larger one")

// Environment is what the commands reach outside the process, replaced in tests.
type Environment struct {
	Version string
	Stdin   io.Reader
	Stdout  io.Writer
	Stderr  io.Writer
	Docker  stack.Docker
	Now     func() time.Time
	// Random is crypto/rand.Reader in production.
	Random io.Reader
	// Getenv is os.Getenv in production.
	Getenv func(string) string
	// WorkingDirectory is the default project root.
	WorkingDirectory string
}

// NewRoot builds the command tree.
func NewRoot(environment Environment) *cobra.Command {
	cli := &cli{environment: environment}
	root := &cobra.Command{
		Use:           "baseveo",
		Short:         "Develop Baseveo projects: local stack, migrations and types",
		Version:       environment.Version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetIn(environment.Stdin)
	root.SetOut(environment.Stdout)
	root.SetErr(environment.Stderr)
	root.PersistentFlags().StringVar(&cli.root, "workdir", environment.WorkingDirectory, "project root, holding the baseveo folder")

	root.AddCommand(cli.initCommand(), cli.startCommand(), cli.stopCommand(), cli.statusCommand())

	migrationCommand := &cobra.Command{Use: "migration", Short: "Write the project's SQL migrations"}
	migrationCommand.AddCommand(cli.migrationNewCommand())

	databaseCommand := &cobra.Command{Use: "db", Short: "Apply migrations, reset the local database or dump it"}
	databaseCommand.AddCommand(cli.pushCommand(), cli.resetCommand(), cli.dumpCommand())

	generateCommand := &cobra.Command{Use: "gen", Short: "Generate code from the database schema"}
	generateCommand.AddCommand(cli.typesCommand())

	root.AddCommand(migrationCommand, databaseCommand, generateCommand, cli.functionsCommand(), cli.doctorCommand(), cli.licensesCommand())
	return root
}

// Run executes the CLI with arguments.
func Run(ctx context.Context, environment Environment, arguments []string) error {
	root := NewRoot(environment)
	root.SetArgs(arguments)
	return root.ExecuteContext(ctx)
}

type cli struct {
	environment Environment
	root        string
}

func (cli *cli) printf(format string, values ...any) {
	if _, err := fmt.Fprintf(cli.environment.Stdout, format, values...); err != nil {
		// The terminal went away: nothing better to do than carry on.
		return
	}
}

func (cli *cli) licensesCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "licenses",
		Short: "Print the licenses of the software the CLI contains",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			cli.printf("%s", licenses.Text())
			return nil
		},
	}
}

func (cli *cli) initCommand() *cobra.Command {
	var projectID string
	command := &cobra.Command{
		Use:   "init",
		Short: "Create the baseveo folder: settings, local secrets and migrations",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			if projectID == "" {
				absolute, err := filepath.Abs(cli.root)
				if err != nil {
					return fmt.Errorf("find the project folder: %w", err)
				}
				projectID = project.IDFrom(filepath.Base(absolute))
			}
			config := project.NewConfig(projectID)
			if err := config.Validate(); err != nil {
				return err
			}
			secrets, err := project.NewSecrets(cli.environment.Random)
			if err != nil {
				return err
			}
			files, err := project.Scaffold(config, secrets)
			if err != nil {
				return err
			}
			if err := project.Write(cli.root, files); err != nil {
				return err
			}
			cli.printf("Created baseveo/ for project %s. Next: baseveo start\n", projectID)
			return nil
		},
	}
	command.Flags().StringVar(&projectID, "project-id", "", "project ID, from the folder name by default")
	return command
}

// load reads the project and adds the secrets that an older baseveo/.env lacks.
func (cli *cli) load() (project.Config, project.Secrets, *stack.Stack, error) {
	config, secrets, err := project.Load(cli.root)
	if err != nil {
		return project.Config{}, project.Secrets{}, nil, err
	}
	secrets, added, err := project.CompleteSecretsFile(cli.root, secrets, cli.environment.Random)
	if err != nil {
		return project.Config{}, project.Secrets{}, nil, err
	}
	if len(added) > 0 {
		cli.printf("Added %s to %s, for the stack of this CLI version.\n", strings.Join(added, ", "), project.SecretsFile)
	}
	return config, secrets, stack.New(cli.root, config, cli.environment.Docker), nil
}

// neverStarted reports a stack without its Compose file: start has not run yet, so nothing is
// running and there is nothing to stop.
func neverStarted(local *stack.Stack) (bool, error) {
	_, err := os.Stat(local.ComposePath())
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("check the compose file: %w", err)
	}
	return false, nil
}

// startStack writes the Compose file and starts the services of profile, with the one of edge
// functions when the project has some.
func (cli *cli) startStack(ctx context.Context, config project.Config, local *stack.Stack, source string, profile stack.Profile, withoutFunctions bool) error {
	images := stack.Images{Tag: stack.TagFor(cli.environment.Version)}
	if source != "" {
		absolute, err := filepath.Abs(source)
		if err != nil {
			return fmt.Errorf("find the source folder: %w", err)
		}
		images.SourceFolder = absolute
	}
	runsFunctions, err := cli.hasFunctions()
	if err != nil {
		return err
	}
	var options *stack.Functions
	if runsFunctions && !withoutFunctions {
		host, err := local.PrepareFunctions(ctx)
		if err != nil {
			return fmt.Errorf("%w\nbaseveo start --without-functions starts the other services", err)
		}
		options = &stack.Functions{AppArmor: host.AppArmor()}
	}
	composeFile, err := stack.ComposeFile(config, images, profile, options)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(local.ComposePath()), 0o700); err != nil {
		return fmt.Errorf("create %s: %w", project.TemporaryFolder, err)
	}
	if err := os.WriteFile(local.ComposePath(), composeFile, 0o600); err != nil {
		return fmt.Errorf("write compose file: %w", err)
	}
	// Read inside the container by the postgres user, so readable by all; it holds no secret.
	if err := os.MkdirAll(filepath.Dir(local.UsersScriptPath()), 0o755); err != nil { //nolint:gosec // see above
		return fmt.Errorf("create the init scripts folder: %w", err)
	}
	if err := os.WriteFile(local.UsersScriptPath(), stack.UsersScript, 0o755); err != nil { //nolint:gosec // see above; executable, so the image runs it with bash
		return fmt.Errorf("write the database users script: %w", err)
	}
	return local.Up(ctx, source != "")
}

const profileHelp = "auth, api (adds rest), backend (adds realtime and storage) or full (adds meta and Studio)"

func (cli *cli) startCommand() *cobra.Command {
	var source, profileName string
	var withoutFunctions bool
	command := &cobra.Command{
		Use:   "start",
		Short: "Start the project's local stack and print its URLs and keys",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			profile, err := stack.ParseProfile(profileName)
			if err != nil {
				return err
			}
			config, secrets, local, err := cli.load()
			if err != nil {
				return err
			}
			if err := cli.startStack(command.Context(), config, local, source, profile, withoutFunctions); err != nil {
				return err
			}
			cli.printf("\nBaseveo is running for project %s, with the %s profile.\n\n", config.ProjectID, profile)
			cli.printConnection(config, secrets, profile)
			return nil
		},
	}
	command.Flags().StringVar(&source, "source", "", "folder holding the baseveo-<service> repositories, to build the images instead of pulling them")
	command.Flags().StringVar(&profileName, "profile", string(stack.ProfileFull), "services to run: "+profileHelp)
	command.Flags().BoolVar(&withoutFunctions, "without-functions", false, "leave out the service of edge functions, for a machine that cannot isolate them")
	return command
}

func (cli *cli) printConnection(config project.Config, secrets project.Secrets, profile stack.Profile) {
	writer := tabwriter.NewWriter(cli.environment.Stdout, 0, 0, 2, ' ', 0)
	var rows [][2]string
	if profile.Runs("studio") {
		rows = append(rows, [2]string{"Studio URL", project.LocalStudioURL(config)})
	}
	rows = append(rows, [2]string{"API URL", project.LocalAPIURL(config)})
	if profile.HasProjectDatabase() {
		rows = append(rows, [2]string{"Database URL", project.LocalDatabaseURL(config, secrets)})
	}
	rows = append(rows,
		[2]string{"anon key", secrets.AnonKey},
		[2]string{"service_role key", secrets.ServiceRoleKey + "  (servers only: it bypasses row level security)"},
		[2]string{"application key", secrets.SSRApplicationKey + "  (servers only: for server-rendered applications, with @baseveo/ssr)"},
	)
	for _, row := range rows {
		if _, err := fmt.Fprintf(writer, "  %s:\t%s\n", row[0], row[1]); err != nil {
			return
		}
	}
	if err := writer.Flush(); err != nil {
		return
	}
}

func (cli *cli) stopCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "stop",
		Short: "Stop the local stack, keeping its data",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			_, _, local, err := cli.load()
			if err != nil {
				return err
			}
			if never, err := neverStarted(local); err != nil || never {
				return err
			}
			return local.Down(command.Context(), false)
		},
	}
}

func (cli *cli) statusCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show the state of the local stack",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			config, secrets, local, err := cli.load()
			if err != nil {
				return err
			}
			never, err := neverStarted(local)
			if err != nil {
				return err
			}
			var states []stack.ServiceState
			if !never {
				states, err = local.Status(command.Context())
				if err != nil {
					return err
				}
			}
			if len(states) == 0 {
				cli.printf("The stack of project %s is stopped. Run baseveo start.\n", config.ProjectID)
				return nil
			}
			writer := tabwriter.NewWriter(cli.environment.Stdout, 0, 0, 2, ' ', 0)
			for _, state := range states {
				if _, err := fmt.Fprintf(writer, "  %s\t%s\t%s\n", state.Service, state.State, state.Health); err != nil {
					return fmt.Errorf("write status: %w", err)
				}
			}
			if err := writer.Flush(); err != nil {
				return fmt.Errorf("write status: %w", err)
			}
			profile, err := local.Profile()
			if err != nil {
				return err
			}
			cli.printf("\n  Profile: %s\n\n", profile)
			cli.printConnection(config, secrets, profile)
			return nil
		},
	}
}

func (cli *cli) migrationNewCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "new <name>",
		Short: "Create an empty migration, such as baseveo migration new create_todos",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, arguments []string) error {
			if _, _, err := project.Load(cli.root); err != nil {
				return err
			}
			fileName, err := migration.FileName(cli.environment.Now(), arguments[0])
			if err != nil {
				return err
			}
			path := filepath.Join(cli.root, filepath.FromSlash(project.MigrationsFolder), fileName)
			if err := os.WriteFile(path, []byte(migration.Template), 0o644); err != nil { //nolint:gosec // migrations are committed and shared, not secret
				return fmt.Errorf("write migration: %w", err)
			}
			cli.printf("Created %s/%s\n", project.MigrationsFolder, fileName)
			return nil
		},
	}
}

// connect opens the local database of the project.
func (cli *cli) connect(ctx context.Context, config project.Config, secrets project.Secrets) (*pgxpool.Pool, error) {
	profile, err := stack.New(cli.root, config, cli.environment.Docker).Profile()
	if err != nil {
		return nil, err
	}
	if !profile.HasProjectDatabase() {
		return nil, ErrNoProjectDatabase
	}
	poolConfig, err := project.PoolConfig(project.LocalDatabaseURL(config, secrets), config.Database.Schema)
	if err != nil {
		return nil, fmt.Errorf("open local database: %w", err)
	}
	pool, err := openPool(ctx, poolConfig)
	if err != nil {
		return nil, fmt.Errorf("reach the local database (is the stack started? run baseveo start): %w", err)
	}
	return pool, nil
}

// openPool opens a database and checks that it answers.
func openPool(ctx context.Context, poolConfig *pgxpool.Config) (*pgxpool.Pool, error) {
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}

func (cli *cli) resetCommand() *cobra.Command {
	var (
		confirmed   bool
		source      string
		profileName string

		withoutFunctions bool
	)
	command := &cobra.Command{
		Use:   "reset",
		Short: "Delete the local data, restart the stack and apply every migration",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			config, secrets, local, err := cli.load()
			if err != nil {
				return err
			}
			// Before anything is deleted: a wrong name must cost nothing.
			profile, err := resetProfile(local, profileName)
			if err != nil {
				return err
			}
			if !confirmed {
				cli.printf("This deletes every row, user and file of the local project %s. Type yes to go on: ", config.ProjectID)
				if err := cli.confirm(); err != nil {
					return err
				}
			}
			if never, err := neverStarted(local); err != nil {
				return err
			} else if !never {
				if err := local.Down(command.Context(), true); err != nil {
					return err
				}
			}
			if err := cli.startStack(command.Context(), config, local, source, profile, withoutFunctions); err != nil {
				return err
			}
			if !profile.HasProjectDatabase() {
				cli.printf("The auth profile has no database for the project: no migration was applied.\n")
				return cli.redeploy(command.Context(), withoutFunctions)
			}
			if err := cli.push(command.Context(), config, secrets, pushOptions{}); err != nil {
				return err
			}
			// Before the rows of the seed file, whose triggers may call functions.
			if err := cli.redeploy(command.Context(), withoutFunctions); err != nil {
				return err
			}
			return cli.seed(command.Context(), config, secrets)
		},
	}
	command.Flags().BoolVar(&confirmed, "yes", false, "do not ask for confirmation")
	command.Flags().StringVar(&source, "source", "", "folder holding the baseveo-<service> repositories, as for start")
	command.Flags().StringVar(&profileName, "profile", "", "services to run, as for start; by default those of the last start")
	command.Flags().BoolVar(&withoutFunctions, "without-functions", false, "leave out the service of edge functions, as for start")
	return command
}

// redeploy puts the functions of the project on the stack that db reset emptied.
func (cli *cli) redeploy(ctx context.Context, withoutFunctions bool) error {
	names, err := functions.Names(cli.root)
	if err != nil || len(names) == 0 || withoutFunctions {
		return err
	}
	target, err := cli.openTarget(ctx, false)
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := cli.deployOnce(ctx, target, name); err != nil {
			return err
		}
	}
	return nil
}

// resetProfile is the named profile, or the one the stack was last started with.
func resetProfile(local *stack.Stack, name string) (stack.Profile, error) {
	if name == "" {
		return local.Profile()
	}
	return stack.ParseProfile(name)
}

// seed loads baseveo/seed.sql, when the project has one, after the migrations of db reset.
func (cli *cli) seed(ctx context.Context, config project.Config, secrets project.Secrets) error {
	content, err := os.ReadFile(filepath.Join(cli.root, filepath.FromSlash(project.SeedFile))) //nolint:gosec // the user picks their own project root
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", project.SeedFile, err)
	}
	pool, err := cli.connect(ctx, config, secrets)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := migration.Seed(ctx, pool, string(content)); err != nil {
		return fmt.Errorf("load %s, none of it was loaded: %w", project.SeedFile, err)
	}
	cli.printf("seed: applied %s\n", project.SeedFile)
	return nil
}

func (cli *cli) dumpCommand() *cobra.Command {
	var (
		output   string
		schemas  []string
		dataOnly bool
	)
	command := &cobra.Command{
		Use:   "dump",
		Short: "Write the schema of the project's tables, or with --data-only their rows, as SQL",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			config, secrets, err := project.Load(cli.root)
			if err != nil {
				return err
			}
			local := stack.New(cli.root, config, cli.environment.Docker)
			if never, err := neverStarted(local); err != nil {
				return err
			} else if never {
				return ErrStackStopped
			}
			ctx := command.Context()
			states, err := local.Status(ctx)
			if err != nil {
				return err
			}
			if !slices.ContainsFunc(states, func(s stack.ServiceState) bool { return s.Service == "postgres" && s.State == "running" }) {
				return ErrStackStopped
			}
			pool, err := cli.connect(ctx, config, secrets)
			if err != nil {
				return err
			}
			defer pool.Close()
			selected, err := stack.ApplicationSchemas(ctx, pool, schemas)
			if err != nil {
				return err
			}
			dump, err := local.Dump(command.Context(), stack.DumpOptions{Schemas: selected, DataOnly: dataOnly})
			if err != nil {
				return err
			}
			if output == "" {
				_, err := cli.environment.Stdout.Write(dump)
				return err
			}
			// Rows may be personal data: the file is for its owner only.
			if err := writeDump(output, dump); err != nil {
				return fmt.Errorf("write %s: %w", output, err)
			}
			cli.printf("Wrote %s\n", output)
			return nil
		},
	}
	command.Flags().StringVarP(&output, "output", "o", "", "file to write, standard output by default")
	command.Flags().StringVar(&output, "file", "", "alias for --output")
	command.MarkFlagsMutuallyExclusive("file", "output")
	command.Flags().StringArrayVar(&schemas, "schema", nil, "schema to dump, repeatable; all application schemas by default")
	command.Flags().BoolVar(&dataOnly, "data-only", false, "write the rows as INSERT statements, ready for baseveo/seed.sql, instead of the schema")
	return command
}

func (cli *cli) typesCommand() *cobra.Command {
	var output string
	command := &cobra.Command{
		Use:   "types",
		Short: "Write zod schemas of the exposed tables, views and functions, for the TypeScript SDK",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			config, secrets, _, err := cli.load()
			if err != nil {
				return err
			}
			pool, err := cli.connect(command.Context(), config, secrets)
			if err != nil {
				return err
			}
			defer pool.Close()
			relations, err := typegen.Read(command.Context(), pool, config.Database.Schema)
			if err != nil {
				return err
			}
			callable, err := typegen.ReadFunctions(command.Context(), pool, config.Database.Schema)
			if err != nil {
				return err
			}
			rendered, err := typegen.Render(config.Database.Schema, relations, callable)
			if err != nil {
				return err
			}
			if output == "" {
				cli.printf("%s", rendered)
				return nil
			}
			if err := os.WriteFile(output, []byte(rendered), 0o644); err != nil { //nolint:gosec // generated code is committed and shared, not secret
				return fmt.Errorf("write %s: %w", output, err)
			}
			cli.printf("Wrote %s\n", output)
			return nil
		},
	}
	command.Flags().StringVarP(&output, "output", "o", "", "file to write, standard output by default")
	return command
}

// Replace an existing seed file without inheriting its permissions or following a symlink.
func writeDump(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".baseveo-dump-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
