package command

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/cobra"

	"github.com/baseveo/baseveo-go/migrate"

	"github.com/baseveo/baseveo-cli/internal/migration"
	"github.com/baseveo/baseveo-cli/internal/project"
)

// databaseURLVariable names the database of db push --remote. There is no flag for it: a flag
// would leave the password in the shell history and in the process list.
const databaseURLVariable = "BASEVEO_DB_URL"

var (
	errNoDatabaseURL = errors.New(databaseURLVariable + " is not set: export the URL of the database, " +
		"for example postgres://baseveo_api:<password>@127.0.0.1:54329/baseveo")
	// The driver's own message may quote a part of the password it could not tell apart.
	errInvalidDatabaseURL = errors.New(databaseURLVariable + " is not a valid database URL: " +
		"write it as postgres://user:password@host:port/database, with the special characters of the password percent-encoded")
	errSeveralHosts = errors.New(databaseURLVariable + " names several hosts: name the one to apply the migrations to")
	errNotEncrypted = errors.New("the database is not on this machine and the connection is not encrypted: " +
		"use an SSH tunnel to the server's loopback, or sslmode=verify-full")
	errNotBaseveo = errors.New("this database has no baseveo schema: is " + databaseURLVariable + " the database of a Baseveo server?")
)

type pushOptions struct {
	dryRun bool
	// target is the remote database, empty for the local one.
	target string
	// confirmed skips the question asked before changing a remote database.
	confirmed bool
}

func (cli *cli) pushCommand() *cobra.Command {
	var (
		remote  bool
		options pushOptions
	)
	command := &cobra.Command{
		Use:   "push",
		Short: "Apply the pending migrations to the local database, or with --remote to a server's",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			if remote {
				return cli.pushRemote(command.Context(), options)
			}
			config, secrets, _, err := cli.load()
			if err != nil {
				return err
			}
			return cli.push(command.Context(), config, secrets, options)
		},
	}
	command.Flags().BoolVar(&remote, "remote", false, "apply them to the database named by the "+databaseURLVariable+" environment variable")
	command.Flags().BoolVar(&options.dryRun, "dry-run", false, "print the pending migrations and apply nothing")
	command.Flags().BoolVar(&options.confirmed, "yes", false, "with --remote, do not ask for confirmation")
	return command
}

// push applies the pending migrations to the local database.
func (cli *cli) push(ctx context.Context, config project.Config, secrets project.Secrets, options pushOptions) error {
	pool, err := cli.connect(ctx, config, secrets)
	if err != nil {
		return err
	}
	defer pool.Close()
	return cli.pushTo(ctx, pool, options)
}

// pushRemote applies the pending migrations to the database named by the environment. It reads
// config.yaml alone: baseveo/.env holds local secrets, which a CI checkout does not have.
func (cli *cli) pushRemote(ctx context.Context, options pushOptions) error {
	config, err := project.LoadConfig(cli.root)
	if err != nil {
		return err
	}
	remote, err := parseRemoteDatabase(cli.environment.Getenv(databaseURLVariable), config.Database.Schema)
	if err != nil {
		return err
	}
	options.target = remote.address() + "/" + remote.pool.ConnConfig.Database
	return remote.redact(cli.pushToRemote(ctx, remote, options))
}

func (cli *cli) pushToRemote(ctx context.Context, remote remoteDatabase, options pushOptions) error {
	pool, err := openPool(ctx, remote.pool)
	if err != nil {
		return fmt.Errorf("reach the database at %s (is the SSH tunnel open?): %w", remote.address(), err)
	}
	defer pool.Close()
	var isBaseveo bool
	if err := pool.QueryRow(ctx, "SELECT to_regprocedure('baseveo.user_id()') IS NOT NULL").Scan(&isBaseveo); err != nil {
		return fmt.Errorf("look for the baseveo schema: %w", err)
	}
	if !isBaseveo {
		return errNotBaseveo
	}
	if err := migration.CheckTarget(ctx, pool); err != nil {
		return err
	}
	return cli.pushTo(ctx, pool, options)
}

func (cli *cli) pushTo(ctx context.Context, pool *pgxpool.Pool, options pushOptions) error {
	files := os.DirFS(filepath.Join(cli.root, filepath.FromSlash(project.MigrationsFolder)))
	pending, err := migration.Pending(ctx, pool, files)
	if err != nil {
		return err
	}
	return cli.applyPending(pending, options, func() error { return migration.Push(ctx, pool, files, pending) })
}

// applyPending shows the pending migrations when asked to, or before changing a remote
// database, then calls apply unless the user stops there. apply pushes exactly this batch or
// nothing, so only a successful apply announces it.
func (cli *cli) applyPending(pending []migrate.Migration, options pushOptions, apply func() error) error {
	if len(pending) == 0 {
		cli.printf("No pending migration.\n")
		return nil
	}
	if options.target != "" {
		cli.printf("Database: %s\n", options.target)
	}
	if options.target != "" || options.dryRun {
		cli.printf("Pending migrations:\n")
		for _, pendingMigration := range pending {
			// The digest ties the confirmation to the content: a file edited afterwards is refused.
			cli.printf("  %s  sha256 %s\n", pendingMigration.Version, pendingMigration.Digest[:12])
		}
	}
	if options.dryRun {
		return nil
	}
	if options.target != "" && !options.confirmed {
		cli.printf("Type yes to apply them: ")
		if err := cli.confirm(); err != nil {
			return err
		}
	}
	if err := apply(); err != nil {
		if errors.Is(err, migrate.ErrPlanChanged) {
			return fmt.Errorf("apply migrations, none was applied: %w: show them again with db push --dry-run", err)
		}
		return fmt.Errorf("apply migrations, none was applied: %w", err)
	}
	for _, appliedMigration := range pending {
		cli.printf("Applied %s\n", appliedMigration.Version)
	}
	return nil
}

// confirm reads the answer to a question that was just printed: anything but yes cancels.
func (cli *cli) confirm() error {
	answer, err := bufio.NewReader(cli.environment.Stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read the answer: %w", err)
	}
	if strings.TrimSpace(answer) != "yes" {
		return ErrCancelled
	}
	return nil
}

// remoteDatabase is the database named by BASEVEO_DB_URL, checked before any connection.
type remoteDatabase struct {
	url  string
	pool *pgxpool.Config
}

func parseRemoteDatabase(databaseURL, schema string) (remoteDatabase, error) {
	if databaseURL == "" {
		return remoteDatabase{}, errNoDatabaseURL
	}
	// With a second @, the end of an unencoded password would be read as the host, and printed.
	isURL := strings.HasPrefix(databaseURL, "postgres://") || strings.HasPrefix(databaseURL, "postgresql://")
	if !isURL || strings.Count(databaseURL, "@") > 1 {
		return remoteDatabase{}, errInvalidDatabaseURL
	}
	poolConfig, err := project.PoolConfig(databaseURL, schema)
	if err != nil {
		return remoteDatabase{}, errInvalidDatabaseURL
	}
	connection := poolConfig.ConnConfig
	encrypted := connection.TLSConfig != nil
	// sslmode=prefer and sslmode=allow add a second attempt, one of the two being in clear.
	for _, fallback := range connection.Fallbacks {
		if fallback.Host != connection.Host || fallback.Port != connection.Port {
			return remoteDatabase{}, errSeveralHosts
		}
		encrypted = encrypted && fallback.TLSConfig != nil
	}
	if !encrypted && !isLoopback(connection.Host) {
		return remoteDatabase{}, errNotEncrypted
	}
	return remoteDatabase{url: databaseURL, pool: poolConfig}, nil
}

func isLoopback(host string) bool {
	return host == "localhost" || net.ParseIP(host).IsLoopback()
}

// address is user@host:port, without the password.
func (remote remoteDatabase) address() string {
	connection := remote.pool.ConnConfig
	return connection.User + "@" + net.JoinHostPort(connection.Host, strconv.Itoa(int(connection.Port)))
}

// redact removes the URL and its password from an error. An error without them is returned as
// it is, so callers can still inspect it.
func (remote remoteDatabase) redact(err error) error {
	if err == nil {
		return nil
	}
	redacted := strings.ReplaceAll(err.Error(), remote.url, databaseURLVariable)
	if password := remote.pool.ConnConfig.Password; password != "" {
		redacted = strings.ReplaceAll(redacted, password, "xxxxx")
		redacted = strings.ReplaceAll(redacted, url.QueryEscape(password), "xxxxx")
		redacted = strings.ReplaceAll(redacted, url.PathEscape(password), "xxxxx")
	}
	if redacted == err.Error() {
		return err
	}
	return errors.New(redacted)
}
