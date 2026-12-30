package sessions

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/valkey-io/valkey-go"
	"golang.org/x/oauth2"
)

type portal struct {
	name, origin string
	ttl          time.Duration
	oauth        oauth2.Config
	id, access   *oidc.IDTokenVerifier
	store        *store
	client       *http.Client
}

type pending struct{ State, Nonce, Verifier, Return string }
type session struct {
	Epoch                     string
	ElevatedUntil             time.Time
	Token                     *oauth2.Token
	Subject, Generation, CSRF string
}

func New(mode string, doctor http.Handler) (http.Handler, func(), error) {
	ttl, err := time.ParseDuration(os.Getenv("SESSION_TTL"))
	if err != nil || ttl < time.Second || ttl > 24*time.Hour {
		return nil, nil, errors.New("invalid proof lifetime")
	}
	cfg, err := trust("/issuer.pem")
	if err != nil {
		return nil, nil, err
	}
	transport := &http.Transport{TLSClientConfig: cfg, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != "auth.localhost:14443" {
			return nil, errors.New("unknown issuer")
		}
		return (&net.Dialer{}).DialContext(ctx, network, "edge:443")
	}}
	client := &http.Client{Transport: transport, Timeout: 6 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	realm, names := "medcation", []string{"patient", "doctor", "hospital"}
	if mode == "privileged" {
		realm, names = "medcation-ops", []string{"admin"}
	}
	issuer := "https://auth.localhost:14443/realms/" + realm
	base := issuer + "/protocol/openid-connect/"
	keys := oidc.NewRemoteKeySet(oidc.ClientContext(context.Background(), client), base+"certs")
	portals := map[string]*portal{}
	db, err := newStore(mode)
	if err != nil {
		return nil, nil, err
	}
	for _, name := range names {
		host := name + ".localhost:14443"
		origin := "https://" + host
		secret := os.Getenv(strings.ToUpper(name) + "_SECRET")
		if secret == "" {
			db.db.Close()
			return nil, nil, errors.New("missing portal secret")
		}
		oauth := oauth2.Config{ClientID: name, ClientSecret: secret, RedirectURL: origin + "/api/callback", Scopes: []string{"openid", "profile"}, Endpoint: oauth2.Endpoint{AuthURL: base + "auth", TokenURL: base + "token", AuthStyle: oauth2.AuthStyleInHeader}}
		portals[host] = &portal{name, origin, ttl, oauth,
			oidc.NewVerifier(issuer, keys, &oidc.Config{ClientID: name}),
			oidc.NewVerifier(issuer, keys, &oidc.Config{ClientID: mode + "-core"}), db, client}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		p := portals[r.Host]
		if p == nil {
			w.WriteHeader(403)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		p.handle(w, r.WithContext(oidc.ClientContext(ctx, client)), doctor)
	}), func() { db.db.Close(); client.CloseIdleConnections() }, nil
}

func cookie(w http.ResponseWriter, name, value string, age int) {
	http.SetCookie(w, &http.Cookie{Name: "__Host-" + name, Value: value, MaxAge: age, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
}

func (p *portal) handle(w http.ResponseWriter, r *http.Request, doctor http.Handler) {
	ctx := r.Context()
	if r.Method == "GET" && r.URL.Path == "/api/login" {
		dest := r.URL.Query().Get("return")
		if dest == "" {
			dest = "/"
		}
		if dest != "/" && dest != "/patient" && dest != "/calendar" && dest != "/appointments" && dest != "/verification" {
			w.WriteHeader(400)
			return
		}
		attempt := pending{random(), random(), oauth2.GenerateVerifier(), dest}
		key := random()
		if p.store.save(ctx, "session:login:"+p.name+":"+key, attempt, 3*time.Minute) != nil {
			w.WriteHeader(503)
			return
		}
		cookie(w, "login", key, 180)
		http.Redirect(w, r, p.oauth.AuthCodeURL(attempt.State, oauth2.S256ChallengeOption(attempt.Verifier), oidc.Nonce(attempt.Nonce), oauth2.SetAuthURLParam("prompt", "login"), oauth2.SetAuthURLParam("max_age", "0")), 302)
		return
	}
	if r.Method == "GET" && r.URL.Path == "/api/callback" {
		p.callback(w, r)
		return
	}
	c, err := r.Cookie("__Host-session")
	if err != nil || len(c.Value) != 43 {
		w.WriteHeader(401)
		return
	}
	key := "session:portal:" + p.name + ":" + c.Value
	var current session
	raw, err := p.store.load(ctx, key, &current, false)
	if valkey.IsValkeyNil(err) {
		w.WriteHeader(401)
		return
	}
	if err != nil {
		w.WriteHeader(503)
		return
	}
	generation, err := p.store.generation(ctx, current.Subject)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	if generation != current.Generation {
		w.WriteHeader(401)
		return
	}
	if r.Header.Get("X-Require-Step-Up") == "1" && !time.Now().Before(current.ElevatedUntil) {
		w.WriteHeader(403)
		return
	}
	if r.Method == "POST" {
		if r.Header.Get("Origin") != p.origin || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(current.CSRF)) != 1 {
			w.WriteHeader(403)
			return
		}
		switch r.URL.Path {
		case "/api/logout", "/api/logout-all":
			if r.URL.Path == "/api/logout-all" {
				err = p.store.db.Do(ctx, p.store.db.B().Set().Key("session:revoked:"+current.Subject).Value(random()).Ex(24*time.Hour).Build()).Error()
			}
			if err == nil {
				err = p.store.db.Do(ctx, p.store.db.B().Del().Key(key).Build()).Error()
			}
			if err != nil {
				w.WriteHeader(503)
				return
			}
			cookie(w, "session", "", -1)
			w.WriteHeader(204)
			return
		case "/api/refresh":
			current.Token.Expiry = time.Now().Add(-time.Minute)
		default:
			w.WriteHeader(404)
			return
		}
	} else if r.Method != "GET" || (r.URL.Path != "/api/session" && r.URL.Path != "/api/v1/workspace") {
		w.WriteHeader(405)
		return
	}
	if !current.Token.Valid() {
		token, err := p.oauth.TokenSource(ctx, current.Token).Token()
		if err != nil || !p.valid(ctx, token, current.Subject) {
			w.WriteHeader(401)
			return
		}
		current.Token = token
		ok, err := p.store.replace(ctx, key, raw, current)
		if err != nil {
			w.WriteHeader(503)
			return
		}
		if !ok {
			w.WriteHeader(409)
			return
		}
		generation, err = p.store.generation(ctx, current.Subject)
		if err != nil || generation != current.Generation {
			w.WriteHeader(401)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	body := map[string]string{"portal": p.name, "name": "Synthetic Tester", "csrf": current.CSRF}
	// Only the provisioned doctor fixture subject can use the ordinary proof route.
	if p.name == "doctor" && current.Subject == "00000000-0000-4000-8000-000000000001" {
		body["actor"] = "1"
		body["generation"] = current.Epoch
		if r.URL.Path == "/api/v1/workspace" {
			doctor.ServeHTTP(w, r)
			return
		}
	}
	if r.URL.Path == "/api/v1/workspace" {
		w.WriteHeader(403)
		return
	}
	json.NewEncoder(w).Encode(body)
}

func (p *portal) valid(ctx context.Context, token *oauth2.Token, subject string) bool {
	verified, err := p.access.Verify(ctx, token.AccessToken)
	if err != nil || verified.Subject != subject {
		return false
	}
	var claims struct {
		Azp string
		Typ string
	}
	return verified.Claims(&claims) == nil && claims.Azp == p.name && claims.Typ == "Bearer"
}

func (p *portal) callback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	c, err := r.Cookie("__Host-login")
	if err != nil {
		w.WriteHeader(400)
		return
	}
	var login pending
	_, err = p.store.load(ctx, "session:login:"+p.name+":"+c.Value, &login, true)
	cookie(w, "login", "", -1)
	q, parseErr := url.ParseQuery(r.URL.RawQuery)
	if err != nil || parseErr != nil || len(q["state"]) != 1 || len(q["code"]) != 1 || login.State != q.Get("state") || q.Has("error") {
		w.WriteHeader(400)
		return
	}
	token, err := p.oauth.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(login.Verifier))
	if err != nil {
		w.WriteHeader(401)
		return
	}
	raw, _ := token.Extra("id_token").(string)
	id, err := p.id.Verify(ctx, raw)
	if err != nil || id.Nonce != login.Nonce || id.Subject == "" || !p.valid(ctx, token, id.Subject) {
		w.WriteHeader(401)
		return
	}
	generation, err := p.store.generation(ctx, id.Subject)
	next := session{Epoch: random(), Token: token, Subject: id.Subject, Generation: generation, CSRF: random()}
	if p.name == "admin" && login.Return == "/verification" {
		var claims struct {
			AuthTime int64 `json:"auth_time"`
		}
		if id.Claims(&claims) != nil || time.Since(time.Unix(claims.AuthTime, 0)) > time.Minute || claims.AuthTime > time.Now().Unix()+5 {
			w.WriteHeader(401)
			return
		}
		next.ElevatedUntil = time.Now().Add(5 * time.Minute)
	}
	key := random()
	if err != nil || p.store.save(ctx, "session:portal:"+p.name+":"+key, next, p.ttl) != nil {
		w.WriteHeader(503)
		return
	}
	// Rotate the portal session on reauthentication, including admin step-up.
	if old, err := r.Cookie("__Host-session"); err == nil && len(old.Value) == 43 {
		previous := "session:portal:" + p.name + ":" + old.Value
		if p.store.db.Do(ctx, p.store.db.B().Del().Key(previous).Build()).Error() != nil {
			w.WriteHeader(503)
			return
		}
	}
	cookie(w, "session", key, int(p.ttl.Seconds()))
	http.Redirect(w, r, login.Return, 303)
}
