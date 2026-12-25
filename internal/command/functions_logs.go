package command

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/baseveo/baseveo-cli/internal/functions"
)

const (
	filesInterval = 500 * time.Millisecond
	logsInterval  = time.Second
)

// reader prints the records of functions, each one once.
type reader struct {
	cli    *cli
	target target
	filter url.Values
	shown  map[string]bool
}

func (cli *cli) newReader(target target, filter url.Values) *reader {
	return &reader{cli: cli, target: target, filter: filter, shown: map[string]bool{}}
}

// next prints the finished calls that were not shown yet, the oldest first. Without show it only
// remembers them.
func (reader *reader) next(ctx context.Context, show bool) error {
	list, err := reader.target.client.Executions(ctx, reader.filter)
	if err != nil {
		return err
	}
	present := map[string]bool{}
	for _, one := range slices.Backward(list) {
		if one.FinishedAt == nil {
			continue
		}
		present[one.ID] = true
		if reader.shown[one.ID] || !show {
			continue
		}
		full, err := reader.target.client.Execution(ctx, one.ID)
		if err != nil {
			return err
		}
		reader.print(full)
	}
	reader.shown = present
	return nil
}

func (reader *reader) print(one functions.Execution) {
	result := one.Status
	if one.Failure != nil {
		result += " (" + *one.Failure + ")"
	}
	if one.Response != nil && *one.Response > 0 {
		result += " " + strconv.Itoa(*one.Response)
	}
	version, duration := "", ""
	if one.Version != nil {
		version = fmt.Sprintf(" v%d", *one.Version)
	}
	if one.DurationMS != nil {
		duration = fmt.Sprintf(" %.0f ms", *one.DurationMS)
	}
	reader.cli.printf("%s %s%s %s %s%s\n", one.CreatedAt.Local().Format("15:04:05"), one.Function, version, one.Trigger, functions.Printable(result), duration)
	if one.Output == nil {
		return
	}
	for line := range strings.Lines(functions.Printable(strings.TrimRight(*one.Output, "\n"))) {
		reader.cli.printf("  | %s\n", strings.TrimRight(line, "\n"))
	}
}

func (cli *cli) functionsLogsCommand(open func(context.Context) (target, error)) *cobra.Command {
	var (
		follow, failed bool
		limit          int
	)
	command := &cobra.Command{
		Use:   "logs [name]",
		Short: "Print the last calls that wrote something or failed, and those in the background, with their output",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(command *cobra.Command, arguments []string) error {
			filter := url.Values{"limit": {strconv.Itoa(limit)}}
			if len(arguments) == 1 {
				if err := functions.CheckName(arguments[0]); err != nil {
					return err
				}
				filter.Set("function", arguments[0])
			}
			if failed {
				filter.Set("status", "failed")
			}
			target, err := open(command.Context())
			if err != nil {
				return err
			}
			reader := cli.newReader(target, filter)
			if err := reader.next(command.Context(), true); err != nil || !follow {
				return err
			}
			for wait(command.Context(), logsInterval) {
				if err := reader.next(command.Context(), true); err != nil && command.Context().Err() == nil {
					return err
				}
			}
			return nil
		},
	}
	command.Flags().BoolVarP(&follow, "follow", "f", false, "go on with the next calls, until Ctrl+C")
	command.Flags().BoolVar(&failed, "failed", false, "only the calls that failed")
	command.Flags().IntVar(&limit, "limit", 20, "how many calls, at most 200")
	return command
}

// wait returns false when the command must end.
func wait(ctx context.Context, delay time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(delay):
		return true
	}
}

func (cli *cli) functionsServeCommand(remote *bool) *cobra.Command {
	return &cobra.Command{
		Use:   "serve [name...]",
		Short: "Deploy the functions to the local stack at each change, and print their output",
		Long: "Deploy the functions to the local stack, again at each change of their files, and print their output, until Ctrl+C.\n\n" +
			"They run in the same sandbox, with the same limits, as on a server. baseveo/functions/<name>/.env holds their local secrets.",
		RunE: func(command *cobra.Command, names []string) error {
			if *remote {
				return errors.New("serve is for the local stack: use deploy --remote")
			}
			if _, err := cli.selectFunctions(names); err != nil {
				return err
			}
			target, err := cli.openTarget(command.Context(), false)
			if err != nil {
				return err
			}
			return cli.serve(command.Context(), target, names)
		},
	}
}

func (cli *cli) serve(ctx context.Context, target target, only []string) error {
	reader := cli.newReader(target, url.Values{"limit": {"50"}})
	if err := reader.next(ctx, false); err != nil {
		return err
	}
	deployed := map[string]uint64{}
	for first, last := true, time.Now(); first || wait(ctx, filesInterval); first = false {
		names, err := functions.Names(cli.root)
		if err != nil {
			return err
		}
		for _, name := range names {
			if len(only) > 0 && !slices.Contains(only, name) {
				continue
			}
			state, err := cli.fingerprint(name)
			if err != nil || deployed[name] == state {
				// An editor may be replacing a file: look again soon.
				continue
			}
			if err := cli.deployOnce(ctx, target, name); err != nil && ctx.Err() == nil {
				cli.printf("%s: %v\n", name, err)
			}
			// The bundle may have written the lock file, which is no change to deploy.
			if state, err = cli.fingerprint(name); err == nil {
				deployed[name] = state
			}
		}
		if first {
			cli.printf("Waiting for changes in %s. Ctrl+C stops it; the functions stay on the local stack.\n", functions.Folder)
		}
		if time.Since(last) >= logsInterval {
			last = time.Now()
			if err := reader.next(ctx, true); err != nil && ctx.Err() == nil {
				return err
			}
		}
	}
	return nil
}

func (cli *cli) deployOnce(ctx context.Context, target target, name string) error {
	upload, err := cli.prepare(ctx, target, name)
	if err != nil {
		return err
	}
	return cli.deployLocal(ctx, target, name, upload)
}

// fingerprint changes with the files of a function and those that functions share.
func (cli *cli) fingerprint(name string) (uint64, error) {
	folder := filepath.Join(cli.root, filepath.FromSlash(functions.Folder))
	digest := fnv.New64a()
	add := func(path string, information fs.FileInfo) {
		_, _ = fmt.Fprintln(digest, path, information.Size(), information.ModTime().UnixNano())
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		return 0, err
	}
	for _, entry := range entries {
		if entry.IsDir() && entry.Name() != name && !strings.HasPrefix(entry.Name(), "_") {
			continue
		}
		if err := filepath.WalkDir(filepath.Join(folder, entry.Name()), func(path string, found fs.DirEntry, err error) error {
			if err != nil || found.IsDir() {
				return err
			}
			information, err := found.Info()
			if err == nil {
				add(path, information)
			}
			return err
		}); err != nil {
			return 0, err
		}
	}
	return digest.Sum64(), nil
}

func (cli *cli) doctorCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check that this machine can run the local stack and isolate edge functions",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			_, _, local, err := cli.load()
			if err != nil {
				return err
			}
			host, err := local.PrepareFunctions(command.Context())
			if host.ServerVersion != "" {
				cli.printf("Docker engine %s, %s, cgroups v%s, AppArmor: %s\n", host.ServerVersion, host.Architecture, host.CgroupVersion, host.AppArmor())
			}
			if err != nil {
				return err
			}
			cli.printf("This machine has what edge functions need. Their service proves the isolation each time it starts.\n")
			return nil
		},
	}
}
