package main

import (
	"context"
	"fmt"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

// newScratchCmd lists the scratch folders, and clears one, through the API
// (docs/sessions.md §8).
func newScratchCmd(c *cli) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "scratch",
		Short: "list the scratch folders of the conversations, or clear one",
		Long: "The scratch folder of a conversation is where its agent keeps working files. " +
			"It is deleted with its session: this lists every folder with its size and its last change.",
		Args: cobra.NoArgs,
	}
	listConn := c.connFlags(cmd)
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		return cmdScratchList(cmd.Context(), c, listConn)
	}

	clear := &cobra.Command{
		Use:   "clear <agent> <session>",
		Short: "delete the scratch folder of one conversation, by its session id",
		Long: "Deletes the scratch folder of one conversation and everything in it. " +
			"A turn that is running in that conversation is stopped first.",
		Args: cobra.ExactArgs(2),
	}
	clearConn := c.connFlags(clear)
	clear.RunE = func(cmd *cobra.Command, args []string) error {
		return cmdScratchClear(cmd.Context(), c, clearConn, args[0], args[1])
	}

	cmd.AddCommand(clear)
	return cmd
}

func cmdScratchList(ctx context.Context, c *cli, cn *conn) error {
	client, err := cn.dial(ctx)
	if err != nil {
		return err
	}
	folders, err := client.ListScratch(ctx)
	if err != nil {
		return err
	}
	if len(folders) == 0 {
		_, _ = fmt.Fprintln(c.stdout, "no scratch folders")
		return nil
	}
	w := tabwriter.NewWriter(c.stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "AGENT\tSESSION\tSIZE\tCHANGED")
	for _, f := range folders {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%d\t%s\n", f.Agent, f.Id, f.Size, stamp(f.ModifiedAt))
	}
	return w.Flush()
}

// cmdScratchClear deletes the scratch folder of one session of an agent.
func cmdScratchClear(ctx context.Context, c *cli, cn *conn, agent, session string) error {
	client, err := cn.dial(ctx)
	if err != nil {
		return err
	}
	if err := client.ClearScratch(ctx, agent, session); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(c.stdout, "cleared %s %s\n", agent, session)
	return nil
}
