package connector

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"holaclaw/internal/auth/secrets"
	"holaclaw/internal/config"
	"holaclaw/internal/connector/oauth/oauthtest"
	"holaclaw/internal/store"
)

// keys makes the guard accept exactly these bearer keys.
func (h *harness) keys(ks ...string) {
	h.g.set(func(g *guard) {
		g.ok = map[string]bool{}
		for _, k := range ks {
			g.ok[k] = true
		}
	})
}

// bearer creates a bearer connector with key, which the server accepts.
func (h *harness) bearer(id, key string) Started {
	h.t.Helper()
	h.keys(key)
	s, err := h.m.Create(h.ctx, CreateRequest{ID: id, URL: h.srv.URL, Auth: "bearer", Token: key})
	if err != nil {
		h.t.Fatalf("create: %v", err)
	}
	return s
}

// A bearer create stores the key, checks the server with it and is connected
// at once: no discovery, no intent, and the key in no event.
func TestBearerCreate(t *testing.T) {
	h := newHarness(t)
	s := h.bearer("crm", "FAKEkey1")
	if s.AuthorizationURL != "" || !s.ExpiresAt.IsZero() || s.Connector.State != store.ConnectorConnected ||
		s.Connector.Auth != "bearer" || len(s.Connector.Tools) != 1 || s.Connector.Metadata != nil {
		t.Errorf("started = %+v", s)
	}
	if e := h.fileConnectors()["crm"]; e.Auth != "bearer" || e.URL != h.srv.URL || e.Scopes != nil || e.ClientID != "" {
		t.Errorf("entry = %+v", e)
	}
	if got := h.sec.Keys(secrets.Connectors, "crm"); !slices.Equal(got, []string{secrets.ConnectorAccessToken}) ||
		h.secret("crm", secrets.ConnectorAccessToken) != "FAKEkey1" {
		t.Errorf("auth.toml keys = %v", got)
	}
	if h.as.Count(oauthtest.PathPRM) != 0 || h.as.Count(oauthtest.PathToken) != 0 {
		t.Error("a bearer create ran discovery")
	}
	for _, r := range h.srv.Requests() {
		if r.Authorization != "Bearer FAKEkey1" {
			t.Errorf("%s %s sent Authorization %q", r.HTTPMethod, r.RPCMethod, r.Authorization)
		}
	}
	if got := h.events.statuses("crm"); !slices.Equal(got, []string{"pending/", "connected/"}) {
		t.Errorf("events = %v", got)
	}
	if strings.Contains(h.events.all(), fakeHit) {
		t.Error("the key reached an event")
	}
	if res, err := h.m.CallTool(h.ctx, "crm", "echo", nil); err != nil || res.Text != "hello" {
		t.Errorf("call = %+v %v", res, err)
	}
	if _, err := h.m.Create(h.ctx, CreateRequest{ID: "crm", URL: h.srv.URL, Auth: "bearer", Token: "FAKEkey1"}); !errors.Is(err, ErrExists) {
		t.Errorf("same id again: %v", err)
	}

	// It survives a restart as it is.
	h.restart()
	if st, d := h.state("crm"); st != store.ConnectorConnected || d != "" {
		t.Errorf("after restart: %s/%s", st, d)
	}
	if res, err := h.m.CallTool(h.ctx, "crm", "echo", nil); err != nil || res.Text != "hello" {
		t.Errorf("call after restart = %+v %v", res, err)
	}
}

// A create the server refuses, or cannot be asked, leaves nothing: no entry,
// no row and no key in auth.toml.
func TestBearerCreateFails(t *testing.T) {
	h := newHarness(t)
	h.keys("FAKEgood")
	_, err := h.m.Create(h.ctx, CreateRequest{ID: "crm", URL: h.srv.URL, Auth: "bearer", Token: "FAKEwrong"})
	if !errors.Is(err, ErrKeyRejected) || strings.Contains(err.Error(), fakeHit) || strings.Contains(err.Error(), "SERVERTEXT") {
		t.Errorf("wrong key: %v", err)
	}
	if h.events.last("crm") != "deleted/"+DetailKeyRejected {
		t.Errorf("events = %v", h.events.statuses("crm"))
	}
	h.gone("crm")

	h.g.set(func(g *guard) { g.down = true })
	if _, err := h.m.Create(h.ctx, CreateRequest{ID: "crm", URL: h.srv.URL, Auth: "bearer", Token: "FAKEgood"}); !errors.Is(err, ErrUnreachable) {
		t.Errorf("server down: %v", err)
	}
	if h.events.last("crm") != "deleted/"+DetailUnreachable {
		t.Errorf("events = %v", h.events.statuses("crm"))
	}
	h.gone("crm")

	// The server's tools cannot be cached: the key is not kept either.
	h.g.set(func(g *guard) { g.down = false })
	h.fs.failWhen(func(r store.Connector) bool { return r.ServerName != "" })
	if _, err := h.m.Create(h.ctx, CreateRequest{ID: "crm", URL: h.srv.URL, Auth: "bearer", Token: "FAKEgood"}); err == nil {
		t.Error("create with a failing store succeeded")
	}
	h.fs.failWhen(nil)
	h.gone("crm")
}

func TestBearerCreateRefusals(t *testing.T) {
	h := newHarness(t)
	for name, r := range map[string]CreateRequest{
		"no token":           {ID: "a", URL: h.srv.URL, Auth: "bearer"},
		"token, no auth":     {ID: "a", URL: h.srv.URL, Token: "FAKEkey"},
		"token, oauth":       {ID: "a", URL: h.srv.URL, Auth: "oauth", RedirectURI: pinned, Token: "FAKEkey"},
		"token with a space": {ID: "a", URL: h.srv.URL, Auth: "bearer", Token: "FAKE key"},
		"token with a CR":    {ID: "a", URL: h.srv.URL, Auth: "bearer", Token: "FAKEkey\r\nX-Other: 1"},
		"long token":         {ID: "a", URL: h.srv.URL, Auth: "bearer", Token: strings.Repeat("k", maxToken+1)},
		"scopes":             {ID: "a", URL: h.srv.URL, Auth: "bearer", Token: "FAKEkey", Scopes: []string{"repo"}},
		"client id":          {ID: "a", URL: h.srv.URL, Auth: "bearer", Token: "FAKEkey", ClientID: "x"},
	} {
		if _, err := h.m.Create(h.ctx, r); !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), fakeHit) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(h.srv.Requests()) != 0 || h.events.last("a") != "" {
		t.Error("a refused create reached the network")
	}
}

// A 401 on a bearer key is final: the connector is expired at once, by a
// check or by a call, and stays so until a reconnect finds a key the server
// takes.
func TestBearerKeyRejected(t *testing.T) {
	h := newHarness(t)
	h.bearer("crm", "FAKEkey1")

	h.keys("FAKEkey2") // rotated on the server
	h.m.Check(h.ctx)
	if st, d := h.state("crm"); st != store.ConnectorExpired || d != DetailKeyRejected {
		t.Errorf("after 401 on a check: %s/%s", st, d)
	}
	n := len(h.srv.Requests())
	if _, err := h.m.CallTool(h.ctx, "crm", "echo", nil); !errors.Is(err, ErrNeedsReconnect) {
		t.Errorf("call when expired: %v", err)
	}
	h.m.Check(h.ctx)
	if len(h.srv.Requests()) != n {
		t.Error("an expired bearer connector was still called")
	}

	// A reconnect with the same dead key changes nothing.
	if _, err := h.m.Reconnect(h.ctx, "crm", ReconnectRequest{}); !errors.Is(err, ErrKeyRejected) {
		t.Errorf("reconnect with the dead key: %v", err)
	}
	if st, d := h.state("crm"); st != store.ConnectorExpired || d != DetailKeyRejected {
		t.Errorf("after a refused reconnect: %s/%s", st, d)
	}

	// `holaclaw auth set` writes auth.toml from another process.
	cli, err := secrets.Open(filepath.Join(h.dir, "auth.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := cli.Set(secrets.Connectors, "crm", map[string]string{secrets.ConnectorAccessToken: "FAKEkey2"}); err != nil {
		t.Fatal(err)
	}
	// The server is down: the state stays, and the key is not blamed.
	h.g.set(func(g *guard) { g.down = true })
	if _, err := h.m.Reconnect(h.ctx, "crm", ReconnectRequest{}); !errors.Is(err, ErrUnreachable) {
		t.Errorf("reconnect, server down: %v", err)
	}
	if st, d := h.state("crm"); st != store.ConnectorExpired || d != DetailKeyRejected {
		t.Errorf("after an unreachable reconnect: %s/%s", st, d)
	}
	h.g.set(func(g *guard) { g.down = false })
	s, err := h.m.Reconnect(h.ctx, "crm", ReconnectRequest{})
	if err != nil || s.AuthorizationURL != "" || s.Connector.State != store.ConnectorConnected || s.Connector.Detail != "" {
		t.Errorf("reconnect with the new key: %+v %v", s, err)
	}
	if res, err := h.m.CallTool(h.ctx, "crm", "echo", nil); err != nil || res.Text != "hello" {
		t.Errorf("call after reconnect = %+v %v", res, err)
	}

	// A call is what finds the next dead key.
	h.keys()
	_, err = h.m.CallTool(h.ctx, "crm", "echo", nil)
	var se *StateError
	if !errors.As(err, &se) || !errors.Is(err, ErrNeedsReconnect) {
		t.Errorf("call on 401: %v", err)
	}
	if st, d := h.state("crm"); st != store.ConnectorExpired || d != DetailKeyRejected {
		t.Errorf("after 401 on a call: %s/%s", st, d)
	}
	if h.events.last("crm") != "expired/"+DetailKeyRejected || strings.Contains(h.events.all(), fakeHit) {
		t.Errorf("events = %v", h.events.statuses("crm"))
	}
}

// A call with no client yet dials first: a 401 there expires the connector
// too.
func TestBearerKeyRejectedOnDial(t *testing.T) {
	h := newHarness(t)
	h.bearer("crm", "FAKEkey1")
	h.restart()
	h.keys()
	if _, err := h.m.CallTool(h.ctx, "crm", "echo", nil); !errors.Is(err, ErrNeedsReconnect) {
		t.Errorf("call on 401: %v", err)
	}
	if st, d := h.state("crm"); st != store.ConnectorExpired || d != DetailKeyRejected {
		t.Errorf("after 401 on a dial: %s/%s", st, d)
	}
}

// An entry written by hand has no key until `holaclaw auth set` gives it one.
func TestBearerHandWrittenEntry(t *testing.T) {
	h := newHarness(t)
	h.keys("FAKEkey1")
	h.writeConnectors(config.Connector{ID: "crm", URL: h.srv.URL, Auth: "bearer"})
	h.restart()
	if st, d := h.state("crm"); st != store.ConnectorExpired || d != DetailNeedsReconnect {
		t.Errorf("without a key: %s/%s", st, d)
	}
	if _, err := h.m.Reconnect(h.ctx, "crm", ReconnectRequest{}); !errors.Is(err, ErrKeyRejected) {
		t.Errorf("reconnect without a key: %v", err)
	}

	if err := h.sec.Set(secrets.Connectors, "crm", map[string]string{secrets.ConnectorAccessToken: "FAKEkey1"}); err != nil {
		t.Fatal(err)
	}
	if st, d := h.state("crm"); st != store.ConnectorExpired || d != DetailKeyRejected {
		t.Errorf("with a key, before a reconnect or a restart: %s/%s", st, d)
	}
	// A restart checks the key auth.toml holds then, as a reconnect does.
	h.restart()
	if st, d := h.state("crm"); st != store.ConnectorPending || d != "" {
		t.Errorf("after a restart with the key: %s/%s", st, d)
	}
	h.keys()
	h.m.Check(h.ctx)
	if st, d := h.state("crm"); st != store.ConnectorExpired || d != DetailKeyRejected {
		t.Errorf("after a restart with a dead key: %s/%s", st, d)
	}
	h.keys("FAKEkey1")
	if err := h.sec.Delete(secrets.Connectors, "crm"); err != nil {
		t.Fatal(err)
	}
	h.restart()
	if st, d := h.state("crm"); st != store.ConnectorExpired || d != DetailNeedsReconnect {
		t.Errorf("after a restart without the key: %s/%s", st, d)
	}
	if err := h.sec.Set(secrets.Connectors, "crm", map[string]string{secrets.ConnectorAccessToken: "FAKEkey1"}); err != nil {
		t.Fatal(err)
	}
	if s, err := h.m.Reconnect(h.ctx, "crm", ReconnectRequest{}); err != nil || s.Connector.State != store.ConnectorConnected {
		t.Errorf("reconnect with a key: %+v %v", s, err)
	}

	// With the key there at start, the first check connects it.
	if err := h.m.Delete(h.ctx, "crm"); err != nil {
		t.Fatal(err)
	}
	h.writeConnectors(config.Connector{ID: "crm", URL: h.srv.URL, Auth: "bearer"})
	if err := h.sec.Set(secrets.Connectors, "crm", map[string]string{secrets.ConnectorAccessToken: "FAKEkey1"}); err != nil {
		t.Fatal(err)
	}
	h.restart()
	if st, _ := h.state("crm"); st != store.ConnectorPending {
		t.Errorf("with a key, before the check: %s", st)
	}
	h.m.Check(h.ctx)
	if st, d := h.state("crm"); st != store.ConnectorConnected || d != "" {
		t.Errorf("after the first check: %s/%s", st, d)
	}
}

func TestBearerDelete(t *testing.T) {
	h := newHarness(t)
	h.bearer("crm", "FAKEkey1")
	if err := h.m.Delete(h.ctx, "crm"); err != nil {
		t.Fatal(err)
	}
	h.gone("crm")
}
