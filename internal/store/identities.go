package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"holaclaw/internal/event"
	"holaclaw/internal/store/storedb"
)

// CreateIdentity inserts an identity. CreatedAt defaults to now, ID to a fresh
// ULID, Kind to a user and Status to confirmed; a confirmed user's Role
// defaults to RoleUser. A pending identity or a room with a role, or any
// identity with RoleGuest, is an error.
func (s *SQLite) CreateIdentity(ctx context.Context, i Identity) error {
	if i.Role == RoleGuest {
		return errors.New("store: create identity: guest is not an identity role")
	}
	if i.ID == "" {
		i.ID = event.NewID()
	}
	if i.Kind == "" {
		i.Kind = KindUser
	}
	if i.Status == "" {
		i.Status = StatusConfirmed
	}
	if i.Kind == KindUser && i.Status == StatusConfirmed && i.Role == "" {
		i.Role = RoleUser
	}
	if i.Pending() && i.Role != "" {
		return errors.New("store: create identity: a pending identity has no role")
	}
	if i.Kind == KindRoom && i.Role != "" {
		return errors.New("store: create identity: a room has no role")
	}
	err := s.write(func(q *storedb.Queries) error {
		return q.InsertIdentity(ctx, storedb.InsertIdentityParams{
			ID:         string(i.ID),
			Kind:       string(i.Kind),
			Name:       i.Name,
			Role:       nullRole(i.Role),
			Status:     string(i.Status),
			ApprovedAt: nullTime(i.ApprovedAt),
			ApprovedBy: nullID(i.ApprovedBy),
			CreatedAt:  ms(i.CreatedAt),
		})
	})
	if err != nil {
		return fmt.Errorf("store: create identity: %w", err)
	}
	return nil
}

func nullRole(r Role) *string {
	if r == "" {
		return nil
	}
	v := string(r)
	return &v
}

// fromIdentityRow maps a generated row to an Identity.
func fromIdentityRow(r storedb.Identity) Identity {
	i := Identity{
		ID:         event.ID(r.ID),
		Kind:       IdentityKind(r.Kind),
		Name:       r.Name,
		Status:     IdentityStatus(r.Status),
		ApprovedAt: timePtr(r.ApprovedAt),
		ApprovedBy: fromNullID(r.ApprovedBy),
		CreatedAt:  fromMS(r.CreatedAt),
	}
	if r.Role != nil {
		i.Role = Role(*r.Role)
	}
	return i
}

func (s *SQLite) GetIdentity(ctx context.Context, id event.ID) (Identity, error) {
	i, err := IdentityIn(ctx, s.db, id)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Identity{}, fmt.Errorf("store: get identity: %w", err)
	}
	return i, err
}

// IdentityIn is GetIdentity as q sees it.
func IdentityIn(ctx context.Context, q Querier, id event.ID) (Identity, error) {
	r, err := storedb.New(q).GetIdentity(ctx, string(id))
	if errors.Is(err, sql.ErrNoRows) {
		return Identity{}, ErrNotFound
	}
	if err != nil {
		return Identity{}, err
	}
	return fromIdentityRow(r), nil
}

func (s *SQLite) ListIdentities(ctx context.Context) ([]Identity, error) {
	rows, err := s.q().ListIdentities(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: list identities: %w", err)
	}
	var out []Identity
	for _, r := range rows {
		out = append(out, fromIdentityRow(r))
	}
	return out, nil
}

// DeleteIdentity removes the identity; its bindings, API tokens and invites
// cascade, sessions keep their rows with a null user.
func (s *SQLite) DeleteIdentity(ctx context.Context, id event.ID) error {
	n, err := s.writeRows(func(q *storedb.Queries) (int64, error) { return q.DeleteIdentity(ctx, string(id)) })
	if err != nil {
		return fmt.Errorf("store: delete identity: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// BindingIdentityIn returns the identity holding one binding as q sees it, in
// one query, or ErrNotFound when no binding holds the alias.
func BindingIdentityIn(ctx context.Context, q Querier, channel, alias string) (Identity, error) {
	r, err := storedb.New(q).GetBindingIdentity(ctx, storedb.GetBindingIdentityParams{Channel: channel, Alias: alias})
	if errors.Is(err, sql.ErrNoRows) {
		return Identity{}, ErrNotFound
	}
	if err != nil {
		return Identity{}, err
	}
	return fromIdentityRow(r.Identity), nil
}

// GetRoom returns the room identity bound to a conversation.
func (s *SQLite) GetRoom(ctx context.Context, channel, conversation string) (Identity, error) {
	i, err := roomIn(ctx, s.db, channel, conversation)
	if err != nil && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrAliasLinked) {
		return Identity{}, fmt.Errorf("store: get room: %w", err)
	}
	return i, err
}

// roomIn is GetRoom as q sees it. The binding is read first and the identity
// by id, so a binding a user holds is told apart from no binding at all.
func roomIn(ctx context.Context, q Querier, channel, conversation string) (Identity, error) {
	id, err := storedb.New(q).GetBindingIdentityID(ctx, storedb.GetBindingIdentityIDParams{Channel: channel, Alias: conversation})
	if errors.Is(err, sql.ErrNoRows) {
		return Identity{}, ErrNotFound
	}
	if err != nil {
		return Identity{}, err
	}
	i, err := IdentityIn(ctx, q, event.ID(id))
	if err != nil {
		return Identity{}, err
	}
	if i.Kind != KindRoom {
		return Identity{}, fmt.Errorf("%w: %s/%s is not a room's", ErrAliasLinked, channel, conversation)
	}
	return i, nil
}

// EnsureRoom returns the room of a conversation, creating it pending, and
// reports whether this call created it.
func (s *SQLite) EnsureRoom(ctx context.Context, channel, conversation string, at time.Time) (Identity, bool, error) {
	var (
		i       Identity
		created bool
	)
	err := s.writeTx(ctx, func(tx *sql.Tx) error {
		var err error
		i, created, err = ensureRoomIn(ctx, tx, channel, conversation, at)
		return err
	})
	if err != nil && !errors.Is(err, ErrAliasLinked) {
		return Identity{}, false, fmt.Errorf("store: ensure room: %w", err)
	}
	return i, created, err
}

// ensureRoomIn is EnsureRoom inside a transaction. The room is named after its
// conversation until someone confirms it.
func ensureRoomIn(ctx context.Context, tx *sql.Tx, channel, conversation string, at time.Time) (Identity, bool, error) {
	if channel == "" || conversation == "" {
		return Identity{}, false, errors.New("channel and conversation are required")
	}
	i, err := roomIn(ctx, tx, channel, conversation)
	if !errors.Is(err, ErrNotFound) {
		return i, false, err
	}
	created := fromMS(ms(at))
	i = Identity{ID: event.NewIDAt(created), Kind: KindRoom, Name: conversation, Status: StatusPending, CreatedAt: created}
	q := storedb.New(tx)
	if err := q.InsertIdentity(ctx, storedb.InsertIdentityParams{
		ID: string(i.ID), Kind: string(i.Kind), Name: i.Name, Status: string(i.Status), CreatedAt: ms(at),
	}); err != nil {
		return Identity{}, false, err
	}
	if err := q.InsertBinding(ctx, storedb.InsertBindingParams{
		Channel: channel, Alias: conversation, IdentityID: string(i.ID), CreatedAt: ms(at),
	}); err != nil {
		return Identity{}, false, err
	}
	return i, true, nil
}

// RoomChange says what approving a room did to it.
type RoomChange struct {
	// Created reports that the room did not exist and approving created it.
	Created bool
	// Approved reports that this call approved it.
	Approved bool
}

// ApproveRoom approves the room of a conversation, creating it when needed.
func (s *SQLite) ApproveRoom(ctx context.Context, channel, conversation string, by event.ID, at time.Time) (Identity, RoomChange, error) {
	var (
		i      Identity
		change RoomChange
	)
	err := s.writeTx(ctx, func(tx *sql.Tx) error {
		var err error
		i, change, err = ApproveRoomIn(ctx, tx, channel, conversation, by, at)
		return err
	})
	if err != nil && !errors.Is(err, ErrAliasLinked) && !errors.Is(err, ErrRoomDisabled) {
		return Identity{}, RoomChange{}, fmt.Errorf("store: approve room: %w", err)
	}
	return i, change, err
}

// ApproveRoomIn is ApproveRoom inside a transaction, so a room invite and the room
// it approves stand or fall together.
func ApproveRoomIn(ctx context.Context, tx *sql.Tx, channel, conversation string, by event.ID, at time.Time) (Identity, RoomChange, error) {
	i, created, err := ensureRoomIn(ctx, tx, channel, conversation, at)
	switch {
	case err != nil:
		return Identity{}, RoomChange{}, err
	case i.Disabled():
		return i, RoomChange{}, ErrRoomDisabled
	case i.Approved():
		return i, RoomChange{}, nil
	}
	t := fromMS(ms(at))
	if err := storedb.New(tx).ApproveIdentity(ctx, storedb.ApproveIdentityParams{
		ApprovedAt: nullTime(&t), ApprovedBy: nullID(by), ID: string(i.ID),
	}); err != nil {
		return Identity{}, RoomChange{}, err
	}
	i.ApprovedAt, i.ApprovedBy = &t, by
	return i, RoomChange{Created: created, Approved: true}, nil
}

// Querier is a *sql.DB or a *sql.Tx: what the generated queries run on.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	PrepareContext(ctx context.Context, query string) (*sql.Stmt, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// ResolveAliases matches one envelope's aliases on channel as q sees them
// (docs/identity.md §2). The owners of the aliases are tried in envelope
// order and the first trusted one wins. An owner is not trusted when one of
// the envelope's aliases it does not hold falls in a namespace where it
// already holds another: that alias would be its second id there, the mark of
// a recycled phone number. namespaces are the channel's declared alias
// prefixes; an alias is in the longest one it starts with, and an alias in
// none is never a conflict. ErrNotFound when no owner is trusted.
//
// An alias a room holds never resolves a sender and isn't free either: a
// conversation id on someone's envelope must not speak as the room or take its
// binding.
//
// The owners and each owner's held aliases are read in separate queries, and
// they must see one snapshot: an alias linked by a concurrent envelope between
// the two would be free in one and held in the other, and the owner would be
// refused as recycled. Given a *sql.DB, the reads run in one read transaction.
func ResolveAliases(ctx context.Context, q Querier, channel string, aliases, namespaces []string) (Resolution, error) {
	var r Resolution
	aliases = uniqueAliases(aliases)
	if channel == "" || len(aliases) == 0 {
		return r, ErrNotFound
	}
	if db, ok := q.(*sql.DB); ok {
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return r, fmt.Errorf("store: resolve aliases: %w", err)
		}
		defer func() { _ = tx.Rollback() }()
		q = tx
	}
	owners, rooms, err := aliasOwners(ctx, q, channel, aliases)
	if err != nil {
		return r, fmt.Errorf("store: resolve aliases: %w", err)
	}
	tried := map[event.ID]bool{}
	for _, a := range aliases {
		iid, ok := owners[a]
		if !ok || tried[iid] || rooms[iid] {
			continue
		}
		tried[iid] = true
		held, err := heldAliases(ctx, q, channel, iid)
		if err != nil {
			return r, fmt.Errorf("store: resolve aliases: %w", err)
		}
		if c := recycled(aliases, owners, iid, held, namespaces); len(c) > 0 {
			r.Conflicts = append(r.Conflicts, c...)
			continue
		}
		i, err := IdentityIn(ctx, q, iid)
		if err != nil {
			return r, fmt.Errorf("store: resolve aliases: %w", err)
		}
		r.Identity, r.Matched = i, a
		break
	}
	for _, a := range aliases {
		iid, ok := owners[a]
		switch {
		case !ok:
			r.Free = append(r.Free, a)
		case r.Identity.ID != "" && iid != r.Identity.ID && !tried[iid]:
			// An owner tried and not trusted is already reported.
			r.Conflicts = append(r.Conflicts, AliasConflict{Alias: a, IdentityID: iid})
		}
	}
	if r.Identity.ID == "" {
		return r, ErrNotFound
	}
	return r, nil
}

// ResolveAndLink is ResolveAliases followed, in the same transaction, by
// linking the free aliases to the identity found. Ids from one envelope come
// from one authenticated sender; ids from different envelopes are never
// joined. A disabled identity links nothing.
func (s *SQLite) ResolveAndLink(ctx context.Context, channel string, aliases []string, display string, namespaces []string) (Resolution, error) {
	// Most messages have nothing to link: answer those without the write
	// lock, and redo the whole resolve under it otherwise.
	r, err := ResolveAliases(ctx, s.db, channel, aliases, namespaces)
	switch {
	case errors.Is(err, ErrNotFound):
		return r, err
	case err != nil:
		return Resolution{}, err
	case len(r.Free) == 0 || r.Identity.Disabled():
		return r, nil
	}
	now := time.Now().UnixMilli()
	err = s.writeTx(ctx, func(tx *sql.Tx) error {
		var err error
		if r, err = ResolveAliases(ctx, tx, channel, aliases, namespaces); err != nil {
			return err
		}
		if r.Identity.Disabled() {
			return nil
		}
		for _, a := range r.Free {
			if err := storedb.New(tx).InsertBinding(ctx, storedb.InsertBindingParams{
				Channel: channel, Alias: a, IdentityID: string(r.Identity.ID), Display: display, CreatedAt: now,
			}); err != nil {
				return fmt.Errorf("store: resolve and link: %w", err)
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Resolution{}, err
	}
	return r, err
}

func uniqueAliases(aliases []string) []string {
	out := make([]string, 0, len(aliases))
	seen := map[string]bool{}
	for _, a := range aliases {
		if a != "" && !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	return out
}

// aliasOwners maps each linked alias to its identity, and says which of those
// identities are rooms.
func aliasOwners(ctx context.Context, q Querier, channel string, aliases []string) (map[string]event.ID, map[event.ID]bool, error) {
	rows, err := storedb.New(q).ListAliasOwners(ctx, storedb.ListAliasOwnersParams{Channel: channel, Aliases: aliases})
	if err != nil {
		return nil, nil, err
	}
	out, rooms := map[string]event.ID{}, map[event.ID]bool{}
	for _, r := range rows {
		out[r.Alias] = event.ID(r.IdentityID)
		rooms[event.ID(r.IdentityID)] = IdentityKind(r.Kind) == KindRoom
	}
	return out, rooms, nil
}

// heldAliases lists the aliases an identity holds on channel.
func heldAliases(ctx context.Context, q Querier, channel string, iid event.ID) ([]string, error) {
	return storedb.New(q).ListHeldAliases(ctx, storedb.ListHeldAliasesParams{Channel: channel, IdentityID: string(iid)})
}

// recycled lists the envelope aliases iid does not hold whose namespace it
// already holds another alias in.
func recycled(aliases []string, owners map[string]event.ID, iid event.ID, held, namespaces []string) []AliasConflict {
	var out []AliasConflict
	for _, a := range aliases {
		ns := namespaceOf(a, namespaces)
		if ns == "" || owners[a] == iid {
			continue
		}
		for _, h := range held {
			if namespaceOf(h, namespaces) == ns {
				out = append(out, AliasConflict{Alias: a, IdentityID: iid, Held: h})
				break
			}
		}
	}
	return out
}

// namespaceOf returns the longest declared namespace alias starts with, so
// "wa:lid:1" is in "wa:lid:" and not in "wa:".
func namespaceOf(alias string, namespaces []string) string {
	best := ""
	for _, ns := range namespaces {
		if ns != "" && len(ns) > len(best) && strings.HasPrefix(alias, ns) {
			best = ns
		}
	}
	return best
}
