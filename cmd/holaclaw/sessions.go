package main

import (
	"context"
	"fmt"
	"slices"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"holaclaw/internal/api/gen"
)

// newSessionsCmd is the sessions group, through the API (docs/sessions.md §1).
func newSessionsCmd(c *cli) *cobra.Command {
	cmd := &cobra.Command{Use: "sessions", Short: "list your sessions, archive or unarchive one"}

	list := &cobra.Command{Use: "list", Short: "list your sessions, newest first", Args: cobra.NoArgs}
	listConn := c.connFlags(list)
	quiet := list.Flags().BoolP("quiet", "q", false, "print only the ids, one per line")
	list.RunE = func(cmd *cobra.Command, _ []string) error {
		format := sessionsTable
		if *quiet {
			format = sessionsIDs
		}
		return cmdSessionsList(cmd.Context(), c, listConn, format)
	}

	archive := &cobra.Command{
		Use:   "archive <id>",
		Short: "archive a session: kept, but out of the way",
		Args:  cobra.ExactArgs(1),
	}
	archiveConn := c.connFlags(archive)
	archive.RunE = func(cmd *cobra.Command, args []string) error {
		return cmdSessionsArchive(cmd.Context(), c, archiveConn, args[0], gen.SessionUpdate{Archived: true})
	}

	unarchive := &cobra.Command{Use: "unarchive <id>", Short: "unarchive a session", Args: cobra.ExactArgs(1)}
	unarchiveConn := c.connFlags(unarchive)
	unarchive.RunE = func(cmd *cobra.Command, args []string) error {
		return cmdSessionsArchive(cmd.Context(), c, unarchiveConn, args[0], gen.SessionUpdate{Archived: false})
	}

	cmd.AddCommand(list, archive, unarchive)
	return cmd
}

// sessionsFormat is what sessions list prints for each session.
type sessionsFormat int

const (
	sessionsTable sessionsFormat = iota
	sessionsIDs
)

func cmdSessionsList(ctx context.Context, c *cli, cn *conn, format sessionsFormat) error {
	client, err := cn.dial(ctx)
	if err != nil {
		return err
	}
	sessions, err := client.ListSessions(ctx, gen.ListSessionsParams{})
	if err != nil {
		return err
	}
	// The API lists them in the order they were created.
	slices.Reverse(sessions)
	if format == sessionsIDs {
		// Nothing but ids, and nothing at all with no sessions: the output
		// is for another command.
		for _, s := range sessions {
			_, _ = fmt.Fprintln(c.stdout, s.Id)
		}
		return nil
	}
	if len(sessions) == 0 {
		_, _ = fmt.Fprintln(c.stdout, "no sessions")
		return nil
	}
	w := tabwriter.NewWriter(c.stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "ID\tAGENT\tKIND\tCHANNEL\tUPDATED\tARCHIVED\tLAST MESSAGE")
	for _, s := range sessions {
		last := "-"
		if s.LastMessage != nil && deref(s.LastMessage.Text) != "" {
			last = oneLine(*s.LastMessage.Text)
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", s.Id, s.Agent, s.Kind, s.Origin.Channel,
			stamp(s.UpdatedAt), stampOrDash(s.ArchivedAt), last)
	}
	return w.Flush()
}

// cmdSessionsArchive archives or unarchives a session, as the update says.
// The daemon takes either state twice, so this does too.
func cmdSessionsArchive(ctx context.Context, c *cli, cn *conn, id string, in gen.SessionUpdate) error {
	client, err := cn.dial(ctx)
	if err != nil {
		return err
	}
	sess, err := client.UpdateSession(ctx, id, in)
	if err != nil {
		return err
	}
	done := "unarchived"
	if sess.ArchivedAt != nil {
		done = "archived"
	}
	_, _ = fmt.Fprintf(c.stdout, "%s %s\n", done, sess.Id)
	return nil
}
