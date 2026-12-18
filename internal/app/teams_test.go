package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// teamServer answers like Credroster for a CLI session in the teams payments and ops: deploy-key is held by both teams
// and not by the person, npm-token by the person and by payments.
func teamServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+sessionToken {
			w.WriteHeader(401)
			return
		}
		team := r.URL.Query().Get("team")
		if team != "" && team != "payments" && team != "ops" {
			w.WriteHeader(403)
			w.Write([]byte(`{"message":"you are not in the team ` + team + `"}`))
			return
		}
		switch r.URL.Path {
		case "/api/v1/credentials":
			w.Write([]byte(`[
			  {"specId":"1","key":"deploy-key","name":"Deploy key","source":"apikey","available":true,"owner":null,
			   "teams":["ops","payments"]},
			  {"specId":"2","key":"npm-token","name":"npm token","source":"apikey","available":true,"owner":"self",
			   "teams":["payments"]}]`))
		case "/api/v1/credentials/deploy-key":
			if team == "" {
				w.WriteHeader(409)
				w.Write([]byte(`{"message":"several of your teams hold deploy-key: ops, payments"}`))
				return
			}
			json.NewEncoder(w).Encode(Value{SpecKey: "deploy-key", Value: team + "-key", Owner: team})
		case "/api/v1/credentials/npm-token":
			json.NewEncoder(w).Encode(Value{SpecKey: "npm-token", Value: "own-npm", Owner: "self"})
		default:
			w.WriteHeader(404)
			w.Write([]byte(`{"message":"not found"}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func teamHarness(t *testing.T, srv *httptest.Server) *harness {
	return &harness{env: map[string]string{
		EnvURL:    srv.URL,
		EnvToken:  sessionToken,
		EnvConfig: filepath.Join(t.TempDir(), "login.json"),
	}}
}

func TestListShowsWhoseValueEachIs(t *testing.T) {
	h := teamHarness(t, teamServer(t))
	if code := h.run("ls"); code != 0 {
		t.Fatalf("ls: %d %q", code, h.stderr.String())
	}
	out := h.stdout.String()
	for _, want := range []string{"OWNER", "teams ops, payments: choose with --team", "you (also payments)"} {
		if !strings.Contains(out, want) {
			t.Errorf("ls output lacks %q:\n%s", want, out)
		}
	}
}

func TestTeamPicksATeamsSharedCredential(t *testing.T) {
	h := teamHarness(t, teamServer(t))
	if code := h.run("get", "deploy-key"); code != 1 || !strings.Contains(h.stderr.String(), "Choose one with --team") {
		t.Fatalf("several teams: %d %q", code, h.stderr.String())
	}
	if code := h.run("get", "deploy-key", "--team", "ops"); code != 0 || h.stdout.String() != "ops-key" {
		t.Fatalf("--team ops: %d %q %q", code, h.stdout.String(), h.stderr.String())
	}
	h.env[EnvTeam] = "payments"
	if code := h.run("get", "deploy-key"); code != 0 || h.stdout.String() != "payments-key" {
		t.Fatalf("$CREDROSTER_TEAM: %d %q %q", code, h.stdout.String(), h.stderr.String())
	}
	delete(h.env, EnvTeam)
	if code := h.run("get", "deploy-key", "--team", "other"); code != 1 ||
		!strings.Contains(h.stderr.String(), `you are not in the team "other"`) {
		t.Fatalf("not a member: %d %q", code, h.stderr.String())
	}
	if code := h.run("get", "npm-token"); code != 0 || h.stdout.String() != "own-npm" {
		t.Fatalf("own value: %d %q %q", code, h.stdout.String(), h.stderr.String())
	}
}

func TestTeamIsOnlyForASession(t *testing.T) {
	h := newHarness(t, fakeServer(t))
	if code := h.run("get", "deploy-key", "--team", "ops"); code != 2 ||
		!strings.Contains(h.stderr.String(), "--team is for a session") {
		t.Fatalf("exchange token with --team: %d %q", code, h.stderr.String())
	}
}
