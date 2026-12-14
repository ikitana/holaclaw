package main

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"holaclaw/internal/api"
	"holaclaw/internal/api/gen"
	"holaclaw/internal/config"
)

// newConfigCmd is the config file group. `config set` and `config unset`
// change a key through the daemon, and `config migrate` rewrites the
// directory itself (ARCHITECTURE.md §4); everything else here only reads.
func newConfigCmd(c *cli) *cobra.Command {
	cmd := &cobra.Command{Use: "config", Short: "set or unset a config key, migrate the config files, print their schema, or the keys the environment sets"}
	cmd.AddCommand(newConfigSetCmd(c), newConfigUnsetCmd(c), newConfigMigrateCmd(c), newConfigSchemaCmd(c), newConfigEnvCmd(c))
	return cmd
}

// configTarget is the flags that pick the file `config set` and `config
// unset` change: config.toml unless one of them says otherwise.
type configTarget struct {
	file  *string
	agent *string
}

func configTargetFlags(cmd *cobra.Command) configTarget {
	t := configTarget{
		file:  cmd.Flags().String("file", config.FileConfig, "the file the key is in: "+config.FileConfig+" or "+config.FileChannels),
		agent: cmd.Flags().String("agent", "", "the key is in this agent's "+config.FileAgent),
	}
	cmd.MarkFlagsMutuallyExclusive("file", "agent")
	return t
}

// path is the file as the API names it.
func (t configTarget) path() string {
	if *t.agent != "" {
		return path.Join("agents", *t.agent, config.FileAgent)
	}
	return *t.file
}

// newConfigSetCmd sets one key of a config file through the daemon, which
// validates the whole config before it writes.
func newConfigSetCmd(c *cli) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "set <key> <value>",
		Short: "set a config key through the daemon; it applies after a restart",
		Long: "Sets one key of " + config.FileConfig + ", or of the file --file or --agent names. The daemon\n" +
			"validates the whole config with the change in place and writes the file only\n" +
			"when it is valid; a file it rewrites loses its comments. The change applies\n" +
			"after `holaclaw restart`.\n\n" +
			"A key is a dotted key as in the config reference, with quotes around a name\n" +
			"that holds a dot: models.fast.context, 'policy.tools.\"browser.do\"'. A list is\n" +
			"its items separated by commas, or a TOML array. A table is a TOML inline\n" +
			"table, which replaces the whole table the key names:\n" +
			"models.fast '{ provider = \"local\", id = \"m\", context = 8192 }'.",
		Args: cobra.ExactArgs(2),
	}
	cn, target := c.connFlags(cmd), configTargetFlags(cmd)
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		file := target.path()
		v, err := config.ParseValue(file, args[0], args[1])
		if err != nil {
			return err
		}
		return cmdConfigEdit(cmd.Context(), c, cn, gen.ConfigEdit{File: file, Set: &map[string]any{args[0]: v}})
	}
	return cmd
}

// newConfigUnsetCmd removes one key, or one table, of a config file through
// the daemon.
func newConfigUnsetCmd(c *cli) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "unset <key>",
		Short: "remove a config key or table through the daemon; it applies after a restart",
		Args:  cobra.ExactArgs(1),
	}
	cn, target := c.connFlags(cmd), configTargetFlags(cmd)
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return cmdConfigEdit(cmd.Context(), c, cn, gen.ConfigEdit{File: target.path(), Unset: &[]string{args[0]}})
	}
	return cmd
}

// cmdConfigEdit sends one edit and says what came of it. A change the daemon
// refuses as invalid comes back as its config.Problems, which are printed as
// those of a config that does not load.
func cmdConfigEdit(ctx context.Context, c *cli, cn *conn, in gen.ConfigEdit) error {
	client, err := cn.dial(ctx)
	if err != nil {
		return err
	}
	out, err := client.EditConfig(ctx, in)
	if ps := editProblems(err); len(ps) > 0 {
		return ps
	}
	if err != nil {
		return err
	}
	if !out.RestartRequired {
		_, _ = fmt.Fprintf(c.stdout, "%s already says so; nothing changed\n", in.File)
		return nil
	}
	_, _ = fmt.Fprintf(c.stdout, "%s changed; restart the daemon to apply it: holaclaw restart\n", in.File)
	return nil
}

// editProblems is the config.Problems the daemon refused an edit for, when
// err is such a refusal.
func editProblems(err error) config.Problems {
	var ce *api.ClientError
	if !errors.As(err, &ce) {
		return nil
	}
	ps := make(config.Problems, 0, len(ce.Problems))
	for _, p := range ce.Problems {
		ps = append(ps, config.Problem{
			Code: p.Code, Severity: config.SeverityError, File: p.File, Key: deref(p.Key), Message: p.Message, Hint: deref(p.Hint),
		})
	}
	return ps
}

// newConfigEnvCmd prints the keys an environment variable may set, with
// their value and where it came from: the variable, config.toml or the
// default.
func newConfigEnvCmd(c *cli) *cobra.Command {
	return &cobra.Command{
		Use:   "env",
		Short: "print the keys an environment variable may set, their value and where it came from",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			cfg, err := config.Load(c.configDir)
			if err != nil {
				return err
			}
			tw := tabwriter.NewWriter(c.stdout, 0, 0, 2, ' ', 0)
			_, _ = fmt.Fprintln(tw, "KEY\tVALUE\tSOURCE")
			for _, o := range config.EnvOverrides {
				src := cfg.Sources[o.Key]
				if src == "env" {
					src = "$" + o.Env
				}
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", o.Key, cfg.Value(o.Key), src)
			}
			return tw.Flush()
		},
	}
}

// newConfigMigrateCmd prints the diff of migrating the config directory to
// the current version. Without --write nothing on disk changes.
func newConfigMigrateCmd(c *cli) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "migrate",
		Short: "print the migration of the config directory to the current version",
		Args:  cobra.NoArgs,
	}
	write := cmd.Flags().Bool("write", false, "write the migration (one timestamped backup is made first)")
	cmd.RunE = func(*cobra.Command, []string) error {
		diff, err := config.Migrate(c.configDir, *write)
		if err != nil {
			return err
		}
		if diff == "" {
			_, _ = fmt.Fprintf(c.stdout, "config is already at version %d; nothing to migrate\n", config.CurrentVersion)
			return nil
		}
		_, _ = fmt.Fprint(c.stdout, diff)
		if !*write {
			_, _ = fmt.Fprintln(c.stdout, "\n(dry run: nothing was written; re-run with --write)")
		}
		return nil
	}
	return cmd
}

// newConfigSchemaCmd prints the published JSON Schema of one config file.
func newConfigSchemaCmd(c *cli) *cobra.Command {
	return &cobra.Command{
		Use:   "schema <" + strings.Join(config.SchemaFiles(), "|") + ">",
		Short: "print the JSON Schema of one config file",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			body, err := config.Schema(args[0])
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(c.stdout, "%s\n", body)
			return nil
		},
	}
}
