package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Spec is one entry of GET /api/v1/credentials: a spec the token may read. For a CLI session, Owner is "self" for
// the person's own value, a team's key for the one team whose value is read, and null when several teams hold one
// (choose with --team); Teams lists the keys of the teams that hold one.
type Spec struct {
	SpecID    string   `json:"specId"`
	Key       string   `json:"key"`
	Name      string   `json:"name"`
	Source    string   `json:"source"`
	Available bool     `json:"available"`
	Owner     *string  `json:"owner,omitempty"`
	Teams     []string `json:"teams,omitempty"`
}

// Value is GET /api/v1/credentials/{spec}: the current value of a spec.
type Value struct {
	SpecID       string     `json:"specId"`
	SpecKey      string     `json:"specKey"`
	SpecName     string     `json:"specName"`
	Value        string     `json:"value"`
	Verification string     `json:"verification"`
	Expiry       *time.Time `json:"expiry"`
	// Owner is "self" or a team's key for a CLI session; empty for exchange tokens and workloads.
	Owner string `json:"owner,omitempty"`
}

// Client speaks Credroster's credentials API (/api/v1/credentials) with an exchange token.
type Client struct {
	base     *url.URL
	token    string
	workload bool   // the token is a workload's OIDC token, not an exchange token
	session  bool   // the token is a person's CLI session from signing in with the browser
	policy   string // ?policy= when several trust policies match
	team     string // ?team= for a CLI session: read this team's shared credential
	http     *http.Client
}

// APIError is a non-2xx answer. Its message never contains a credential value: the server's error bodies do not
// carry one, and the CLI adds only the spec key.
type APIError struct {
	Status   int
	Message  string // the server's "message", if any
	Spec     string // the spec asked for, empty for the list
	Workload bool
	Session  bool
	Team     string // the team asked for, by --team or ?team=, if any
	Claims   string // for a workload token: its issuer, audience and claims, which are not secret
}

func (e *APIError) Error() string {
	server := ""
	if e.Message != "" {
		server = " (Credroster said: " + e.Message + ")"
	}
	if e.Workload {
		switch e.Status {
		case http.StatusUnauthorized:
			return "Credroster did not trust the OIDC token: no enabled trust policy names its issuer (the issuer is " +
				"not configured, or its policies are switched off), the token is expired or not yet valid, or its " +
				"signature does not check" + server + "." + e.claims()
		case http.StatusForbidden:
			return "no trust policy lets this token read" + e.what() + server + ". Compare the policy's issuer, " +
				"audience and claims with the token's:" + e.claims()
		case http.StatusConflict:
			return "several trust policies match this token; name one with --policy" + server
		}
	}
	if e.Session && e.Team != "" {
		switch e.Status {
		case http.StatusForbidden:
			return fmt.Sprintf("you are not in the team %q, as your identity provider said when you signed in%s. "+
				"If you were added since, run `credroster login` again.", e.Team, server)
		case http.StatusNotFound:
			return fmt.Sprintf("the team %q holds no active credential for %q%s. Its team admins add it on the "+
				"team's page.", e.Team, e.Spec, server)
		}
	}
	if e.Session {
		switch e.Status {
		case http.StatusConflict:
			return fmt.Sprintf("several of your teams hold %q and you hold none yourself%s. Choose one with "+
				"--team KEY, or %s%s?team=KEY in a config file; `credroster ls` shows which teams hold it.", e.Spec, server,
				RefScheme, e.Spec)
		case http.StatusUnauthorized:
			return "Credroster did not accept the session: it expired or was ended, or your user is deactivated" +
				server + ". Run `credroster login` to sign in again."
		case http.StatusForbidden:
			return fmt.Sprintf("there is no spec %q%s. `credroster ls` lists the credentials you hold.", e.Spec, server)
		case http.StatusNotFound:
			return fmt.Sprintf("neither you nor your teams hold an active credential for %q%s. Add one on the "+
				"Credentials page; `credroster ls` lists the ones you can read.", e.Spec, server)
		}
	}
	switch e.Status {
	case http.StatusUnauthorized:
		return "Credroster did not accept the token: it is unknown, expired or revoked, or its owner is deactivated" +
			server + ". Create a new token on the Tokens page and run `credroster login` again."
	case http.StatusForbidden:
		if e.Spec != "" {
			return fmt.Sprintf("this token may not read %q%s. Its specs are listed by `credroster ls`; "+
				"create a token that includes it on the Tokens page.", e.Spec, server)
		}
		return "this token may not read credentials" + server
	case http.StatusNotFound:
		if e.Workload {
			return fmt.Sprintf("the identity holds no active credential for %q%s", e.Spec, server)
		}
		return fmt.Sprintf("no active credential for %q%s. Add or fix it on the Credentials page; "+
			"`credroster ls` shows which specs have one.", e.Spec, server)
	case http.StatusTooManyRequests:
		return "Credroster is limiting requests; try again shortly" + server
	}
	return fmt.Sprintf("Credroster answered %d%s", e.Status, server)
}

func (e *APIError) what() string {
	if e.Spec == "" {
		return ""
	}
	return fmt.Sprintf(" %q", e.Spec)
}

func (e *APIError) claims() string {
	if e.Claims == "" {
		return ""
	}
	return e.Claims
}

// NewClient checks the address and returns a client. A token is only ever sent over HTTPS, or plain HTTP to this
// machine (a local development server).
func NewClient(rawURL, token string) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(rawURL, "/"))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, fmt.Errorf("%q is not a Credroster address; use https://credroster.example.com", rawURL)
	}
	if u.Scheme == "http" && !isLoopback(u.Hostname()) {
		return nil, fmt.Errorf("refusing to send a token over plain HTTP to %s; use https://", u.Host)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%q: the Credroster address takes no query or fragment", rawURL)
	}
	return &Client{
		base:  u,
		token: token,
		http: &http.Client{
			Timeout: 30 * time.Second,
			// Never follow a redirect: it would carry the bearer token to wherever it points.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func isLoopback(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// List returns the specs the token may read, and whether each has an active credential.
func (c *Client) List() ([]Spec, error) {
	var specs []Spec
	if err := c.get("/api/v1/credentials", "", c.team, &specs); err != nil {
		return nil, err
	}
	return specs, nil
}

// Get reads the current value of a spec, by key or id: the team's shared value when the reference names a team,
// else the one --team names, else whichever Credroster picks.
func (c *Client) Get(ref Ref) (*Value, error) {
	team := c.team
	if ref.Team != "" {
		if !c.session {
			return nil, usagef("%s%s?team=%s: a team is for a session from `credroster login`; an exchange token "+
				"reads as its owner and a workload as its identity", RefScheme, ref.Spec, ref.Team)
		}
		team = ref.Team
	}
	var v Value
	if err := c.get("/api/v1/credentials/"+url.PathEscape(ref.Spec), ref.Spec, team, &v); err != nil {
		return nil, err
	}
	return &v, nil
}

func (c *Client) get(path, spec, team string, out any) error {
	target := c.base.String() + path
	query := url.Values{}
	if c.policy != "" {
		query.Set("policy", c.policy)
	}
	if team != "" {
		query.Set("team", team)
	}
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "credroster-cli/"+Version())
	resp, err := c.http.Do(req)
	if err != nil {
		var uerr *url.Error
		if errors.As(err, &uerr) {
			return fmt.Errorf("could not reach Credroster at %s: %w", c.base, uerr.Err)
		}
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("reading Credroster's answer: %w", err)
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(body, &e)
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			return fmt.Errorf("Credroster answered with a redirect (%d) to %q; check the address (it is not followed)",
				resp.StatusCode, resp.Header.Get("Location"))
		}
		apiErr := &APIError{Status: resp.StatusCode, Message: e.Message, Spec: spec, Workload: c.workload,
			Session: c.session, Team: team}
		if c.workload {
			apiErr.Claims = describeClaims(c.token)
		}
		return apiErr
	}
	if err := json.Unmarshal(body, out); err != nil {
		// Do not echo the body: for a read it may hold the value.
		return fmt.Errorf("Credroster's answer was not the expected JSON; is %s a Credroster server?", c.base)
	}
	return nil
}
