package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"holaclaw/internal/api/gen"
)

// newSessionsCmd is the sessions group, through the API (docs/sessions.md §1).
func newSessionsCmd(c *cli) *cobra.Command {
	cmd := &cobra.Command{Use: "sessions", Short: "list your sessions, archive, unarchive or delete them"}

	list := &cobra.Command{Use: "list", Short: "list your sessions that are not archived, newest first", Args: cobra.NoArgs}
	listConn := c.connFlags(list)
	all := list.Flags().BoolP("all", "a", false, "list the archived sessions too")
	quiet := list.Flags().BoolP("quiet", "q", false, "print only the ids, one per line")
	list.RunE = func(cmd *cobra.Command, _ []string) error {
		format := sessionsTable
		if *quiet {
			format = sessionsIDs
		}
		scope := sessionsUnarchived
		if *all {
			scope = sessionsAll
		}
		return cmdSessionsList(cmd.Context(), c, listConn, scope, format)
	}

	archive := &cobra.Command{
		Use:   "archive <id>...",
		Short: "archive sessions: kept, but out of the way",
		Args:  cobra.MinimumNArgs(1),
	}
	archiveConn := c.connFlags(archive)
	archive.RunE = func(cmd *cobra.Command, args []string) error {
		return cmdSessionsArchive(cmd.Context(), c, archiveConn, args, gen.SessionUpdate{Archived: true})
	}

	unarchive := &cobra.Command{Use: "unarchive <id>...", Short: "unarchive sessions", Args: cobra.MinimumNArgs(1)}
	unarchiveConn := c.connFlags(unarchive)
	unarchive.RunE = func(cmd *cobra.Command, args []string) error {
		return cmdSessionsArchive(cmd.Context(), c, unarchiveConn, args, gen.SessionUpdate{Archived: false})
	}

	del := &cobra.Command{
		Use:   "delete <id>...",
		Short: "delete archived sessions, with their transcripts and their traces",
		Args:  cobra.MinimumNArgs(1),
	}
	delConn := c.connFlags(del)
	force := del.Flags().BoolP("force", "f", false, "delete the sessions that are not archived too")
	del.RunE = func(cmd *cobra.Command, args []string) error {
		which := deleteArchived
		if *force {
			which = deleteAny
		}
		return cmdSessionsDelete(cmd.Context(), c, delConn, args, which)
	}

	cmd.AddCommand(list, archive, unarchive, del)
	return cmd
}

// sessionsScope is which sessions sessions list prints.
type sessionsScope int

const (
	sessionsUnarchived sessionsScope = iota
	sessionsAll
)

// sessionsFormat is what sessions list prints for each session.
type sessionsFormat int

const (
	sessionsTable sessionsFormat = iota
	sessionsIDs
)

func cmdSessionsList(ctx context.Context, c *cli, cn *conn, scope sessionsScope, format sessionsFormat) error {
	client, err := cn.dial(ctx)
	if err != nil {
		return err
	}
	sessions, err := client.ListSessions(ctx, gen.ListSessionsParams{})
	if err != nil {
		return err
	}
	// The API lists them all, archived or not, in the order they were created.
	if scope == sessionsUnarchived {
		sessions = slices.DeleteFunc(sessions, func(s gen.Session) bool { return s.ArchivedAt != nil })
	}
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

// eachSession runs do on every id, in order. One that fails does not stop the
// rest: the error names each id that failed.
func eachSession(ids []string, do func(id string) error) error {
	var errs []error
	for _, id := range ids {
		if err := do(id); err != nil {
			errs = append(errs, fmt.Errorf("session %s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// cmdSessionsArchive archives or unarchives sessions, as the update says.
// The daemon takes either state twice, so this does too.
func cmdSessionsArchive(ctx context.Context, c *cli, cn *conn, ids []string, in gen.SessionUpdate) error {
	client, err := cn.dial(ctx)
	if err != nil {
		return err
	}
	return eachSession(ids, func(id string) error {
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
	})
}

// sessionsDelete is which sessions sessions delete takes.
type sessionsDelete int

const (
	deleteArchived sessionsDelete = iota
	deleteAny
)

// cmdSessionsDelete deletes sessions. The API deletes any session: that an
// unarchived one is refused without --force is this command's own guard
// against deleting a conversation still in use.
func cmdSessionsDelete(ctx context.Context, c *cli, cn *conn, ids []string, which sessionsDelete) error {
	client, err := cn.dial(ctx)
	if err != nil {
		return err
	}
	return eachSession(ids, func(id string) error {
		if which == deleteArchived {
			sess, err := client.GetSession(ctx, id)
			if err != nil {
				return err
			}
			if sess.ArchivedAt == nil {
				return errors.New("not archived: archive it first, or pass --force")
			}
		}
		if err := client.DeleteSession(ctx, id); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(c.stdout, "deleted %s\n", id)
		return nil
	})
}
