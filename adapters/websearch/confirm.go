package websearchadapter

import (
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"time"

	"github.com/dac-plane/dac-plane/adapterkit/wire"
	bolt "go.etcd.io/bbolt"
)

const (
	// maxConsent is slightly above the ten minutes dac-plane allows a consent.
	maxConsent     = 11 * time.Minute
	confirmationOK = 10 * time.Minute
)

// connection is one owner's use of web search. An active connection stays
// active while its owner renews it.
type connection struct {
	State string // "", "active" or "removed"
	// Pending is the key of the one outstanding consent, if any.
	Pending string
	// Proof is the digest of the confirmation proof last given to a browser.
	Proof        string
	ProofExpires time.Time
	// Completed is the digest of the proof that activated the connection, so
	// a repeated completion gets the same answer.
	Completed string
}

type consent struct {
	Connection string
	ExpiresAt  time.Time
}

func connectionKey(id string) string { return "connection:" + id }

// begin returns the confirmation page's URL, bound to one connection by a
// random state that works once and expires.
func (a *Adapter) begin(r wire.Request) (wire.Reply, error) {
	var args struct {
		Connection string    `json:"connection_id"`
		ExpiresAt  time.Time `json:"expires_at"`
	}
	if strict(r.Arguments, &args) != nil || !uuid.MatchString(args.Connection) || expired(args.ExpiresAt) || time.Until(args.ExpiresAt) > maxConsent {
		return refused(r, wire.FailureInvalidArguments)
	}
	state := random()
	key := "consent:" + digest([]byte(state))
	errRemoved := errors.New("connection removed")
	err := a.cfg.Store.db.Update(func(tx *bolt.Tx) error {
		var c connection
		if err := get(tx, connectionKey(args.Connection), &c); err != nil && !errors.Is(err, errAbsent) {
			return err
		}
		if c.State == "removed" {
			return errRemoved
		}
		if c.Pending != "" {
			if err := remove(tx, c.Pending); err != nil {
				return err
			}
		}
		c.Pending = key
		if err := put(tx, key, consent{Connection: args.Connection, ExpiresAt: args.ExpiresAt}); err != nil {
			return err
		}
		return put(tx, connectionKey(args.Connection), c)
	})
	if errors.Is(err, errRemoved) {
		return refused(r, wire.FailureUnauthorized)
	}
	if err != nil {
		return unknown(r, wire.FailureProviderFailed)
	}
	return accepted(r, map[string]any{"authorization_url": a.cfg.ConfirmURL + "?" + url.Values{"state": {state}}.Encode(), "expires_at": args.ExpiresAt})
}

var page = template.Must(template.New("confirm").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>Allow web search</title></head>
<body><h1>Allow web search?</h1>
<p>Agents you grant this connection to can search the web. Each query is sent to the search service your company configured and is recorded with the task.</p>
<p>Continue only if you started this from your own account.</p>
<form method="post"><input type="hidden" name="state" value="{{.}}"><button type="submit">Allow web search</button></form>
</body></html>
`))

// Confirm serves the confirmation page. Opening it changes nothing, so a link
// preview cannot consent. Submitting it uses up the state and gives the
// browser, and nobody else, the proof that complete_authorization requires.
func (a *Adapter) Confirm(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; base-uri 'none'; frame-ancestors 'none'")
	var state string
	switch r.Method {
	case http.MethodGet:
		state = r.URL.Query().Get("state")
	case http.MethodPost:
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
		state = r.PostFormValue("state")
	default:
		h.Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !proof.MatchString(state) {
		http.Error(w, "invalid confirmation link", http.StatusBadRequest)
		return
	}
	key := "consent:" + digest([]byte(state))
	confirmation := random()
	var pending consent
	errUnavailable := errors.New("consent unavailable")
	check := func(tx *bolt.Tx, c *connection) error {
		if err := get(tx, key, &pending); err != nil {
			return err
		}
		if err := get(tx, connectionKey(pending.Connection), c); err != nil {
			return err
		}
		if c.Pending != key || c.State == "removed" || expired(pending.ExpiresAt) {
			return errUnavailable
		}
		return nil
	}
	var c connection
	var err error
	if r.Method == http.MethodGet {
		err = a.cfg.Store.db.View(func(tx *bolt.Tx) error { return check(tx, &c) })
	} else {
		err = a.cfg.Store.db.Update(func(tx *bolt.Tx) error {
			if err := check(tx, &c); err != nil {
				return err
			}
			c.Pending, c.Proof, c.ProofExpires = "", digest([]byte(confirmation)), time.Now().UTC().Add(confirmationOK)
			if err := put(tx, connectionKey(pending.Connection), c); err != nil {
				return err
			}
			return remove(tx, key)
		})
	}
	switch {
	case errors.Is(err, errAbsent), errors.Is(err, errUnavailable):
		http.Error(w, "this confirmation link has expired or was already used; start again", http.StatusBadRequest)
	case err != nil:
		http.Error(w, "the confirmation could not be stored; try again", http.StatusInternalServerError)
	case r.Method == http.MethodGet:
		h.Set("Content-Type", "text/html; charset=utf-8")
		_ = page.Execute(w, state)
	case a.cfg.ReturnURL != "":
		fragment := url.Values{"connection_id": {pending.Connection}, "confirmation": {confirmation}}.Encode()
		http.Redirect(w, r, a.cfg.ReturnURL+"#"+fragment, http.StatusSeeOther)
	default:
		h.Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"connection_id": pending.Connection, "confirmation": confirmation,
			"message": "Complete this connection in your authenticated surface session"})
	}
}

// complete activates the connection for whoever holds the browser's proof.
// Without it the answer is only "pending", so polling reveals nothing.
func (a *Adapter) complete(r wire.Request) (wire.Reply, error) {
	var args struct {
		Connection   string `json:"connection_id"`
		Confirmation string `json:"confirmation"`
	}
	if strict(r.Arguments, &args) != nil || !uuid.MatchString(args.Connection) || !proof.MatchString(args.Confirmation) {
		return refused(r, wire.FailureInvalidArguments)
	}
	status := "pending"
	err := a.cfg.Store.db.Update(func(tx *bolt.Tx) error {
		var c connection
		if err := get(tx, connectionKey(args.Connection), &c); err != nil {
			if errors.Is(err, errAbsent) {
				return nil
			}
			return err
		}
		switch {
		case c.State == "removed":
			status = "failed"
		case c.State == "active" && sameDigest(c.Completed, args.Confirmation):
			status = "authorized"
		case sameDigest(c.Proof, args.Confirmation) && !expired(c.ProofExpires):
			status = "authorized"
			c.State, c.Completed, c.Proof = "active", c.Proof, ""
			return put(tx, connectionKey(args.Connection), c)
		}
		return nil
	})
	if err != nil {
		return unknown(r, wire.FailureProviderFailed)
	}
	if status != "authorized" {
		return accepted(r, map[string]string{"status": status})
	}
	return accepted(r, map[string]any{"status": status, "account": map[string]any{"account": "Web search", "permissions": []string{"search:read"}}})
}

// revoke forgets the connection. Nothing exists at the search provider to
// revoke; the tombstone keeps the connection from being authorized again.
func (a *Adapter) revoke(r wire.Request) (wire.Reply, error) {
	var args struct {
		Connection string `json:"connection_id"`
	}
	if strict(r.Arguments, &args) != nil || !uuid.MatchString(args.Connection) {
		return refused(r, wire.FailureInvalidArguments)
	}
	err := a.cfg.Store.db.Update(func(tx *bolt.Tx) error {
		var c connection
		if err := get(tx, connectionKey(args.Connection), &c); err != nil && !errors.Is(err, errAbsent) {
			return err
		}
		if c.Pending != "" {
			if err := remove(tx, c.Pending); err != nil {
				return err
			}
		}
		return put(tx, connectionKey(args.Connection), connection{State: "removed"})
	})
	if err != nil {
		return unknown(r, wire.FailureProviderFailed)
	}
	return accepted(r, struct{}{})
}
